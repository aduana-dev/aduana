package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/telemetry"
)

const (
	alertTick  = 15 * time.Second // How often a replica looks for clusters due
	alertEvery = time.Minute      // How often each observed cluster is evaluated
	// alertHistory is how long resolved alerts stay listed, the same as telemetry is kept.
	alertHistory = 7 * 24 * time.Hour
)

// --- Evaluating ---

// RunAlerts evaluates the RED alerts of every observed cluster once a minute until ctx
// ends. Each cluster costs one query, sent through its agent.
func (s *Server) RunAlerts(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	t := time.NewTicker(alertTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "alerts", s.checkAlerts)
		}
	}
}

func (s *Server) checkAlerts(ctx context.Context) {
	if err := s.q.EnsureAlertChecks(ctx); err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "alerts: scheduling clusters", "error", err)
		}
		return
	}
	ids, err := s.q.ClaimAlertChecks(ctx, int32(alertEvery/time.Second))
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "alerts: claiming clusters", "error", err)
		}
		return
	}
	for _, id := range ids {
		s.checkClusterAlerts(ctx, id)
	}
}

// checkClusterAlerts evaluates one cluster and records how that went.
func (s *Server) checkClusterAlerts(ctx context.Context, clusterID uuid.UUID) {
	if err := s.endTimesOff(ctx, clusterID); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "alerts: turning rules back on", "cluster", clusterID, "error", err)
	}
	failure := ""
	if err := s.evaluateAlerts(ctx, clusterID); err != nil {
		if ctx.Err() != nil {
			return
		}
		var se storeError
		switch {
		case errors.Is(err, errAgentOffline):
			failure = "the cluster's agent is offline"
		case errors.As(err, &se):
			failure = se.message
		default:
			failure = "something went wrong"
			slog.ErrorContext(ctx, "alerts: evaluating", "cluster", clusterID, "error", err)
		}
	}
	if err := s.q.FinishAlertCheck(ctx, store.FinishAlertCheckParams{ClusterID: clusterID, Error: failure}); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "alerts: recording a check", "cluster", clusterID, "error", err)
	}
}

// endTimesOff turns back on the cluster's rules and silenced alerts whose time off has
// run out, each in the Activity panel.
func (s *Server) endTimesOff(ctx context.Context, clusterID uuid.UUID) error {
	rules, err := s.q.EndedAlertRuleRanges(ctx, clusterID)
	if err != nil {
		return err
	}
	for _, r := range rules {
		changes := map[string]any{"kind": r.Kind, "summary": "back on after its time off ran out"}
		if r.AppID != nil {
			changes["app"] = *r.AppID
		}
		ev := audit.Event{Action: "environment.alert_rule_reenable", TargetType: "environment", TargetID: r.EnvironmentID.String(), ProjectID: &r.ProjectID, Changes: changes}
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
			n, err := q.ClearAlertRuleRange(ctx, store.ClearAlertRuleRangeParams{EnvironmentID: r.EnvironmentID, AppID: r.AppID, Kind: r.Kind})
			if err != nil {
				return err
			}
			if n == 0 {
				return audit.ErrNoChange // Another replica did
			}
			return notifyAgent(ctx, q, agentEvent{Env: r.EnvironmentID})
		})
		if err != nil && !errors.Is(err, audit.ErrNoChange) {
			return err
		}
	}
	custom, err := s.q.EndedCustomAlertRuleRanges(ctx, clusterID)
	if err != nil {
		return err
	}
	for _, r := range custom {
		ev := audit.Event{Action: "environment.alert_rule_reenable", TargetType: "environment", TargetID: r.EnvironmentID.String(), ProjectID: &r.ProjectID,
			Changes: map[string]any{"kind": telemetry.AlertCustom, "rule": r.ID, "name": r.Name, "summary": "back on after its time off ran out"}}
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
			n, err := q.ClearCustomAlertRuleRange(ctx, r.ID)
			if err != nil {
				return err
			}
			if n == 0 {
				return audit.ErrNoChange
			}
			return notifyAgent(ctx, q, agentEvent{Env: r.EnvironmentID})
		})
		if err != nil && !errors.Is(err, audit.ErrNoChange) {
			return err
		}
	}
	silences, err := s.q.EndedAlertSilences(ctx, clusterID)
	if err != nil {
		return err
	}
	for _, si := range silences {
		ev := audit.Event{Action: "alert.enable", TargetType: "app", TargetID: si.AppID.String(), ProjectID: &si.ProjectID,
			Changes: map[string]any{"kind": si.Kind, "name": si.RuleName, "summary": "back on after its time off ran out"}}
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
			n, err := q.DeleteEndedAlertSilence(ctx, si.ID)
			if err != nil {
				return err
			}
			if n == 0 {
				return audit.ErrNoChange
			}
			return notifyAgent(ctx, q, agentEvent{Env: si.EnvironmentID})
		})
		if err != nil && !errors.Is(err, audit.ErrNoChange) {
			return err
		}
	}
	return nil
}

