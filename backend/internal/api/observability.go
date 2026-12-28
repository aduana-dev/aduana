package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/telemetry"
)

// observabilityRanges are the windows the Observability view offers, each with the width
// of one point. Telemetry is kept 7 days by default, so nothing reaches further back.
var observabilityRanges = map[string]struct{ window, step time.Duration }{
	"15m": {15 * time.Minute, time.Minute},
	"1h":  {time.Hour, time.Minute},
	"3h":  {3 * time.Hour, 2 * time.Minute},
	"24h": {24 * time.Hour, 15 * time.Minute},
	"7d":  {7 * 24 * time.Hour, time.Hour},
}

const maxRedGroups = 12

// observation is what every observability query needs: whose telemetry, over what time,
// and how to reach the cluster that holds it.
type observation struct {
	env     store.Environment
	cluster store.Cluster
	apps    []store.ListAppsRow // The environment's apps, which the scope is drawn from
	scope   telemetry.Scope
	window  telemetry.Window
	rng     string
	run     telemetry.Runner
}

// observed works out a request's observation. It answers the request itself on failure.
func (s *Server) observed(w http.ResponseWriter, r *http.Request) (observation, bool) {
	var o observation
	var err error
	ctx := r.Context()
	if o.env, err = s.environmentFrom(r); err != nil {
		s.fail(w, r, err)
		return o, false
	}
	if o.cluster, err = s.q.GetCluster(ctx, o.env.ClusterID); err != nil {
		s.internal(w, r, err)
		return o, false
	}
	if o.apps, err = s.q.ListApps(ctx, o.env.ID); err != nil {
		s.internal(w, r, err)
		return o, false
	}
	o.rng, o.window = observationWindow(r)
	// Rows say whose they are only by app ID, so the scope is always this environment's
	// apps: an ID from elsewhere, even of the same cluster, reads nothing.
	if v := r.URL.Query().Get("app"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			s.fail(w, r, badRequest("app must be an app's ID"))
			return o, false
		}
		if _, err := s.q.GetApp(ctx, store.GetAppParams{ID: id, EnvironmentID: o.env.ID}); err != nil {
			s.fail(w, r, err)
			return o, false
		}
		o.scope.Apps = []uuid.UUID{id}
	} else {
		for _, a := range o.apps {
			o.scope.Apps = append(o.scope.Apps, a.ID)
		}
	}
	o.run = s.clusterRunner(o.cluster)
	return o, true
}

// observationWindow reads a request's range: the time it covers, ending now.
func observationWindow(r *http.Request) (string, telemetry.Window) {
	name := r.URL.Query().Get("range")
	rng, ok := observabilityRanges[name]
	if !ok {
		name, rng = "1h", observabilityRanges["1h"]
	}
	// The window ends on a step, so the last point is a whole one and a refresh a few
	// seconds later reads the same points.
	to := time.Now().UTC().Truncate(rng.step).Add(rng.step)
	return name, telemetry.Window{From: to.Add(-rng.window), To: to, Step: rng.step}
}

// failQuery answers a query that couldn't be run. An offline agent and a refusal by the
// cluster's ClickHouse are both things the person can read and act on.
func (s *Server) failQuery(w http.ResponseWriter, r *http.Request, err error) {
	var se storeError
	switch {
	case errors.Is(err, errAgentOffline):
		writeError(w, http.StatusServiceUnavailable, "unreachable", err.Error())
	case errors.As(err, &se):
		writeError(w, http.StatusBadGateway, "store_error", se.message)
	default:
		s.internal(w, r, err)
	}
}

// metricsLag is how long a step's counts take to arrive: clusters send them every 15 to 60
// seconds, and the collector batches for a few more.
const metricsLag = 75 * time.Second

// settledWindow ends a window at the last step whose counts have all arrived. A chart that ran
// to the present would always end with a dip that isn't real.
func settledWindow(w telemetry.Window) telemetry.Window {
	if last := time.Now().UTC().Add(-metricsLag).Truncate(w.Step); last.Before(w.To) {
		w.To = last
	}
	return w
}

// observabilityStatus says whether the environment's cluster is observed, and which
// signals it sends. It asks nothing of the cluster, so it answers while the agent is offline.
func (s *Server) observabilityStatus(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := s.q.GetCluster(r.Context(), env.ClusterID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	t := render.ParseTelemetry(c.Telemetry)
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": t.Enabled, "connected": c.LastSeenAt != nil && time.Since(*c.LastSeenAt) < connectedAfter,
		"signals": map[string]bool{"traces": t.Traces.On, "logs": t.Logs.On, "metrics": t.Metrics.On},
	})
}

