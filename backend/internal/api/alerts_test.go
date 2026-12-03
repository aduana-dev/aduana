package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/telemetry"
)

type alertsResponse struct {
	Alerts []struct {
		ID                uuid.UUID
		AppID             uuid.UUID
		Kind              string
		Value, Peak       float64
		ResolvedAt        *time.Time
		AcknowledgedAt    *time.Time
		AcknowledgedLabel string
		RuleName          string
	}
	Silences []struct {
		ID            uuid.UUID
		AppID         uuid.UUID
		Kind          string
		DisabledFrom  time.Time
		DisabledUntil *time.Time
	}
	Status alertsStatus
}

func TestRedAlertsOpenAndResolve(t *testing.T) {
	st := newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	worker := e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())
	ctx := audit.WithActor(context.Background(), audit.System)
	alerts := func() alertsResponse {
		var a alertsResponse
		admin.must(200, "GET", c.envPath()+"/alerts", nil).json(t, &a)
		return a
	}
	open := func() map[string]float64 {
		out := map[string]float64{}
		for _, a := range alerts().Alerts {
			if a.ResolvedAt == nil {
				out[a.AppID.String()[:4]+"/"+a.Kind] = a.Value
			}
		}
		return out
	}
	key := func(app uuid.UUID, kind string) string { return app.String()[:4] + "/" + kind }

	// While the agent is offline nothing is judged, and the environment says why.
	e.srv.checkAlerts(ctx)
	if a := alerts(); len(a.Alerts) != 0 || !a.Status.Observed || !strings.Contains(a.Status.Error, "offline") {
		t.Fatalf("with the agent offline: %+v", a)
	}
	e.connectAgent(c).serveQueries(st)

	// web fails a third of its requests, all slow, over the last minutes; worker served
	// steady traffic for the hour before and nothing for the last ten.
	end := time.Now().UTC().Add(-metricsLag).Truncate(time.Minute)
	var rows []map[string]any
	for i := 1; i <= 5; i++ {
		at := end.Add(-time.Duration(i)*time.Minute + 10*time.Second)
		// Every request took 1 to 5 seconds.
		for _, r := range []map[string]any{histogramRow(web.ID.String(), at, 1, "500", 10, nil), histogramRow(web.ID.String(), at, 1, "200", 20, nil)} {
			r["ExplicitBounds"], r["BucketCounts"] = []float64{0.1, 1, 5}, []int{0, 0, r["Count"].(int), 0}
			rows = append(rows, r)
		}
	}
	for i := 11; i <= 75; i++ {
		rows = append(rows, histogramRow(worker.ID.String(), end.Add(-time.Duration(i)*time.Minute+10*time.Second), 1, "200", 5, []int{5, 0, 0}))
	}
	st.insert("otel_metrics_histogram", rows...)
	e.srv.forceAlertCheck(t, c.ID)
	e.srv.checkAlerts(ctx)
	got := open()
	if len(got) != 3 || got[key(web.ID, "errors")] < 33 || got[key(web.ID, "duration")] < 4000 || got[key(worker.ID, "traffic")] != 5 {
		t.Fatalf("open alerts: %v", got)
	}
	if a := alerts(); a.Status.Error != "" || a.Status.CheckedAt == nil {
		t.Fatalf("status after a check: %+v", a.Status)
	}
	// The canvas flags the apps, and the Activity panel says what opened.
	var apps struct {
		Alerts map[string][]alertFlag
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &apps)
	if len(apps.Alerts[web.ID.String()]) != 2 || len(apps.Alerts[worker.ID.String()]) != 1 {
		t.Fatalf("canvas flags: %+v", apps.Alerts)
	}
	if events := admin.audit("&action=alert.open"); len(events) != 3 {
		t.Fatalf("%d alert.open events, want 3", len(events))
	}
	// Checking again changes nothing: one alert per app and kind.
	e.srv.forceAlertCheck(t, c.ID)
	e.srv.checkAlerts(ctx)
	if events := admin.audit("&action=alert.open"); len(events) != 3 || len(open()) != 3 {
		t.Fatalf("a second check opened more: %d events, %v", len(events), open())
	}

	// Raising web's duration threshold above what it sees resolves that alert; turning
	// traffic alerts off for the environment resolves worker's.
	var rules struct {
		Environment []telemetry.AlertRule
		Apps        []alertRuleView
	}
	admin.must(200, "GET", c.envPath()+"/alert-rules", nil).json(t, &rules)
	if len(rules.Environment) != len(telemetry.AlertKinds) || len(rules.Apps) != 0 || rules.Environment[0] != telemetry.DefaultAlertRules["errors"] {
		t.Fatalf("default rules: %+v", rules)
	}
	traffic := telemetry.DefaultAlertRules["traffic"]
	traffic.Enabled = false
	slow := telemetry.DefaultAlertRules["duration"]
	slow.Threshold = 5000
	body := map[string]any{
		"environment": []telemetry.AlertRule{telemetry.DefaultAlertRules["errors"], telemetry.DefaultAlertRules["duration"], traffic},
		"apps":        []alertRuleView{{AppID: &web.ID, AlertRule: slow}, {AppID: &worker.ID, AlertRule: telemetry.DefaultAlertRules["errors"]}},
	}
	admin.must(200, "PUT", c.envPath()+"/alert-rules", body).json(t, &rules)
	if len(rules.Apps) != 1 || rules.Apps[0].Threshold != 5000 || rules.Environment[2].Enabled {
		t.Fatalf("saved rules, an override equal to what it inherits left out: %+v", rules)
	}
	bad := map[string]any{"environment": []telemetry.AlertRule{{Kind: "errors", Threshold: 500, WindowMinutes: 5}}, "apps": []alertRuleView{}}
	if r := admin.do("PUT", c.envPath()+"/alert-rules", bad); r.Status != 400 {
		t.Fatalf("a 500%% threshold: %d %s", r.Status, r.Body)
	}
	e.srv.forceAlertCheck(t, c.ID)
	e.srv.checkAlerts(ctx)
	if got := open(); len(got) != 1 || got[key(web.ID, "errors")] == 0 {
		t.Fatalf("after changing rules: %v", got)
	}

	// Someone with app:write acknowledges; someone with only app:observability can see
	// alerts but can't.
	var errorsAlert uuid.UUID
	for _, a := range alerts().Alerts {
		if a.ResolvedAt == nil {
			errorsAlert = a.ID
		}
	}
	_, devID := e.signIn("dev@test.local", "user")
	e.addTeam(admin, "Watchers", []uuid.UUID{c.Project.ID}, devID, "app:observability")
	dev, _ := e.signIn("dev@test.local", "user")
	dev.must(200, "GET", c.envPath()+"/alerts", nil)
	if r := dev.do("POST", c.envPath()+"/alerts/"+errorsAlert.String()+"/acknowledge", nil); r.Status != 403 || !strings.Contains(string(r.Body), "app:alerts-write") {
		t.Fatalf("acknowledging without permission: %d %s", r.Status, r.Body)
	}
	if r := dev.do("PUT", c.envPath()+"/alert-rules", body); r.Status != 403 {
		t.Fatalf("changing rules without permission: %d %s", r.Status, r.Body)
	}
	_, opsID := e.signIn("ops@test.local", "user")
	e.addTeam(admin, "Writers", []uuid.UUID{c.Project.ID}, opsID, "app:write")
	ops, _ := e.signIn("ops@test.local", "user")
	ops.must(200, "POST", c.envPath()+"/alerts/"+errorsAlert.String()+"/acknowledge", nil)
	if r := ops.do("POST", c.envPath()+"/alerts/"+errorsAlert.String()+"/acknowledge", nil); r.Status != 404 {
		t.Fatalf("acknowledging twice: %d", r.Status)
	}
	for _, a := range alerts().Alerts {
		if a.ID == errorsAlert && (a.AcknowledgedAt == nil || a.AcknowledgedLabel != "ops@test.local" || a.ResolvedAt == nil) {
			t.Fatalf("acknowledging closes the alert: %+v", a)
		}
	}
	// Acknowledging doesn't keep it quiet: web still fails, so the next check opens it again.
	check := func() {
		e.srv.forceAlertCheck(t, c.ID)
		e.srv.checkAlerts(ctx)
	}
	openAlert := func() uuid.UUID {
		t.Helper()
		var id uuid.UUID
		n := 0
		for _, a := range alerts().Alerts {
			if a.ResolvedAt == nil {
				id, n = a.ID, n+1
				if a.AcknowledgedAt != nil {
					t.Fatalf("a new alert starts unacknowledged: %+v", a)
				}
			}
		}
		if n != 1 {
			t.Fatalf("%d open alerts, want 1: %v", n, open())
		}
		return id
	}
	check()
	again := openAlert()
	if again == errorsAlert {
		t.Fatal("the acknowledged alert itself reopened")
	}

	// Turning it off for web closes it and keeps it closed; only with app:alerts-write.
	disable := func(id uuid.UUID, from, until *time.Time) {
		t.Helper()
		ops.must(200, "POST", c.envPath()+"/alerts/"+id.String()+"/disable", map[string]any{"from": from, "until": until})
	}
	at := func(d time.Duration) *time.Time { v := time.Now().Add(d); return &v }
	if r := dev.do("POST", c.envPath()+"/alerts/"+again.String()+"/disable", map[string]any{"until": at(time.Hour)}); r.Status != 403 {
		t.Fatalf("disabling without permission: %d %s", r.Status, r.Body)
	}
	for name, b := range map[string]map[string]any{
		"ending before it starts": {"from": at(2 * time.Hour), "until": at(time.Hour)},
		"over 90 days":            {"until": at(91 * 24 * time.Hour)},
		"ended":                   {"until": at(-time.Minute)},
	} {
		if r := ops.do("POST", c.envPath()+"/alerts/"+again.String()+"/disable", b); r.Status != 400 {
			t.Fatalf("a time off %s: %d %s", name, r.Status, r.Body)
		}
	}
	disable(again, nil, at(time.Hour))
	check()
	if got := open(); len(got) != 0 {
		t.Fatalf("turned off for an hour: %v", got)
	}
	// A time off still to come replaces it and doesn't apply yet.
	disable(again, at(time.Hour), at(2*time.Hour))
	check()
	third := openAlert()
	if a := alerts(); len(a.Silences) != 1 || !a.Silences[0].DisabledFrom.After(time.Now()) {
		t.Fatalf("one time off, still to come: %+v", a.Silences)
	}
	// Once a time off ends, the alert is on again and the Activity panel says so.
	disable(third, nil, at(time.Hour))
	e.srv.sql(t, "UPDATE alert_silences SET disabled_from = now() - interval '2 hours', disabled_until = now() - interval '1 minute'")
	check()
	fourth := openAlert()
	if events := admin.audit("&action=alert.enable"); len(events) != 1 {
		t.Fatalf("%d alert.enable events, want 1", len(events))
	}
	// Off until someone turns it back on.
	disable(fourth, nil, nil)
	check()
	a := alerts()
	if len(open()) != 0 || len(a.Silences) != 1 || a.Silences[0].DisabledUntil != nil {
		t.Fatalf("turned off with no end: %v %+v", open(), a.Silences)
	}
	ops.must(204, "DELETE", c.envPath()+"/alert-silences/"+a.Silences[0].ID.String(), nil)
	check()
	openAlert()

	// A rule off for a time: the alert closes, and opens again once the time ends.
	errorsOff := telemetry.DefaultAlertRules["errors"]
	errorsOff.OffRange = telemetry.OffRange{DisabledFrom: at(-time.Minute), DisabledUntil: at(time.Hour)}
	body["environment"] = []telemetry.AlertRule{errorsOff, telemetry.DefaultAlertRules["duration"], traffic}
	admin.must(200, "PUT", c.envPath()+"/alert-rules", body)
	check()
	if got := open(); len(got) != 0 {
		t.Fatalf("errors off for an hour: %v", got)
	}
	e.srv.sql(t, "UPDATE alert_rules SET disabled_from = now() - interval '2 hours', disabled_until = now() - interval '1 minute' WHERE kind = 'errors' AND app_id IS NULL")
	check()
	openAlert()
	if events := admin.audit("&action=environment.alert_rule_reenable"); len(events) != 1 {
		t.Fatalf("%d reenable events, want 1", len(events))
	}
	admin.must(200, "GET", c.envPath()+"/alert-rules", nil).json(t, &rules)
	if rules.Environment[0].DisabledUntil != nil {
		t.Fatalf("an ended time off is cleared: %+v", rules.Environment[0])
	}

	// web recovers: its newest minutes are clean and outnumber the failures.
	st.exec(st.database, "TRUNCATE TABLE otel_metrics_histogram")
	st.insert("otel_metrics_histogram", histogramRow(web.ID.String(), end.Add(-50*time.Second), 1, "200", 500, []int{500, 0, 0}))
	check()
	if got := open(); len(got) != 0 {
		t.Fatalf("after recovery: %v", got)
	}
	// duration and traffic when their rules changed, the alert closed by the rule's time
	// off, and the last one now. Acknowledging and turning off close without one.
	if events := admin.audit("&action=alert.resolve"); len(events) != 4 {
		t.Fatalf("%d alert.resolve events, want 4", len(events))
	}
	if a := alerts(); len(a.Alerts) != 8 {
		t.Fatalf("resolved alerts stay listed: %d", len(a.Alerts))
	}
}