// silenceKey is one app's alert of a built-in kind, or of a custom rule.
type silenceKey struct {
	app  uuid.UUID
	kind string
	rule uuid.UUID
}

func silenceKeyOf(app uuid.UUID, kind string, rule *uuid.UUID) silenceKey {
	k := silenceKey{app: app, kind: kind}
	if rule != nil {
		k.rule = *rule
	}
	return k
}

type alertKey struct {
	app  uuid.UUID
	kind string
}

// alertRules resolves the rule for each app and kind: the app's own, else its
// environment's, else the built-in one.
type alertRules struct {
	env map[uuid.UUID]map[string]telemetry.AlertRule
	app map[uuid.UUID]map[string]telemetry.AlertRule
}

func newAlertRules(rows []store.AlertRule) alertRules {
	r := alertRules{env: map[uuid.UUID]map[string]telemetry.AlertRule{}, app: map[uuid.UUID]map[string]telemetry.AlertRule{}}
	for _, row := range rows {
		rule := telemetry.AlertRule{Kind: row.Kind, Enabled: row.Enabled, Threshold: row.Threshold, WindowMinutes: int(row.WindowMinutes), MinRequests: int(row.MinRequests),
			OffRange: telemetry.OffRange{DisabledFrom: row.DisabledFrom, DisabledUntil: row.DisabledUntil}}
		set, id := r.env, row.EnvironmentID
		if row.AppID != nil {
			set, id = r.app, *row.AppID
		}
		if set[id] == nil {
			set[id] = map[string]telemetry.AlertRule{}
		}
		set[id][row.Kind] = rule
	}
	return r
}

func (r alertRules) forEnvironment(env uuid.UUID, kind string) telemetry.AlertRule {
	if rule, ok := r.env[env][kind]; ok {
		return rule
	}
	return telemetry.DefaultAlertRules[kind]
}

func (r alertRules) forApp(env, app uuid.UUID, kind string) telemetry.AlertRule {
	if rule, ok := r.app[app][kind]; ok {
		return rule
	}
	return r.forEnvironment(env, kind)
}

// evaluateAlerts reads a cluster's apps' latest minutes and opens, updates and resolves
// their alerts. When the cluster can't be read, its alerts stay as they are.
func (s *Server) evaluateAlerts(ctx context.Context, clusterID uuid.UUID) error {
	c, err := s.q.GetCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	apps, err := s.q.ClusterAlertApps(ctx, clusterID)
	if err != nil {
		return err
	}
	ruleRows, err := s.q.ClusterAlertRules(ctx, clusterID)
	if err != nil {
		return err
	}
	openRows, err := s.q.ClusterOpenAlerts(ctx, clusterID)
	if err != nil {
		return err
	}
	silenceRows, err := s.q.ClusterAlertSilences(ctx, clusterID)
	if err != nil {
		return err
	}
	silenced := map[silenceKey]bool{}
	for _, si := range silenceRows {
		silenced[silenceKeyOf(si.AppID, si.Kind, si.RuleID)] = true
	}
	rules := newAlertRules(ruleRows)
	if err := s.evaluateResourceAlerts(ctx, c, apps, rules, openRows, silenced); err != nil {
		return err
	}
	// The rest is judged on request metrics.
	var redRows []store.Alert
	open := map[alertKey]store.Alert{}
	for _, a := range openRows {
		if telemetry.IsResourceAlert(a.Kind) {
			continue
		}
		redRows = append(redRows, a)
		if a.Kind != telemetry.AlertCustom {
			open[alertKey{a.AppID, a.Kind}] = a
		}
	}
	openRows = redRows
	// Without request metrics nothing can be judged, so whatever is open resolves.
	t := render.ParseTelemetry(c.Telemetry)
	if !t.Enabled || !t.Metrics.On {
		for _, a := range openRows {
			if err := s.resolveAlert(ctx, a, "the cluster no longer sends request metrics"); err != nil {
				return err
			}
		}
		return nil
	}
	var scope telemetry.Scope
	for _, a := range apps {
		scope.Apps = append(scope.Apps, a.ID)
	}
	end := time.Now().UTC().Add(-metricsLag).Truncate(time.Minute)
	window := telemetry.Window{From: end.Add(-telemetry.AlertLookback), To: end, Step: time.Minute}
	series, err := telemetry.RedBy(ctx, s.clusterRunner(c), scope, window, telemetry.ByApp)
	if err != nil {
		return err
	}
	points := map[string][]telemetry.RedPoint{}
	for _, sr := range series {
		points[sr.Key] = sr.Points
	}
	// An app that served nothing in the whole lookback still has its minutes, all quiet.
	quiet := make([]telemetry.RedPoint, 0, int(telemetry.AlertLookback/time.Minute))
	for t := window.From; t.Before(window.To); t = t.Add(time.Minute) {
		quiet = append(quiet, telemetry.RedPoint{T: t})
	}
	now := time.Now()
	for _, app := range apps {
		p, ok := points[app.ID.String()]
		if !ok {
			p = quiet
		}
		for _, kind := range telemetry.RedAlertKinds {
			rule := rules.forApp(app.EnvironmentID, app.ID, kind)
			current, isOpen := open[alertKey{app.ID, kind}]
			var reading telemetry.Reading
			switch {
			case !rule.On(now):
			case silenced[silenceKeyOf(app.ID, kind, nil)]: // Turned off for this app
			case app.StoppedAt != nil: // Shut down on purpose: silence and errors are expected
			default:
				reading = telemetry.Evaluate(rule, p, isOpen)
			}
			switch {
			case reading.Firing && !isOpen:
				err = s.openAlert(ctx, app, rule, reading)
			case reading.Firing && kind != telemetry.AlertTraffic:
				err = s.q.UpdateAlertValue(ctx, store.UpdateAlertValueParams{ID: current.ID, Value: reading.Value, HigherIsWorse: true})
			case !reading.Firing && isOpen:
				err = s.resolveAlert(ctx, current, "")
			}
			if err != nil {
				return err
			}
		}
	}
	return s.evaluateCustomAlerts(ctx, c, apps, openRows, silenced, end)
}