// observabilityRed is requests, errors and duration over time for an environment or one
// of its apps, with the busiest routes or statuses beside the total.
func (s *Server) observabilityRed(w http.ResponseWriter, r *http.Request) {
	o, ok := s.observed(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	window := settledWindow(o.window)
	total, err := telemetry.RedBy(ctx, o.run, o.scope, window, telemetry.Together)
	if err != nil {
		s.failQuery(w, r, err)
		return
	}
	grouping, by := telemetry.ByRoute, r.URL.Query().Get("by")
	switch by {
	case "status":
		grouping = telemetry.ByStatus
	case "app":
		grouping = telemetry.ByApp
	default:
		by = "route"
	}
	groups := []telemetry.RedSeries{}
	// Without requests there is nothing to split, and a query is a round trip to the cluster.
	if len(total) > 0 {
		if groups, err = telemetry.RedBy(ctx, o.run, o.scope, window, grouping); err != nil {
			s.failQuery(w, r, err)
			return
		}
	}
	more := 0
	if len(groups) > maxRedGroups {
		more, groups = len(groups)-maxRedGroups, groups[:maxRedGroups]
	}
	out := map[string]any{
		"range": o.rng, "from": window.From, "to": window.To, "stepSeconds": int(window.Step.Seconds()),
		"by": by, "groups": groups, "moreGroups": more, "total": nil,
	}
	if len(total) > 0 {
		out["total"] = total[0]
	}
	writeJSON(w, http.StatusOK, out)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return truncate(line, 120)
}

// deployMarker is a deployment drawn on the metrics charts.
type deployMarker struct {
	ID    uuid.UUID `json:"id"`
	AppID uuid.UUID `json:"appId"`
	// EnvironmentID is the app's environment, which tells markers apart across projects.
	EnvironmentID uuid.UUID `json:"environmentId"`
	Time          time.Time `json:"time"`
	Revision      int32     `json:"revision"`
	Author        *string   `json:"author"` // Who triggered it; null when nobody did or they were removed
	Kind          string    `json:"kind"`   // deploy, rollback, restart, stop or start; empty before deploy runs
	Failed        bool      `json:"failed"`
	Commit        string    `json:"commit"` // Short SHA of the commit a repo app's image was built from
	Message       string    `json:"message"`
}

// observabilityDeployments lists the deployments in the view's time range, for markers on
// the metrics charts. The Observability permission is enough: it is when and what, with
// no logs or spans.
func (s *Server) observabilityDeployments(w http.ResponseWriter, r *http.Request) {
	o, ok := s.observed(w, r)
	if !ok {
		return
	}
	params := store.ListDeployMarkersParams{EnvironmentIds: []uuid.UUID{o.env.ID}, Since: o.window.From}
	if len(o.scope.Apps) == 1 && r.URL.Query().Get("app") != "" {
		params.AppID = &o.scope.Apps[0]
	}
	out, err := s.deployMarkers(r.Context(), params)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": out})
}

func (s *Server) deployMarkers(ctx context.Context, params store.ListDeployMarkersParams) ([]deployMarker, error) {
	rows, err := s.q.ListDeployMarkers(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]deployMarker, 0, len(rows))
	for _, d := range rows {
		sha := d.CommitSha
		if len(sha) > 7 {
			sha = sha[:7]
		}
		out = append(out, deployMarker{
			ID: d.ID, AppID: d.AppID, EnvironmentID: d.EnvironmentID, Time: d.CreatedAt, Revision: d.AppRevision, Author: d.TriggeredByEmail, Kind: d.Kind,
			Failed: d.Status == "failed", Commit: sha, Message: firstLine(d.CommitMessage),
		})
	}
	return out, nil
}

// usageMetrics are where the collector keeps what instances use.
var usageMetrics = telemetry.UsageMetrics{CPU: render.ContainerCPU, Memory: render.ContainerMemory, Network: render.PodNetwork}

// usageWindow ends a window at the last minute every node has reported, or a total would end
// with a dip that isn't real. Unlike counts, usage is a mean, so a step may be part done.
func usageWindow(w telemetry.Window) telemetry.Window {
	if last := time.Now().UTC().Add(-metricsLag).Truncate(time.Minute); last.Before(w.To) {
		w.To = last
	}
	return w
}