// sql runs a statement on the app's database, to move times along.
func (s *Server) sql(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// forceAlertCheck makes a cluster due now, so a test needn't wait a minute.
func (s *Server) forceAlertCheck(t *testing.T, cluster uuid.UUID) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), "UPDATE alert_checks SET next_check_at = now() WHERE cluster_id = $1", cluster); err != nil {
		t.Fatal(err)
	}
}

// A rule on one route's p99 opens only when that route is slow.
func TestCustomAlertRules(t *testing.T) {
	st := newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	worker := e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())
	e.connectAgent(c).serveQueries(st)
	ctx := audit.WithActor(context.Background(), audit.System)
	base := c.envPath() + "/alert-rules/custom"

	// web's /orders/* takes 1 to 5 s; its /health and worker's requests are fast.
	end := time.Now().UTC().Add(-metricsLag).Truncate(time.Minute)
	var rows []map[string]any
	for i := 1; i <= 5; i++ {
		at := end.Add(-time.Duration(i)*time.Minute + 10*time.Second)
		slow := histogramRow(web.ID.String(), at, 1, "200", 20, nil)
		slow["ExplicitBounds"], slow["BucketCounts"] = []float64{0.1, 1, 5}, []int{0, 0, 20, 0}
		health := histogramRow(web.ID.String(), at, 1, "200", 200, []int{200, 0, 0})
		health["Attributes"] = map[string]string{"http.request.method": "GET", "http.route": "/health", "http.response.status_code": "200"}
		rows = append(rows, slow, health, histogramRow(worker.ID.String(), at, 1, "200", 50, []int{50, 0, 0}))
	}
	st.insert("otel_metrics_histogram", rows...)

	type rule struct {
		ID uuid.UUID
		telemetry.CustomRule
		AppID *uuid.UUID
	}
	orders := map[string]any{"name": "Slow orders", "enabled": true, "measure": "p99", "comparison": "above", "threshold": 800, "windowMinutes": 5,
		"minRequests": 10, "route": "/orders/*", "method": "get", "status": ""}
	var created rule
	admin.must(201, "POST", base, orders).json(t, &created)
	if created.Method != "GET" || created.Route != "/orders/*" {
		t.Fatalf("created: %+v", created)
	}
	health := map[string]any{"name": "Slow health", "enabled": true, "measure": "p99", "comparison": "above", "threshold": 800, "windowMinutes": 5,
		"minRequests": 10, "route": "/health", "method": "", "status": "", "appId": web.ID}
	var healthRule rule
	admin.must(201, "POST", base, health).json(t, &healthRule)
	bad := map[string]any{"name": "x", "enabled": true, "measure": "p99", "comparison": "above", "threshold": 1, "windowMinutes": 5, "minRequests": 0, "status": "6xx"}
	if r := admin.do("POST", base, bad); r.Status != 400 {
		t.Fatalf("a bad status filter: %d %s", r.Status, r.Body)
	}

	e.srv.forceAlertCheck(t, c.ID)
	e.srv.checkAlerts(ctx)
	var a alertsResponse
	admin.must(200, "GET", c.envPath()+"/alerts", nil).json(t, &a)
	var open []string
	for _, x := range a.Alerts {
		if x.ResolvedAt == nil {
			open = append(open, x.AppID.String()[:4]+"/"+x.Kind+"/"+x.RuleName)
		}
	}
	// Only web's orders route is slow: no alert for /health, and none for worker, which
	// the rule for every app covers but which serves no such route. The built-in duration
	// alert doesn't open either: web's p95 over all its requests is fast.
	if len(open) != 1 || open[0] != web.ID.String()[:4]+"/custom/Slow orders" {
		t.Fatalf("open alerts: %v", open)
	}
	if events := admin.audit("&action=alert.open"); len(events) != 1 {
		t.Fatalf("%d alert.open events", len(events))
	}
	var rules struct{ Custom []rule }
	admin.must(200, "GET", c.envPath()+"/alert-rules", nil).json(t, &rules)
	if len(rules.Custom) != 2 {
		t.Fatalf("custom rules listed: %+v", rules.Custom)
	}

	// Without app:alerts-write, rules can't be written.
	_, devID := e.signIn("dev@test.local", "user")
	e.addTeam(admin, "Watchers", []uuid.UUID{c.Project.ID}, devID, "app:observability")
	dev, _ := e.signIn("dev@test.local", "user")
	if r := dev.do("POST", base, orders); r.Status != 403 {
		t.Fatalf("creating without permission: %d", r.Status)
	}
	if r := dev.do("DELETE", base+"/"+created.ID.String(), nil); r.Status != 403 {
		t.Fatalf("deleting without permission: %d", r.Status)
	}

	// Raising the threshold closes the alert at once; the next check finds it holds no more.
	orders["threshold"] = 10000
	admin.must(200, "PUT", base+"/"+created.ID.String(), orders)
	e.srv.forceAlertCheck(t, c.ID)
	e.srv.checkAlerts(ctx)
	admin.must(200, "GET", c.envPath()+"/alerts", nil).json(t, &a)
	if len(a.Alerts) != 1 || a.Alerts[0].ResolvedAt == nil || a.Alerts[0].RuleName != "Slow orders" {
		t.Fatalf("after raising the threshold: %+v", a.Alerts)
	}
	// Deleting a rule keeps its resolved alerts, by name.
	admin.must(204, "DELETE", base+"/"+created.ID.String(), nil)
	if r := admin.do("DELETE", base+"/"+created.ID.String(), nil); r.Status != 404 {
		t.Fatalf("deleting twice: %d", r.Status)
	}
	admin.must(200, "GET", c.envPath()+"/alerts", nil).json(t, &a)
	if len(a.Alerts) != 1 || a.Alerts[0].RuleName != "Slow orders" {
		t.Fatalf("after deleting the rule: %+v", a.Alerts)
	}
}