// agentQuiet is how long since an agent last reported before its apps' usage is too old
// to judge.
const agentQuiet = 3 * time.Minute

// resourceReading is how much of what it may use an app uses for a usage alert, in
// percent, and whether there is anything to judge: an app without volumes, limits or
// requests has none.
func resourceReading(kind string, u store.ClusterResourceUsageRow) (float64, bool) {
	switch kind {
	case telemetry.AlertStorage:
		var volumes []volumeRecord
		if json.Unmarshal(u.Volumes, &volumes) != nil {
			return 0, false
		}
		fullest, any := 0.0, false
		for _, v := range volumes {
			if v.CapacityBytes > 0 {
				fullest, any = max(fullest, 100*float64(v.UsedBytes)/float64(v.CapacityBytes)), true
			}
		}
		return fullest, any
	case telemetry.AlertMemory:
		if u.MemoryBytes == nil || u.MemoryLimitBytes <= 0 {
			return 0, false
		}
		return 100 * float64(*u.MemoryBytes) / float64(u.MemoryLimitBytes), true
	case telemetry.AlertCPU:
		if u.CpuMillicores == nil || u.CpuRequestMillicores <= 0 {
			return 0, false
		}
		return 100 * float64(*u.CpuMillicores) / float64(u.CpuRequestMillicores), true
	}
	return 0, false
}