// observabilityUsage is the CPU, memory and network traffic of an environment's apps over
// time, or of one of them. One app comes with what each of its instances is given to
// compare against: its CPU request and memory limit.
func (s *Server) observabilityUsage(w http.ResponseWriter, r *http.Request) {
	o, ok := s.observed(w, r)
	if !ok {
		return
	}
	window := usageWindow(o.window)
	points, err := telemetry.Usage(r.Context(), o.run, o.scope, window, usageMetrics)
	if err != nil {
		s.failQuery(w, r, err)
		return
	}
	var app *uuid.UUID
	if r.URL.Query().Get("app") != "" {
		app = &o.scope.Apps[0]
	}
	out, err := s.usageAnswer(r.Context(), o.rng, window, points, o.env.ID, app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// usageAnswer is a usage response. With app, an app of env, it says what each of the app's
// instances is given, once it has been deployed.
func (s *Server) usageAnswer(ctx context.Context, rng string, w telemetry.Window, points []telemetry.UsagePoint, env uuid.UUID, app *uuid.UUID) (map[string]any, error) {
	out := map[string]any{
		"range": rng, "from": w.From, "to": w.To, "stepSeconds": int(w.Step.Seconds()), "points": points,
		"cpuRequestMillicores": nil, "memoryLimitBytes": nil,
	}
	if app == nil {
		return out, nil
	}
	a, err := s.q.GetApp(ctx, store.GetAppParams{ID: *app, EnvironmentID: env})
	if err != nil {
		return nil, err
	}
	if a.DeployedRevision != nil {
		spec, err := latestSpec(ctx, s.q, a.ID, *a.DeployedRevision)
		if err != nil {
			return nil, err
		}
		if m := spec.Resources.Millicores(); m > 0 {
			out["cpuRequestMillicores"] = m
		}
		if b := spec.Resources.MemoryBytes(); b > 0 {
			out["memoryLimitBytes"] = b
		}
	}
	return out, nil
}

var logLevels = map[string]bool{"trace": true, "debug": true, "info": true, "warn": true, "error": true, "fatal": true, "unknown": true}

// observabilityLogs searches an environment's stored logs, newest first.
func (s *Server) observabilityLogs(w http.ResponseWriter, r *http.Request) {
	o, ok := s.observed(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	f := telemetry.LogFilter{Instance: truncate(q.Get("instance"), 253), Text: truncate(strings.TrimSpace(q.Get("q")), 200), TraceID: q.Get("trace"), Before: q.Get("before"), After: q.Get("after")}
	if f.Before != "" && f.After != "" {
		s.fail(w, r, badRequest("give before or after, not both"))
		return
	}
	fields, err := fieldFilters(q["field"])
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f.Fields = fields
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	for _, l := range strings.Split(q.Get("level"), ",") {
		if logLevels[l] {
			f.Levels = append(f.Levels, l)
		}
	}
	if f.TraceID != "" && !isHex(f.TraceID, 32) {
		s.fail(w, r, badRequest("trace must be a trace ID"))
		return
	}
	if err := s.auditRead(r, "environment.logs_search", o.env, map[string]any{"app": q.Get("app"), "text": f.Text, "range": o.rng}); err != nil {
		s.internal(w, r, err)
		return
	}
	lines, more, err := telemetry.Logs(ctx, o.run, o.scope, o.window, f)
	if errors.Is(err, telemetry.ErrBadCursor) {
		s.fail(w, r, badRequest("before must be a line's cursor"))
		return
	}
	if err != nil {
		s.failQuery(w, r, err)
		return
	}
	s.maskLogLines(ctx, lines)
	out := map[string]any{"range": o.rng, "from": o.window.From, "to": o.window.To, "lines": lines, "more": more}
	// The first page also says what the filters could be narrowed to.
	if f.Before == "" && f.After == "" {
		facets, err := telemetry.Facets(ctx, o.run, o.scope, o.window, f)
		if err != nil {
			s.failQuery(w, r, err)
			return
		}
		out["levels"], out["instances"], out["fields"] = facets.Levels, facets.Instances, facets.Fields
	}
	writeJSON(w, http.StatusOK, out)
}

// observabilityTraces lists the requests an environment's apps served, newest first.
func (s *Server) observabilityTraces(w http.ResponseWriter, r *http.Request) {
	o, ok := s.observed(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := telemetry.TraceFilter{Text: truncate(strings.TrimSpace(q.Get("q")), 200), ErrorsOnly: q.Get("errors") == "true", OKOnly: q.Get("errors") == "false", Before: q.Get("before"), Sort: q.Get("sort")}
	if f.Sort != "" && !telemetry.TraceSorts[f.Sort] {
		s.fail(w, r, badRequest("sort must be newest, oldest, slowest or fastest"))
		return
	}
	fields, err := fieldFilters(q["field"])
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f.Fields = fields
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	if v := q.Get("minMs"); v != "" {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 0 {
			s.fail(w, r, badRequest("minMs must be a number of milliseconds"))
			return
		}
		f.MinDuration = time.Duration(ms) * time.Millisecond
	}
	if err := s.auditRead(r, "environment.traces_view", o.env, map[string]any{"app": q.Get("app"), "text": f.Text, "range": o.rng}); err != nil {
		s.internal(w, r, err)
		return
	}
	traces, next, err := telemetry.Traces(r.Context(), o.run, o.scope, o.window, f)
	if errors.Is(err, telemetry.ErrBadCursor) {
		s.fail(w, r, badRequest("before must be the next of the page before, in the same sort"))
		return
	}
	if err != nil {
		s.failQuery(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"range": o.rng, "from": o.window.From, "to": o.window.To, "traces": traces, "more": next != "", "next": next})
}

// fieldFilters reads field parameters: key=value, or key!=value for anything else.
func fieldFilters(raw []string) ([]telemetry.FieldFilter, error) {
	var out []telemetry.FieldFilter
	for _, r := range raw {
		key, value, ok := strings.Cut(r, "=")
		not := strings.HasSuffix(key, "!")
		key = strings.TrimSuffix(key, "!")
		if !ok || !telemetry.ValidField(key) || len(value) > 500 || len(out) == telemetry.MaxFields {
			return nil, badRequest(fmt.Sprintf("a field filter is key=value or key!=value, with a key of letters, digits and dots; at most %d", telemetry.MaxFields))
		}
		out = append(out, telemetry.FieldFilter{Key: key, Value: value, Not: not})
	}
	return out, nil
}

// observabilityTrace reads one trace's spans. It's looked for around at (a span's start,
// in Unix nanoseconds), or over the last 7 days, the longest traces are kept by default.
func (s *Server) observabilityTrace(w http.ResponseWriter, r *http.Request) {
	o, ok := s.observed(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "traceID")
	if !isHex(id, 32) {
		s.fail(w, r, badRequest("not a trace ID"))
		return
	}
	window := telemetry.Window{From: time.Now().Add(-7 * 24 * time.Hour), To: time.Now().Add(time.Minute), Step: time.Hour}
	if v := r.URL.Query().Get("at"); v != "" {
		ns, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			s.fail(w, r, badRequest("at must be a time in Unix nanoseconds"))
			return
		}
		at := time.Unix(0, ns)
		window.From, window.To = at.Add(-time.Hour), at.Add(time.Hour)
	}
	if err := s.auditRead(r, "environment.traces_view", o.env, map[string]any{"trace": id}); err != nil {
		s.internal(w, r, err)
		return
	}
	spans, truncated, err := telemetry.Trace(r.Context(), o.run, o.scope, window, id)
	if err != nil {
		s.failQuery(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"traceId": id, "spans": spans, "truncated": truncated})
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// auditRead records that someone read an environment's stored logs or traces: once per
// person, environment and hour, with the first search's filters. Every access leaves a
// trail without a record per page of results.
func (s *Server) auditRead(r *http.Request, action string, env store.Environment, filters map[string]any) error {
	ctx := r.Context()
	key := action + "/" + sessionFrom(ctx).UserID.String() + "/" + env.ID.String()
	hour := time.Now().Truncate(time.Hour)
	s.tel.mu.Lock()
	seen := s.tel.reads[key].Equal(hour)
	if !seen {
		if len(s.tel.reads) > 50_000 {
			clear(s.tel.reads)
		}
		s.tel.reads[key] = hour
	}
	s.tel.mu.Unlock()
	if seen {
		return nil
	}
	err := s.audit.Record(ctx, audit.Event{Action: action, TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID, Changes: filters})
	if err != nil {
		s.tel.mu.Lock()
		delete(s.tel.reads, key)
		s.tel.mu.Unlock()
	}
	return err
}

// deploymentDiff lists what a deployment changed: the settings, variables and secrets of
// its revision against the revision the app ran before it. Secret values never appear.
func (s *Server) deploymentDiff(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "deploymentID"))
	if err != nil {
		s.fail(w, r, errNotFound)
		return
	}
	ctx := r.Context()
	base, err := s.q.GetDeploymentDiffBase(ctx, store.GetDeploymentDiffBaseParams{ID: id, AppID: app.ID})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	to, err := loadRevision(ctx, s.q, app.ID, base.AppRevision)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	from := revisionState{secrets: map[string]revisionSecret{}}
	var fromRevision *int32
	if base.BaseRevision > 0 {
		fromRevision = &base.BaseRevision
		if from, err = loadRevision(ctx, s.q, app.ID, base.BaseRevision); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": base.AppRevision, "fromRevision": fromRevision, "items": diffRevisions(from, to)})
}