// Storage, memory and CPU alerts are judged on what the agent reports, without request
// metrics, and open only once usage has stayed over the threshold for the rule's window.
func TestResourceAlerts(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	db := e.createApp(admin, c, "db", render.AppSpec{Image: "postgres:18"})
	ctx := audit.WithActor(context.Background(), audit.System)
	open := func() map[string]float64 {
		var a alertsResponse
		admin.must(200, "GET", c.envPath()+"/alerts", nil).json(t, &a)
		out := map[string]float64{}
		for _, x := range a.Alerts {
			if x.ResolvedAt == nil {
				out[x.Kind] = x.Value
			}
		}
		return out
	}
	check := func() {
		t.Helper()
		e.srv.sql(t, "UPDATE clusters SET last_seen_at = now() WHERE id = $1", c.ID)
		e.srv.forceAlertCheck(t, c.ID)
		e.srv.checkAlerts(ctx)
	}
	report := func(cpu, cpuRequest, mem, memLimit int64, volumes string) {
		t.Helper()
		e.srv.sql(t, `INSERT INTO workload_status (app_id, desired, ready, updated, restarts, phase, cpu_millicores, cpu_request_millicores, memory_bytes, memory_limit_bytes, volumes)
			VALUES ($1, 1, 1, 1, 0, 'running', $2, $3, $4, $5, $6::jsonb)
			ON CONFLICT (app_id) DO UPDATE SET cpu_millicores = $2, cpu_request_millicores = $3, memory_bytes = $4, memory_limit_bytes = $5, volumes = $6::jsonb`,
			db.ID, cpu, cpuRequest, mem, memLimit, volumes)
	}
	// The scheduler only claims clusters it knows.
	e.srv.checkAlerts(ctx)

	// A volume 95% full opens at once (its window is a minute); memory at 95% of its limit
	// and CPU at twice its request wait out their windows.
	report(400, 200, 950<<20, 1000<<20, `[{"instance":"db-0","claim":"data-db-0","usedBytes":95,"capacityBytes":100},{"instance":"db-1","claim":"data-db-1","usedBytes":10,"capacityBytes":100}]`)
	check()
	if got := open(); len(got) != 0 {
		t.Fatalf("on the first check over: %v", got)
	}
	e.srv.sql(t, "UPDATE resource_breaches SET since = since - interval '1 minute'")
	check()
	if got := open(); len(got) != 1 || got["storage"] != 95 {
		t.Fatalf("after a minute over: %v", got)
	}
	e.srv.sql(t, "UPDATE resource_breaches SET since = since - interval '10 minutes'")
	check()
	if got := open(); len(got) != 3 || got["memory"] != 95 || got["cpu"] != 200 {
		t.Fatalf("after ten minutes over: %v", got)
	}

	// A rule for the app raises CPU's threshold above what it uses: that alert resolves.
	cpu := telemetry.DefaultAlertRules["cpu"]
	cpu.Threshold = 300
	var rules struct{ Environment []telemetry.AlertRule }
	admin.must(200, "GET", c.envPath()+"/alert-rules", nil).json(t, &rules)
	admin.must(200, "PUT", c.envPath()+"/alert-rules", map[string]any{"environment": rules.Environment, "apps": []alertRuleView{{AppID: &db.ID, AlertRule: cpu}}})
	check()
	if got := open(); len(got) != 2 || got["cpu"] != 0 {
		t.Fatalf("after raising CPU's threshold: %v", got)
	}

	// While the agent is quiet nothing changes, even if the last report would clear them.
	report(100, 200, 100<<20, 1000<<20, `[]`)
	e.srv.sql(t, "UPDATE clusters SET last_seen_at = now() - interval '10 minutes' WHERE id = $1", c.ID)
	e.srv.forceAlertCheck(t, c.ID)
	e.srv.checkAlerts(ctx)
	if got := open(); len(got) != 2 {
		t.Fatalf("with the agent quiet: %v", got)
	}
	// Back under, everything resolves and no breach is left counting.
	check()
	if got := open(); len(got) != 0 {
		t.Fatalf("back under: %v", got)
	}
	var breaches int
	if err := e.srv.pool.QueryRow(context.Background(), "SELECT count(*) FROM resource_breaches").Scan(&breaches); err != nil || breaches != 0 {
		t.Fatalf("%d breaches left: %v", breaches, err)
	}
	// Thresholds are checked.
	bad := telemetry.DefaultAlertRules["memory"]
	bad.Threshold = 120
	if r := admin.do("PUT", c.envPath()+"/alert-rules", map[string]any{"environment": []telemetry.AlertRule{bad}, "apps": []alertRuleView{}}); r.Status != 400 {
		t.Fatalf("memory above 100%%: %d %s", r.Status, r.Body)
	}
}