// evaluateResourceAlerts judges storage, memory and CPU on what each app's agent last
// reported. An alert opens once usage has stayed over the threshold for the rule's window,
// and resolves at the first check under it. While the agent is quiet, they stay as they are.
func (s *Server) evaluateResourceAlerts(ctx context.Context, c store.Cluster, apps []store.ClusterAlertAppsRow, rules alertRules, openRows []store.Alert, silenced map[silenceKey]bool) error {
	if c.LastSeenAt == nil || time.Since(*c.LastSeenAt) > agentQuiet {
		return nil
	}
	usageRows, err := s.q.ClusterResourceUsage(ctx, c.ID)
	if err != nil {
		return err
	}
	usage := map[uuid.UUID]store.ClusterResourceUsageRow{}
	for _, u := range usageRows {
		usage[u.AppID] = u
	}
	breachRows, err := s.q.ClusterResourceBreaches(ctx, c.ID)
	if err != nil {
		return err
	}
	breaches := map[alertKey]time.Time{}
	for _, b := range breachRows {
		breaches[alertKey{b.AppID, b.Kind}] = b.Since
	}
	open := map[alertKey]store.Alert{}
	for _, a := range openRows {
		if telemetry.IsResourceAlert(a.Kind) {
			open[alertKey{a.AppID, a.Kind}] = a
		}
	}
	now := time.Now()
	for _, app := range apps {
		u, reported := usage[app.ID]
		for _, kind := range telemetry.ResourceAlertKinds {
			rule := rules.forApp(app.EnvironmentID, app.ID, kind)
			key := alertKey{app.ID, kind}
			var value float64
			over := false
			if reported && rule.On(now) && !silenced[silenceKeyOf(app.ID, kind, nil)] && app.StoppedAt == nil {
				var judged bool
				value, judged = resourceReading(kind, u)
				over = judged && value > rule.Threshold
			}
			since, breaching := breaches[key]
			switch {
			case over && !breaching:
				if err := s.q.StartResourceBreach(ctx, store.StartResourceBreachParams{AppID: app.ID, Kind: kind}); err != nil {
					return err
				}
				since = now
			case !over && breaching:
				if err := s.q.EndResourceBreach(ctx, store.EndResourceBreachParams{AppID: app.ID, Kind: kind}); err != nil {
					return err
				}
			}
			// Checks come about a minute apart, so a little slack lets a window of n
			// minutes open at the nth check after the first one over.
			lasted := now.Sub(since) >= time.Duration(rule.WindowMinutes)*time.Minute-15*time.Second
			current, isOpen := open[key]
			switch {
			case over && !isOpen && lasted:
				err = s.openAlert(ctx, app, rule, telemetry.Reading{Firing: true, Value: value})
			case over && isOpen:
				err = s.q.UpdateAlertValue(ctx, store.UpdateAlertValueParams{ID: current.ID, Value: value, HigherIsWorse: true})
			case !over && isOpen:
				err = s.resolveAlert(ctx, current, "")
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// customRule is a stored custom rule as the telemetry package judges it.
func customRule(row store.CustomAlertRule) telemetry.CustomRule {
	return telemetry.CustomRule{Name: row.Name, Enabled: row.Enabled, Measure: row.Measure, Comparison: row.Comparison, Threshold: row.Threshold,
		WindowMinutes: int(row.WindowMinutes), MinRequests: int(row.MinRequests),
		RequestFilter: telemetry.RequestFilter{Route: row.Route, Method: row.Method, Status: row.Status},
		OffRange:      telemetry.OffRange{DisabledFrom: row.DisabledFrom, DisabledUntil: row.DisabledUntil}}
}

// evaluateCustomAlerts judges the cluster's custom rules that are on, each with one query
// over its own window and filter, and resolves alerts whose rule was turned off or deleted.
func (s *Server) evaluateCustomAlerts(ctx context.Context, c store.Cluster, apps []store.ClusterAlertAppsRow, openRows []store.Alert, silenced map[silenceKey]bool, end time.Time) error {
	rows, err := s.q.ClusterCustomAlertRules(ctx, c.ID)
	if err != nil {
		return err
	}
	type key struct{ app, rule uuid.UUID }
	open := map[key]store.Alert{}
	for _, a := range openRows {
		if a.Kind == telemetry.AlertCustom && a.RuleID != nil {
			open[key{a.AppID, *a.RuleID}] = a
		}
	}
	judged := map[key]bool{}
	for _, row := range rows {
		rule := customRule(row)
		var targets []store.ClusterAlertAppsRow
		var scope telemetry.Scope
		for _, a := range apps {
			if a.EnvironmentID == row.EnvironmentID && (row.AppID == nil || *row.AppID == a.ID) {
				targets = append(targets, a)
				scope.Apps = append(scope.Apps, a.ID)
			}
		}
		if len(targets) == 0 {
			continue
		}
		span := time.Duration(rule.WindowMinutes) * time.Minute
		series, err := telemetry.RedFiltered(ctx, s.clusterRunner(c), scope, telemetry.Window{From: end.Add(-span), To: end, Step: span}, telemetry.ByApp, rule.RequestFilter)
		if err != nil {
			return err
		}
		totals := map[string]telemetry.RedStats{}
		for _, sr := range series {
			totals[sr.Key] = sr.RedStats
		}
		for _, app := range targets {
			k := key{app.ID, row.ID}
			judged[k] = true
			current, isOpen := open[k]
			var reading telemetry.Reading
			if app.StoppedAt == nil && !silenced[silenceKeyOf(app.ID, telemetry.AlertCustom, &row.ID)] {
				reading = rule.Judge(totals[app.ID.String()], row.AppID != nil, isOpen)
			}
			switch {
			case reading.Firing && !isOpen:
				err = s.openCustomAlert(ctx, app, row, reading)
			case reading.Firing:
				err = s.q.UpdateAlertValue(ctx, store.UpdateAlertValueParams{ID: current.ID, Value: reading.Value, HigherIsWorse: rule.HigherIsWorse()})
			case isOpen:
				err = s.resolveAlert(ctx, current, "")
			}
			if err != nil {
				return err
			}
		}
	}
	for k, a := range open {
		if !judged[k] {
			if err := s.resolveAlert(ctx, a, "its rule was turned off or no longer covers the app"); err != nil {
				return err
			}
		}
	}
	return nil
}

var measureWords = map[string]string{
	telemetry.MeasureRate: "requests a minute", telemetry.MeasureErrorRate: "error rate",
	telemetry.MeasureP50: "p50", telemetry.MeasureP95: "p95", telemetry.MeasureP99: "p99",
}

// customSummary says what a custom rule saw, for the Activity panel.
func customSummary(rule telemetry.CustomRule, value float64) string {
	unit := func(v float64) string {
		switch rule.Measure {
		case telemetry.MeasureRate:
			return fmt.Sprintf("%.1f", v)
		case telemetry.MeasureErrorRate:
			return fmt.Sprintf("%.1f%%", v)
		default:
			return fmt.Sprintf("%.0f ms", v)
		}
	}
	return fmt.Sprintf("%s was %s over %d min (alerts %s %s)", measureWords[rule.Measure], unit(value), rule.WindowMinutes, rule.Comparison, unit(rule.Threshold))
}

func (s *Server) openCustomAlert(ctx context.Context, app store.ClusterAlertAppsRow, row store.CustomAlertRule, reading telemetry.Reading) error {
	rule := customRule(row)
	ev := audit.Event{Action: "alert.open", TargetType: "app", TargetID: app.ID.String(), ProjectID: &app.ProjectID,
		Changes: map[string]any{"app": app.Name, "kind": telemetry.AlertCustom, "rule": row.ID, "name": row.Name, "value": reading.Value,
			"threshold": row.Threshold, "windowMinutes": row.WindowMinutes, "summary": customSummary(rule, reading.Value)}}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		a, err := q.OpenCustomAlert(ctx, store.OpenCustomAlertParams{ProjectID: app.ProjectID, EnvironmentID: app.EnvironmentID, AppID: app.ID,
			Threshold: row.Threshold, WindowMinutes: row.WindowMinutes, Value: reading.Value, RuleID: &row.ID, RuleName: row.Name,
			Measure: row.Measure, Comparison: row.Comparison})
		if errors.Is(err, pgx.ErrNoRows) {
			return audit.ErrNoChange
		}
		if err != nil {
			return err
		}
		ev.Changes.(map[string]any)["alert"] = a.ID
		return notifyAgent(ctx, q, agentEvent{Env: app.EnvironmentID})
	})
}

// alertSummary says what an alert saw, for the Activity panel.
func alertSummary(kind string, threshold float64, window int32, value float64) string {
	switch kind {
	case telemetry.AlertErrors:
		return fmt.Sprintf("%.1f%% of requests failed over %d min (alerts above %g%%)", value, window, threshold)
	case telemetry.AlertDuration:
		return fmt.Sprintf("p95 was %.0f ms over %d min (alerts above %g ms)", value, window, threshold)
	case telemetry.AlertStorage:
		return fmt.Sprintf("A volume was %.0f%% full (alerts above %g%%)", value, threshold)
	case telemetry.AlertMemory:
		return fmt.Sprintf("Memory at %.0f%% of the limits for %d min (alerts above %g%%)", value, window, threshold)
	case telemetry.AlertCPU:
		return fmt.Sprintf("CPU at %.0f%% of the requests for %d min (alerts above %g%%)", value, window, threshold)
	default:
		return fmt.Sprintf("No requests for %d min, after %.1f a minute", window, value)
	}
}

func (s *Server) openAlert(ctx context.Context, app store.ClusterAlertAppsRow, rule telemetry.AlertRule, reading telemetry.Reading) error {
	ev := audit.Event{Action: "alert.open", TargetType: "app", TargetID: app.ID.String(), ProjectID: &app.ProjectID,
		Changes: map[string]any{"app": app.Name, "kind": rule.Kind, "value": reading.Value, "threshold": rule.Threshold, "windowMinutes": rule.WindowMinutes,
			"summary": alertSummary(rule.Kind, rule.Threshold, int32(rule.WindowMinutes), reading.Value)}}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		a, err := q.OpenAlert(ctx, store.OpenAlertParams{ProjectID: app.ProjectID, EnvironmentID: app.EnvironmentID, AppID: app.ID,
			Kind: rule.Kind, Threshold: rule.Threshold, WindowMinutes: int32(rule.WindowMinutes), Value: reading.Value})
		if errors.Is(err, pgx.ErrNoRows) {
			return audit.ErrNoChange // Another replica opened it
		}
		if err != nil {
			return err
		}
		ev.Changes.(map[string]any)["alert"] = a.ID
		return notifyAgent(ctx, q, agentEvent{Env: app.EnvironmentID}) // Canvases show the flag
	})
}

