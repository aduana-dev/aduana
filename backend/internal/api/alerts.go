package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
			s.checkAlerts(ctx)
		}
	}
}

func (s *Server) checkAlerts(ctx context.Context) {
	if err := s.q.EnsureAlertChecks(ctx); err != nil {
		if ctx.Err() == nil {
			slog.Error("alerts: scheduling clusters", "error", err)
		}
		return
	}
	ids, err := s.q.ClaimAlertChecks(ctx, int32(alertEvery/time.Second))
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("alerts: claiming clusters", "error", err)
		}
		return
	}
	for _, id := range ids {
		s.checkClusterAlerts(ctx, id)
	}
}

// checkClusterAlerts evaluates one cluster and records how that went.
func (s *Server) checkClusterAlerts(ctx context.Context, clusterID uuid.UUID) {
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
			slog.Error("alerts: evaluating", "cluster", clusterID, "error", err)
		}
	}
	if err := s.q.FinishAlertCheck(ctx, store.FinishAlertCheckParams{ClusterID: clusterID, Error: failure}); err != nil && ctx.Err() == nil {
		slog.Error("alerts: recording a check", "cluster", clusterID, "error", err)
	}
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
		rule := telemetry.AlertRule{Kind: row.Kind, Enabled: row.Enabled, Threshold: row.Threshold, WindowMinutes: int(row.WindowMinutes), MinRequests: int(row.MinRequests)}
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
	open := map[alertKey]store.Alert{}
	for _, a := range openRows {
		open[alertKey{a.AppID, a.Kind}] = a
	}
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
	rules := newAlertRules(ruleRows)
	for _, app := range apps {
		p, ok := points[app.ID.String()]
		if !ok {
			p = quiet
		}
		for _, kind := range telemetry.AlertKinds {
			rule := rules.forApp(app.EnvironmentID, app.ID, kind)
			current, isOpen := open[alertKey{app.ID, kind}]
			var reading telemetry.Reading
			switch {
			case !rule.Enabled:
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
	return nil
}

// alertSummary says what an alert saw, for the Activity panel.
func alertSummary(kind string, threshold float64, window int32, value float64) string {
	switch kind {
	case telemetry.AlertErrors:
		return fmt.Sprintf("%.1f%% of requests failed over %d min (alerts above %g%%)", value, window, threshold)
	case telemetry.AlertDuration:
		return fmt.Sprintf("p95 was %.0f ms over %d min (alerts above %g ms)", value, window, threshold)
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
	if a.Kind == telemetry.AlertTraffic {
		summary = "Requests arrive again"
	}
	if why != "" {
		summary = "Closed: " + why
	}
	ev := audit.Event{Action: "alert.resolve", TargetType: "app", TargetID: a.AppID.String(), ProjectID: &a.ProjectID,
		Changes: map[string]any{"alert": a.ID, "kind": a.Kind, "peak": a.Peak, "openedAt": a.OpenedAt, "summary": summary}}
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
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts, "status": st})
}

// acknowledgeAlert marks an alert as seen, so others know someone is on it. It stays
// open until its condition clears.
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
			return errNotFound // Not this environment's, or already acknowledged
		}
		if err != nil {
			return err
		}
		out = a
		ev.TargetType, ev.TargetID = "app", a.AppID.String()
		ev.Changes = map[string]any{"alert": a.ID, "kind": a.Kind}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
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
	return map[string]any{"defaults": defaults, "environment": envRules, "apps": apps}, nil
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
				Threshold: rule.Threshold, WindowMinutes: int32(rule.WindowMinutes), MinRequests: int32(rule.MinRequests)})
		}
		for _, rule := range envRules {
			if rule != telemetry.DefaultAlertRules[rule.Kind] {
				if err := insert(nil, rule); err != nil {
					return err
				}
			}
		}
		for _, rule := range body.Apps {
			if rule.AlertRule != inherited(rule.Kind) {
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
	ID           uuid.UUID `json:"id"`
	Kind         string    `json:"kind"`
	Value        float64   `json:"value"`
	Threshold    float64   `json:"threshold"`
	OpenedAt     time.Time `json:"openedAt"`
	Acknowledged bool      `json:"acknowledged"`
}

func (s *Server) environmentAlertFlags(ctx context.Context, env uuid.UUID) (map[string][]alertFlag, error) {
	rows, err := s.q.EnvironmentOpenAlerts(ctx, env)
	if err != nil {
		return nil, err
	}
	out := map[string][]alertFlag{}
	for _, a := range rows {
		out[a.AppID.String()] = append(out[a.AppID.String()], alertFlag{ID: a.ID, Kind: a.Kind, Value: a.Value, Threshold: a.Threshold,
			OpenedAt: a.OpenedAt, Acknowledged: a.AcknowledgedAt != nil})
	}
	return out, nil
}
