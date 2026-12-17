package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

func spanRow(trace, id, parent, name, app string, start time.Time, ms int) map[string]any {
	return map[string]any{
		"TraceId": trace, "SpanId": id, "ParentSpanId": parent, "SpanName": name, "SpanKind": "Server", "ServiceName": app,
		"Timestamp": start.UTC().Format("2006-01-02 15:04:05.000000000"), "Duration": ms * 1_000_000, "StatusCode": "Unset",
		"ResourceAttributes": map[string]string{"k8s.pod.name": "pod"}, "SpanAttributes": map[string]string{"http.route": "/" + name},
	}
}

func TestObservabilityAcrossProjects(t *testing.T) {
	dev, prod := newTestStore(t), newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()

	// Shop runs staging on one cluster and production on another, which Billing's
	// production shares. A third cluster is observed but its agent never connects.
	c := e.setupCluster(admin)
	newCluster := func(name string, production bool) *cluster {
		var created struct {
			Cluster         clusterView `json:"cluster"`
			InstallManifest string      `json:"installManifest"`
		}
		admin.must(201, "POST", "/clusters", createClusterRequest{
			Name: name, BaseDomain: name + ".test", GatewayClass: "gc", GatewayNamespace: "gw-system", ClusterIssuer: "issuer",
		}).json(t, &created)
		if production {
			if err := e.srv.q.SetClusterEnvironments(context.Background(), store.SetClusterEnvironmentsParams{ID: created.Cluster.ID, Environments: []string{"prod"}}); err != nil {
				t.Fatal(err)
			}
		}
		return &cluster{ID: created.Cluster.ID, Token: tokenFrom(t, created.InstallManifest)}
	}
	pc, lost := newCluster("prod", true), newCluster("edge", false)
	var billing store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Billing"}).json(t, &billing)
	newEnvApp := func(project uuid.UUID, env string, cl *cluster, app string) (store.Environment, store.App) {
		var en store.Environment
		var a store.App
		admin.must(201, "POST", "/projects/"+project.String()+"/environments", createEnvironmentRequest{Name: env, ClusterID: cl.ID}).json(t, &en)
		admin.must(201, "POST", "/projects/"+project.String()+"/environments/"+en.ID.String()+"/apps", createAppRequest{Name: app, Spec: render.AppSpec{Image: "nginx:1"}}).json(t, &a)
		return en, a
	}
	shopStaging := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	_, shopProd := newEnvApp(c.Project.ID, "prod", pc, "web")
	_, billingProd := newEnvApp(billing.ID, "prod", pc, "api")
	newEnvApp(c.Project.ID, "edge", lost, "cdn")
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", dev.settings())
	admin.must(204, "PUT", "/clusters/"+pc.ID.String()+"/telemetry", prod.settings())
	admin.must(204, "PUT", "/clusters/"+lost.ID.String()+"/telemetry", dev.settings())
	e.connectAgent(c).serveQueries(dev)
	askedProd := e.connectAgent(pc).serveQueries(prod)

	at := time.Now().Add(-5 * time.Minute)
	dev.insert("otel_logs", logRow(shopStaging.ID.String(), at, "info", "staging line"))
	prod.insert("otel_logs",
		logRow(shopProd.ID.String(), at.Add(time.Second), "error", "shop line"),
		logRow(billingProd.ID.String(), at.Add(2*time.Second), "info", "billing line"),
	)
	prod.insert("otel_metrics_histogram",
		histogramRow(shopProd.ID.String(), at, 1, "200", 10, []int{10, 0, 0}),
		histogramRow(billingProd.ID.String(), at, 1, "500", 4, []int{0, 4, 0}),
	)
	dev.insert("otel_metrics_histogram", histogramRow(shopStaging.ID.String(), at, 1, "200", 1, []int{1, 0, 0}))
	// One request entered through Billing and called Shop, which called Shop's staging.
	crossed := strings.Repeat("c", 32)
	prod.insert("otel_traces",
		spanRow(crossed, "b1", "", "charge", billingProd.ID.String(), at, 300),
		spanRow(crossed, "s1", "b1", "order", shopProd.ID.String(), at.Add(10*time.Millisecond), 200),
	)
	dev.insert("otel_traces", spanRow(crossed, "t1", "s1", "stock", shopStaging.ID.String(), at.Add(20*time.Millisecond), 50))

	var scope struct {
		Projects []struct {
			ID           uuid.UUID
			Name         string
			Environments []struct {
				Name                            string
				Production, PullRequest, Observed bool
				Apps                            []struct{ Name string }
			}
		}
	}
	admin.must(200, "GET", "/observability/scope", nil).json(t, &scope)
	if len(scope.Projects) != 2 || scope.Projects[0].Name != "Billing" || len(scope.Projects[1].Environments) != 3 {
		t.Fatalf("scope: %+v", scope)
	}
	if envs := scope.Projects[1].Environments; envs[0].Production || !envs[1].Production || !envs[1].Observed || envs[1].Apps[0].Name != "web" {
		t.Fatalf("Shop's environments: %+v", envs)
	}

	type logsResponse struct {
		Lines []struct {
			Body, Cursor, AppID string
		}
		More        bool
		Levels      map[string]uint64
		Unavailable []struct{ ProjectName, EnvironmentName string }
	}
	logs := func(c *client, query string) logsResponse {
		var out logsResponse
		c.must(200, "GET", "/observability/logs?"+query, nil).json(t, &out)
		return out
	}
	bodies := func(r logsResponse) string {
		var b []string
		for _, l := range r.Lines {
			b = append(b, l.Body)
		}
		return strings.Join(b, ",")
	}
	all := logs(admin, "")
	if bodies(all) != "billing line,shop line,staging line" || all.Levels["info"] != 2 || all.Levels["error"] != 1 {
		t.Fatalf("every project's lines, newest first: %s %v", bodies(all), all.Levels)
	}
	// The cluster whose agent isn't connected is left out, and named.
	if len(all.Unavailable) != 1 || all.Unavailable[0].ProjectName != "Shop" || all.Unavailable[0].EnvironmentName != "edge" {
		t.Fatalf("unavailable: %+v", all.Unavailable)
	}
	for query, want := range map[string]string{
		"production=true":                     "billing line,shop line",
		"project=" + billing.ID.String():      "billing line",
		"environment=staging":                 "staging line",
		"app=" + shopProd.ID.String():         "shop line",
		"project=" + c.Project.ID.String() + "&production=true": "shop line",
	} {
		if got := bodies(logs(admin, query)); got != want {
			t.Errorf("logs?%s: %q, want %q", query, got, want)
		}
	}
	// Pages read on across clusters with the same cursor.
	first := logs(admin, "limit=2")
	if bodies(first) != "billing line,shop line" || !first.More {
		t.Fatalf("first page: %+v", first)
	}
	if second := logs(admin, "limit=2&before="+first.Lines[1].Cursor); bodies(second) != "staging line" || second.More {
		t.Fatalf("second page: %+v", second)
	}
	if r := admin.do("GET", "/observability/logs?before=yesterday", nil); r.Status != 400 {
		t.Fatalf("bad cursor: %d", r.Status)
	}

	var red struct {
		Total  *struct{ Requests, Errors uint64 }
		Groups []struct {
			Key      string
			Requests uint64
		}
	}
	admin.must(200, "GET", "/observability/red?by=app", nil).json(t, &red)
	if red.Total == nil || red.Total.Requests != 15 || red.Total.Errors != 4 || len(red.Groups) != 3 || red.Groups[0].Key != shopProd.ID.String() {
		t.Fatalf("requests across clusters: %+v", red)
	}

	type tracesResponse struct {
		Traces []struct{ TraceID, AppID, Name string }
	}
	var traces tracesResponse
	admin.must(200, "GET", "/observability/traces", nil).json(t, &traces)
	if len(traces.Traces) != 1 || traces.Traces[0].AppID != billingProd.ID.String() {
		t.Fatalf("a trace that crossed clusters is listed once, where it started: %+v", traces)
	}
	type traceResponse struct {
		Spans []struct{ SpanID, AppID string }
	}
	var trace traceResponse
	// The trace's spans come from every project, whatever the list was filtered to.
	admin.must(200, "GET", "/observability/traces/"+crossed+"?production=true", nil).json(t, &trace)
	if len(trace.Spans) != 3 || trace.Spans[0].SpanID != "b1" || trace.Spans[2].SpanID != "t1" {
		t.Fatalf("the trace's spans across projects and clusters: %+v", trace)
	}

	// Someone who may read only Billing's telemetry sees only Billing, and the clusters are
	// never asked about Shop's apps.
	_, devID := e.signIn("dev@test.local", "user")
	e.addTeam(admin, "Billing team", []uuid.UUID{billing.ID}, devID, "app:observability")
	member, _ := e.signIn("dev@test.local", "user")
	before := len(askedProd.all())
	member.must(200, "GET", "/observability/scope", nil).json(t, &scope)
	if len(scope.Projects) != 1 || scope.Projects[0].ID != billing.ID {
		t.Fatalf("the member's scope: %+v", scope)
	}
	if got := logs(member, ""); bodies(got) != "billing line" || len(got.Unavailable) != 0 {
		t.Fatalf("the member's lines: %+v", got)
	}
	trace = traceResponse{}
	member.must(200, "GET", "/observability/traces/"+crossed, nil).json(t, &trace)
	if len(trace.Spans) != 1 || trace.Spans[0].SpanID != "b1" {
		t.Fatalf("the member's part of the trace: %+v", trace)
	}
	for _, p := range askedProd.all()[before:] {
		if strings.Contains(p.Params["apps"], shopProd.ID.String()) || !strings.Contains(p.Params["apps"], billingProd.ID.String()) {
			t.Fatalf("the member's query named %s", p.Params["apps"])
		}
	}
	if r := member.do("GET", "/observability/logs?project="+c.Project.ID.String(), nil); r.Status != 404 {
		t.Fatalf("a project the member can't see: %d", r.Status)
	}
	if r := member.do("GET", "/observability/logs?app="+shopProd.ID.String(), nil); r.Status != 404 {
		t.Fatalf("an app the member can't read: %d", r.Status)
	}
	var alerts struct{ Alerts []any }
	member.must(200, "GET", "/observability/alerts", nil).json(t, &alerts)
	if alerts.Alerts == nil {
		t.Fatal("alerts should be an empty list")
	}

	// Reads are recorded in each environment they covered, once an hour.
	logs(admin, "q=line")
	envs := map[string]int{}
	for _, ev := range admin.audit("&action=environment.logs_search") {
		if ev.Action == "environment.logs_search" {
			envs[ev.TargetID]++
		}
	}
	if len(envs) != 4 {
		t.Fatalf("log searches recorded in %d environments, want every observed one, the unreachable included: %v", len(envs), envs)
	}
	for env, n := range envs {
		if n > 2 { // The admin's and the member's
			t.Fatalf("%d records in %s", n, env)
		}
	}
}