func (s *Server) resolveAlert(ctx context.Context, a store.Alert, why string) error {
	summary := "Back within the threshold"
	if a.Kind == telemetry.AlertStorage {
		summary = "Back below the threshold"
	}
	if a.Kind == telemetry.AlertTraffic {
		summary = "Requests arrive again"
	}
	if why != "" {
		summary = "Closed: " + why
	}
	ev := audit.Event{Action: "alert.resolve", TargetType: "app", TargetID: a.AppID.String(), ProjectID: &a.ProjectID,
		Changes: map[string]any{"alert": a.ID, "kind": a.Kind, "name": a.RuleName, "peak": a.Peak, "openedAt": a.OpenedAt, "summary": summary}}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if _, err := q.ResolveAlert(ctx, a.ID); errors.Is(err, pgx.ErrNoRows) {
			return audit.ErrNoChange
		} else if err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: a.EnvironmentID})
	})
}

// --- Reading and acknowledging ---

// alertsStatus says whether an environment's alerts are being evaluated.
type alertsStatus struct {
	Observed  bool       `json:"observed"` // The cluster sends request metrics
	CheckedAt *time.Time `json:"checkedAt"`
	Error     string     `json:"error"`
}

func (s *Server) environmentAlertsStatus(ctx context.Context, env store.Environment) (alertsStatus, error) {
	c, err := s.q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return alertsStatus{}, err
	}
	t := render.ParseTelemetry(c.Telemetry)
	st := alertsStatus{Observed: t.Enabled && t.Metrics.On}
	check, err := s.q.GetAlertCheck(ctx, env.ClusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	st.CheckedAt, st.Error = check.CheckedAt, check.Error
	return st, nil
}

// listAlerts is an environment's open alerts and those resolved in the last 7 days.
func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	alerts, err := s.q.EnvironmentAlerts(ctx, store.EnvironmentAlertsParams{EnvironmentID: env.ID, Since: time.Now().Add(-alertHistory)})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if alerts == nil {
		alerts = []store.Alert{}
	}
	st, err := s.environmentAlertsStatus(ctx, env)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	silences, err := s.q.EnvironmentAlertSilences(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if silences == nil {
		silences = []store.AlertSilence{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts, "silences": silences, "status": st})
}

// acknowledgeAlert marks an alert as seen and closes it. If its rule still holds at the
// next check, a new alert opens: only turning the rule off keeps it quiet.
func (s *Server) acknowledgeAlert(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "alertID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	sess := sessionFrom(ctx)
	var out store.Alert
	ev := audit.Event{Action: "alert.acknowledge", TargetType: "alert", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		a, err := q.AcknowledgeAlert(ctx, store.AcknowledgeAlertParams{ID: id, EnvironmentID: env.ID, UserID: &sess.UserID, Label: sess.User.DisplayName})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound // Not this environment's, or already closed
		}
		if err != nil {
			return err
		}
		out = a
		ev.TargetType, ev.TargetID = "app", a.AppID.String()
		ev.Changes = map[string]any{"alert": a.ID, "kind": a.Kind, "name": a.RuleName}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// disableAlert turns an alert's rule off for its app alone: now until a time, from one
// time until another, or until someone turns it back on. If that covers now, the alert
// closes.
func (s *Server) disableAlert(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "alertID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var body struct {
		From  *time.Time `json:"from"`
		Until *time.Time `json:"until"`
	}
	if err := decode(r, &body); err != nil {
		s.fail(w, r, err)
		return
	}
	now := time.Now()
	from := now
	if body.From != nil && body.From.After(now) {
		from = *body.From
	}
	if err := telemetry.ValidOff(&from, body.Until, false, now); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	ctx := r.Context()
	sess := sessionFrom(ctx)
	var out store.AlertSilence
	ev := audit.Event{Action: "alert.disable", TargetType: "alert", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		a, err := q.GetEnvironmentAlert(ctx, store.GetEnvironmentAlertParams{ID: id, EnvironmentID: env.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if a.Kind == telemetry.AlertCustom && a.RuleID == nil {
			return conflict("the alert's rule was deleted")
		}
		out, err = q.UpsertAlertSilence(ctx, store.UpsertAlertSilenceParams{EnvironmentID: env.ID, AppID: a.AppID, Kind: a.Kind, RuleID: a.RuleID,
			RuleName: a.RuleName, DisabledFrom: from, DisabledUntil: body.Until, CreatedBy: &sess.UserID, CreatedLabel: sess.User.DisplayName})
		if err != nil {
			return err
		}
		if !from.After(now) && a.ResolvedAt == nil {
			if _, err := q.ResolveAlert(ctx, a.ID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		ev.TargetType, ev.TargetID = "app", a.AppID.String()
		ev.Changes = map[string]any{"alert": a.ID, "kind": a.Kind, "name": a.RuleName, "from": from, "until": body.Until}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// enableAlert turns an alert that was off for one app back on.
func (s *Server) enableAlert(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "silenceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "alert.enable", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		si, err := q.DeleteAlertSilence(ctx, store.DeleteAlertSilenceParams{ID: id, EnvironmentID: env.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		ev.TargetType, ev.TargetID = "app", si.AppID.String()
		ev.Changes = map[string]any{"kind": si.Kind, "name": si.RuleName}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Rules ---

type alertRuleView struct {
	AppID *uuid.UUID `json:"appId"` // Nil for the environment's own
	telemetry.AlertRule
}

// alertRulesView is what the rules dialog shows: the built-in rules, the environment's
// (built-in where unchanged), and each app's own where it has one.
func (s *Server) alertRulesView(ctx context.Context, env store.Environment) (map[string]any, error) {
	rows, err := s.q.EnvironmentAlertRules(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	rules := newAlertRules(rows)
	envRules, defaults := []telemetry.AlertRule{}, []telemetry.AlertRule{}
	for _, kind := range telemetry.AlertKinds {
		envRules = append(envRules, rules.forEnvironment(env.ID, kind))
		defaults = append(defaults, telemetry.DefaultAlertRules[kind])
	}
	apps := []alertRuleView{}
	for _, row := range rows {
		if row.AppID != nil {
			apps = append(apps, alertRuleView{AppID: row.AppID, AlertRule: rules.app[*row.AppID][row.Kind]})
		}
	}
	custom, err := s.q.EnvironmentCustomAlertRules(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	views := []customRuleView{}
	for _, row := range custom {
		views = append(views, viewCustomRule(row))
	}
	return map[string]any{"defaults": defaults, "environment": envRules, "apps": apps, "custom": views}, nil
}

func (s *Server) getAlertRules(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view, err := s.alertRulesView(r.Context(), env)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// setAlertRules replaces an environment's rules: its own for each kind, and the apps'
// overrides. A rule equal to what it would inherit isn't stored, so a later change of the
// default or the environment's rule reaches it.
func (s *Server) setAlertRules(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var body struct {
		Environment []telemetry.AlertRule `json:"environment"`
		Apps        []alertRuleView       `json:"apps"`
	}
	if err := decode(r, &body); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	appRows, err := s.q.ListApps(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := map[uuid.UUID]string{}
	for _, a := range appRows {
		names[a.ID] = a.Name
	}
	envRules := map[string]telemetry.AlertRule{}
	for _, rule := range body.Environment {
		rule = rule.Normalized()
		if err := rule.Validate(); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		if _, dup := envRules[rule.Kind]; dup {
			s.fail(w, r, badRequest("each alert appears once for the environment"))
			return
		}
		envRules[rule.Kind] = rule
	}
	seen := map[alertKey]bool{}
	for i := range body.Apps {
		body.Apps[i].AlertRule = body.Apps[i].Normalized()
		rule := body.Apps[i]
		if rule.AppID == nil {
			s.fail(w, r, badRequest("an app's rule names the app"))
			return
		}
		if _, ok := names[*rule.AppID]; !ok {
			s.fail(w, r, badRequest("an app's rule names an app of another environment"))
			return
		}
		if err := rule.Validate(); err != nil {
			s.fail(w, r, badRequest(fmt.Sprintf("%s: %s", names[*rule.AppID], err)))
			return
		}
		if seen[alertKey{*rule.AppID, rule.Kind}] {
			s.fail(w, r, badRequest("each alert appears once per app"))
			return
		}
		seen[alertKey{*rule.AppID, rule.Kind}] = true
	}
	inherited := func(kind string) telemetry.AlertRule {
		if rule, ok := envRules[kind]; ok {
			return rule
		}
		return telemetry.DefaultAlertRules[kind]
	}
	changed := map[string]any{"environment": body.Environment, "apps": len(body.Apps)}
	ev := audit.Event{Action: "environment.alert_rules_update", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID, Changes: changed}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.DeleteEnvironmentAlertRules(ctx, env.ID); err != nil {
			return err
		}
		insert := func(app *uuid.UUID, rule telemetry.AlertRule) error {
			return q.InsertAlertRule(ctx, store.InsertAlertRuleParams{EnvironmentID: env.ID, AppID: app, Kind: rule.Kind, Enabled: rule.Enabled,
				Threshold: rule.Threshold, WindowMinutes: int32(rule.WindowMinutes), MinRequests: int32(rule.MinRequests),
				DisabledFrom: rule.DisabledFrom, DisabledUntil: rule.DisabledUntil})
		}
		for _, rule := range envRules {
			if !rule.Equal(telemetry.DefaultAlertRules[rule.Kind]) {
				if err := insert(nil, rule); err != nil {
					return err
				}
			}
		}
		for _, rule := range body.Apps {
			if !rule.AlertRule.Equal(inherited(rule.Kind)) {
				if err := insert(rule.AppID, rule.AlertRule); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view, err := s.alertRulesView(ctx, env)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// environmentAlertFlags lists the open alerts of an environment's apps, for the canvas.
type alertFlag struct {
	ID         uuid.UUID `json:"id"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`       // A custom rule's
	Measure    string    `json:"measure"`    // A custom rule's
	Comparison string    `json:"comparison"` // A custom rule's
	Value      float64   `json:"value"`
	Threshold  float64   `json:"threshold"`
	OpenedAt   time.Time `json:"openedAt"`
}

func (s *Server) environmentAlertFlags(ctx context.Context, env uuid.UUID) (map[string][]alertFlag, error) {
	rows, err := s.q.EnvironmentOpenAlerts(ctx, env)
	if err != nil {
		return nil, err
	}
	out := map[string][]alertFlag{}
	for _, a := range rows {
		out[a.AppID.String()] = append(out[a.AppID.String()], alertFlag{ID: a.ID, Kind: a.Kind, Name: a.RuleName, Measure: a.Measure, Comparison: a.Comparison, Value: a.Value, Threshold: a.Threshold,
			OpenedAt: a.OpenedAt})
	}
	return out, nil
}

// --- Custom rules ---

// maxCustomRules keeps an environment's checks to a few queries a minute.
const maxCustomRules = 25

type customRuleView struct {
	ID    uuid.UUID  `json:"id"`
	AppID *uuid.UUID `json:"appId"` // Nil for each app of the environment
	telemetry.CustomRule
	UpdatedAt time.Time `json:"updatedAt"`
}

func viewCustomRule(row store.CustomAlertRule) customRuleView {
	return customRuleView{ID: row.ID, AppID: row.AppID, CustomRule: customRule(row), UpdatedAt: row.UpdatedAt}
}

type customRuleRequest struct {
	AppID *uuid.UUID `json:"appId"`
	telemetry.CustomRule
}

// checkCustomRule validates a rule and tidies what people type.
func (s *Server) checkCustomRule(ctx context.Context, env store.Environment, req *customRuleRequest) error {
	req.Name = strings.TrimSpace(req.Name)
	req.Route = strings.TrimSpace(req.Route)
	req.Method = strings.ToUpper(strings.TrimSpace(req.Method))
	req.Status = strings.ToLower(strings.TrimSpace(req.Status))
	if req.Ended(time.Now()) {
		req.OffRange = telemetry.OffRange{}
	}
	if err := req.Validate(); err != nil {
		return badRequest(err.Error())
	}
	if req.AppID != nil {
		if _, err := s.q.GetApp(ctx, store.GetAppParams{ID: *req.AppID, EnvironmentID: env.ID}); errors.Is(err, pgx.ErrNoRows) {
			return badRequest("the rule names an app of another environment")
		} else if err != nil {
			return err
		}
	}
	return nil
}

func customRuleChanges(req customRuleRequest) map[string]any {
	return map[string]any{"name": req.Name, "app": req.AppID, "enabled": req.Enabled, "measure": req.Measure, "comparison": req.Comparison,
		"threshold": req.Threshold, "windowMinutes": req.WindowMinutes, "minRequests": req.MinRequests,
		"route": req.Route, "method": req.Method, "status": req.Status, "disabledFrom": req.DisabledFrom, "disabledUntil": req.DisabledUntil}
}

func (s *Server) createCustomAlertRule(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req customRuleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if err := s.checkCustomRule(ctx, env, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	var out store.CustomAlertRule
	ev := audit.Event{Action: "environment.alert_rule_create", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID, Changes: customRuleChanges(req)}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		n, err := q.CountCustomAlertRules(ctx, env.ID)
		if err != nil {
			return err
		}
		if n >= maxCustomRules {
			return conflict(fmt.Sprintf("an environment has at most %d rules of its own", maxCustomRules))
		}
		out, err = q.CreateCustomAlertRule(ctx, store.CreateCustomAlertRuleParams{EnvironmentID: env.ID, AppID: req.AppID, Name: req.Name, Enabled: req.Enabled,
			Measure: req.Measure, Comparison: req.Comparison, Threshold: req.Threshold, WindowMinutes: int32(req.WindowMinutes), MinRequests: int32(req.MinRequests),
			Route: req.Route, Method: req.Method, Status: req.Status, DisabledFrom: req.DisabledFrom, DisabledUntil: req.DisabledUntil})
		ev.Changes.(map[string]any)["rule"] = out.ID
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewCustomRule(out))
}

// updateCustomAlertRule changes a rule. When what it judges changes, its open alerts
// close, and the next check opens them again if the new rule holds.
func (s *Server) updateCustomAlertRule(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "ruleID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req customRuleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if err := s.checkCustomRule(ctx, env, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	var out store.CustomAlertRule
	ev := audit.Event{Action: "environment.alert_rule_update", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID, Changes: customRuleChanges(req)}
	ev.Changes.(map[string]any)["rule"] = id
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		out, err = q.UpdateCustomAlertRule(ctx, store.UpdateCustomAlertRuleParams{ID: id, EnvironmentID: env.ID, AppID: req.AppID, Name: req.Name, Enabled: req.Enabled,
			Measure: req.Measure, Comparison: req.Comparison, Threshold: req.Threshold, WindowMinutes: int32(req.WindowMinutes), MinRequests: int32(req.MinRequests),
			Route: req.Route, Method: req.Method, Status: req.Status, DisabledFrom: req.DisabledFrom, DisabledUntil: req.DisabledUntil})
		if err != nil {
			return err
		}
		if _, err := q.ResolveRuleAlerts(ctx, &id); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, viewCustomRule(out))
}

// deleteCustomAlertRule removes a rule and closes its open alerts. Resolved ones stay
// listed under the rule's name.
func (s *Server) deleteCustomAlertRule(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "ruleID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "environment.alert_rule_delete", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"rule": id}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.ResolveRuleAlerts(ctx, &id); err != nil {
			return err
		}
		row, err := q.DeleteCustomAlertRule(ctx, store.DeleteCustomAlertRuleParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		ev.Changes.(map[string]any)["name"] = row.Name
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
