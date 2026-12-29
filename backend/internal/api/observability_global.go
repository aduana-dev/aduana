package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/telemetry"
)

// The Observability page across projects reads the same telemetry as an environment's
// view, from every environment where the caller holds app:observability. Each cluster keeps
// its own telemetry, so a request asks every cluster in scope, at most a few at a time, and
// merges the answers. A cluster that can't answer leaves its environments out and says so,
// rather than failing the page.

// globalClusterWorkers is how many clusters are asked at once.
const globalClusterWorkers = 4

// observableEnv is an environment whose telemetry the caller may read.
type observableEnv struct {
	ID          uuid.UUID       `json:"id"`
	Name        string          `json:"name"`
	ProjectID   uuid.UUID       `json:"-"`
	ProjectName string          `json:"-"`
	Production  bool            `json:"production"`  // It is the prod environment
	PullRequest bool            `json:"pullRequest"` // A pull request's copy of another environment
	Observed    bool            `json:"observed"`    // Its cluster collects telemetry
	Connected   bool            `json:"connected"`   // Its cluster's agent is connected
	Apps        []observableApp `json:"apps"`
	cluster     store.Cluster
}

type observableApp struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// observableEnvironments lists the environments whose telemetry the caller may read, by
// project name, with their apps.
func (s *Server) observableEnvironments(ctx context.Context) ([]*observableEnv, *authz.Effective, error) {
	eff, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		return nil, nil, err
	}
	clusters, err := s.q.ListClusters(ctx)
	if err != nil {
		return nil, nil, err
	}
	byID := map[uuid.UUID]store.Cluster{}
	for _, c := range clusters {
		byID[c.ID] = c
	}
	rows, err := s.q.ObservableEnvironments(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []*observableEnv
	envs := map[uuid.UUID]*observableEnv{}
	for _, row := range rows {
		e := envs[row.EnvironmentID]
		if e == nil {
			if !eff.CanSee(row.ProjectID) || !eff.SeesEnvironment(row.ProjectID, row.EnvironmentName) ||
				!eff.CanIn(authz.AppObservability, row.ProjectID, row.EnvironmentName) {
				continue
			}
			c := byID[row.ClusterID]
			_, pr := authz.PRBase(row.EnvironmentName)
			e = &observableEnv{
				ID: row.EnvironmentID, Name: row.EnvironmentName, ProjectID: row.ProjectID, ProjectName: row.ProjectName,
				Production: row.EnvironmentName == productionEnvironment, PullRequest: pr, Observed: render.ParseTelemetry(c.Telemetry).Enabled,
				Connected: c.LastSeenAt != nil && time.Since(*c.LastSeenAt) < connectedAfter, Apps: []observableApp{}, cluster: c,
			}
			envs[row.EnvironmentID] = e
			out = append(out, e)
		}
		if row.AppID != nil {
			e.Apps = append(e.Apps, observableApp{ID: *row.AppID, Name: *row.AppName})
		}
	}
	return out, eff, nil
}

// observabilityScope lists what the page can show: the projects, environments and apps
// whose telemetry the caller may read. It asks nothing of the clusters.
func (s *Server) observabilityScope(w http.ResponseWriter, r *http.Request) {
	envs, _, err := s.observableEnvironments(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	type project struct {
		ID           uuid.UUID        `json:"id"`
		Name         string           `json:"name"`
		Environments []*observableEnv `json:"environments"`
	}
	projects := []*project{}
	byID := map[uuid.UUID]*project{}
	for _, e := range envs {
		p := byID[e.ProjectID]
		if p == nil {
			p = &project{ID: e.ProjectID, Name: e.ProjectName}
			byID[e.ProjectID] = p
			projects = append(projects, p)
		}
		p.Environments = append(p.Environments, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

// clusterTarget is one cluster to ask, with the apps of the scope it holds.
type clusterTarget struct {
	run   telemetry.Runner
	scope telemetry.Scope
	envs  []*observableEnv
	id    uuid.UUID
}

// globalObservation is what a query across projects covers.
type globalObservation struct {
	envs    []*observableEnv // Every environment in scope, observed or not
	targets []clusterTarget  // The observed clusters among them
	app     *uuid.UUID
	rng     string
	window  telemetry.Window
}

// globalObserved works out a request's scope from its filters: project (IDs, comma
// separated), environment (a name), production=true, pullRequests=true, and app. Without
// filters it is every environment the caller may read but pull requests' copies. It
// answers the request itself on failure.
func (s *Server) globalObserved(w http.ResponseWriter, r *http.Request) (globalObservation, bool) {
	var o globalObservation
	all, eff, err := s.observableEnvironments(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return o, false
	}
	q := r.URL.Query()
	var projects []uuid.UUID
	if raw := q.Get("project"); raw != "" {
		for _, v := range strings.Split(raw, ",") {
			id, err := uuid.Parse(v)
			if err != nil {
				s.fail(w, r, badRequest("project must be a project's ID"))
				return o, false
			}
			if !eff.CanSee(id) {
				s.fail(w, r, errNotFound)
				return o, false
			}
			projects = append(projects, id)
		}
	}
	name, production, pullRequests := q.Get("environment"), q.Get("production") == "true", q.Get("pullRequests") == "true"
	for _, e := range all {
		switch {
		case len(projects) > 0 && !slices.Contains(projects, e.ProjectID):
		case name != "" && e.Name != name:
		case name == "" && e.PullRequest && !pullRequests:
		case production && !e.Production:
		default:
			o.envs = append(o.envs, e)
		}
	}
	if v := q.Get("app"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			s.fail(w, r, badRequest("app must be an app's ID"))
			return o, false
		}
		i := slices.IndexFunc(o.envs, func(e *observableEnv) bool {
			return slices.ContainsFunc(e.Apps, func(a observableApp) bool { return a.ID == id })
		})
		if i < 0 {
			s.fail(w, r, errNotFound)
			return o, false
		}
		o.app, o.envs = &id, []*observableEnv{o.envs[i]}
	}
	o.rng, o.window = observationWindow(r)
	o.targets = s.clusterTargets(o.envs, o.app)
	return o, true
}

// clusterTargets groups observed environments by cluster, each with its apps, or only app.
func (s *Server) clusterTargets(envs []*observableEnv, app *uuid.UUID) []clusterTarget {
	var targets []clusterTarget
	index := map[uuid.UUID]int{}
	for _, e := range envs {
		if !e.Observed {
			continue
		}
		i, ok := index[e.cluster.ID]
		if !ok {
			i = len(targets)
			index[e.cluster.ID] = i
			targets = append(targets, clusterTarget{run: s.clusterRunner(e.cluster), id: e.cluster.ID})
		}
		t := &targets[i]
		t.envs = append(t.envs, e)
		for _, a := range e.Apps {
			if app == nil || a.ID == *app {
				t.scope.Apps = append(t.scope.Apps, a.ID)
			}
		}
	}
	return targets
}

// unavailableEnv is an environment whose telemetry couldn't be read for a request.
type unavailableEnv struct {
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
}

// eachCluster runs query for every target, a few at a time. A cluster that fails leaves its
// environments in the list it returns, and the cause in the log. Only a page token the
// clusters refuse fails the whole request, since it would fail in every one of them.
func eachCluster(ctx context.Context, targets []clusterTarget, query func(ctx context.Context, i int, t clusterTarget) error) ([]unavailableEnv, error) {
	errs := make([]error, len(targets))
	sem := make(chan struct{}, globalClusterWorkers)
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = query(ctx, i, t)
		}()
	}
	wg.Wait()
	unavailable := []unavailableEnv{}
	for i, err := range errs {
		if err == nil {
			continue
		}
		if errors.Is(err, telemetry.ErrBadCursor) {
			return nil, err
		}
		t := targets[i]
		ids := make([]uuid.UUID, len(t.envs))
		for j, e := range t.envs {
			ids[j] = e.ID
			unavailable = append(unavailable, unavailableEnv{ProjectID: e.ProjectID, ProjectName: e.ProjectName, EnvironmentID: e.ID, EnvironmentName: e.Name})
		}
		slog.WarnContext(ctx, "observability: a cluster's telemetry couldn't be read", "cluster", t.id, "environments", ids, "error", err)
	}
	return unavailable, nil
}

// auditGlobalRead records the read in every environment it covered, as an environment's
// own view does.
func (s *Server) auditGlobalRead(r *http.Request, action string, envs []*observableEnv, filters map[string]any) error {
	for _, e := range envs {
		if err := s.auditRead(r, action, store.Environment{ID: e.ID, ProjectID: e.ProjectID}, filters); err != nil {
			return err
		}
	}
	return nil
}

func targetEnvs(targets []clusterTarget) []*observableEnv {
	var out []*observableEnv
	for _, t := range targets {
		out = append(out, t.envs...)
	}
	return out
}

// globalObservabilityRed is requests, errors and duration over time across the scope, with
// the busiest apps, routes or statuses beside the total.
func (s *Server) globalObservabilityRed(w http.ResponseWriter, r *http.Request) {
	o, ok := s.globalObserved(w, r)
	if !ok {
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
	window := settledWindow(o.window)
	totals := make([][]telemetry.RedSeries, len(o.targets))
	groups := make([][]telemetry.RedSeries, len(o.targets))
	unavailable, err := eachCluster(r.Context(), o.targets, func(ctx context.Context, i int, t clusterTarget) error {
		total, err := telemetry.RedBy(ctx, t.run, t.scope, window, telemetry.Together)
		// Without requests there is nothing to split, and a query is a round trip to the cluster.
		if err != nil || len(total) == 0 {
			return err
		}
		g, err := telemetry.RedBy(ctx, t.run, t.scope, window, grouping)
		if err != nil {
			return err
		}
		totals[i], groups[i] = total, g
		return nil
	})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	merged := telemetry.MergeRed(groups...)
	if merged == nil {
		merged = []telemetry.RedSeries{}
	}
	more := 0
	if len(merged) > maxRedGroups {
		more, merged = len(merged)-maxRedGroups, merged[:maxRedGroups]
	}
	out := map[string]any{
		"range": o.rng, "from": window.From, "to": window.To, "stepSeconds": int(window.Step.Seconds()),
		"by": by, "groups": merged, "moreGroups": more, "total": nil, "unavailable": unavailable,
	}
	if total := telemetry.MergeRed(totals...); len(total) > 0 {
		out["total"] = total[0]
	}
	writeJSON(w, http.StatusOK, out)
}

// globalObservabilityUsage is the CPU, memory and network traffic of the scope's apps over
// time, added up across clusters.
func (s *Server) globalObservabilityUsage(w http.ResponseWriter, r *http.Request) {
	o, ok := s.globalObserved(w, r)
	if !ok {
		return
	}
	window := usageWindow(o.window)
	sets := make([][]telemetry.UsagePoint, len(o.targets))
	unavailable, err := eachCluster(r.Context(), o.targets, func(ctx context.Context, i int, t clusterTarget) error {
		var err error
		sets[i], err = telemetry.Usage(ctx, t.run, t.scope, window, usageMetrics)
		return err
	})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	points := telemetry.MergeUsage(sets...)
	if points == nil {
		points = []telemetry.UsagePoint{} // The only cluster asked couldn't answer
	}
	var env uuid.UUID
	if o.app != nil {
		env = o.envs[0].ID // An app narrows the scope to its environment
	}
	out, err := s.usageAnswer(r.Context(), o.rng, window, points, env, o.app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out["unavailable"] = unavailable
	writeJSON(w, http.StatusOK, out)
}

// globalObservabilityDeployments lists the deployments across the scope in the time range,
// for markers on the metrics charts.
func (s *Server) globalObservabilityDeployments(w http.ResponseWriter, r *http.Request) {
	o, ok := s.globalObserved(w, r)
	if !ok {
		return
	}
	params := store.ListDeployMarkersParams{EnvironmentIds: []uuid.UUID{}, Since: o.window.From, AppID: o.app}
	for _, e := range o.envs {
		params.EnvironmentIds = append(params.EnvironmentIds, e.ID)
	}
	out, err := s.deployMarkers(r.Context(), params)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": out})
}

// globalObservabilityLogs searches the stored logs across the scope, newest first.
func (s *Server) globalObservabilityLogs(w http.ResponseWriter, r *http.Request) {
	o, ok := s.globalObserved(w, r)
	if !ok {
		return
	}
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
	if err := s.auditGlobalRead(r, "environment.logs_search", targetEnvs(o.targets), map[string]any{"app": q.Get("app"), "text": f.Text, "range": o.rng}); err != nil {
		s.internal(w, r, err)
		return
	}
	// The first page also says what the filters could be narrowed to.
	first := f.Before == "" && f.After == ""
	pages := make([]telemetry.LogPage, len(o.targets))
	facets := make([]telemetry.LogFacets, len(o.targets))
	unavailable, err := eachCluster(r.Context(), o.targets, func(ctx context.Context, i int, t clusterTarget) error {
		lines, more, err := telemetry.Logs(ctx, t.run, t.scope, o.window, f)
		if err != nil {
			return err
		}
		if first {
			if facets[i], err = telemetry.Facets(ctx, t.run, t.scope, o.window, f); err != nil {
				return err
			}
		}
		pages[i] = telemetry.LogPage{Lines: lines, More: more}
		return nil
	})
	if errors.Is(err, telemetry.ErrBadCursor) {
		s.fail(w, r, badRequest("before must be a line's cursor"))
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	lines, more := telemetry.MergeLogs(f.Limit, f.After != "", pages...)
	s.maskLogLines(r.Context(), lines)
	out := map[string]any{"range": o.rng, "from": o.window.From, "to": o.window.To, "lines": lines, "more": more, "unavailable": unavailable}
	if first {
		m := telemetry.MergeFacets(facets...)
		out["levels"], out["instances"], out["fields"] = m.Levels, m.Instances, m.Fields
	}
	writeJSON(w, http.StatusOK, out)
}

// globalObservabilityTraces lists the requests the scope's apps served, newest first.
func (s *Server) globalObservabilityTraces(w http.ResponseWriter, r *http.Request) {
	o, ok := s.globalObserved(w, r)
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
	if err := s.auditGlobalRead(r, "environment.traces_view", targetEnvs(o.targets), map[string]any{"app": q.Get("app"), "text": f.Text, "range": o.rng}); err != nil {
		s.internal(w, r, err)
		return
	}
	pages := make([]telemetry.TracePage, len(o.targets))
	unavailable, err := eachCluster(r.Context(), o.targets, func(ctx context.Context, i int, t clusterTarget) error {
		traces, next, err := telemetry.Traces(ctx, t.run, t.scope, o.window, f)
		pages[i] = telemetry.TracePage{Traces: traces, Next: next}
		return err
	})
	if errors.Is(err, telemetry.ErrBadCursor) {
		s.fail(w, r, badRequest("before must be the next of the page before, in the same sort"))
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	traces, next := telemetry.MergeTraces(f.Sort, f.Limit, pages...)
	writeJSON(w, http.StatusOK, map[string]any{
		"range": o.rng, "from": o.window.From, "to": o.window.To, "traces": traces, "more": next != "", "next": next, "unavailable": unavailable,
	})
}

// globalObservabilityTrace reads one trace's spans from every environment the caller may
// read, whatever the filters, so a request that crossed projects shows whole.
func (s *Server) globalObservabilityTrace(w http.ResponseWriter, r *http.Request) {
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
	envs, _, err := s.observableEnvironments(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	targets := s.clusterTargets(envs, nil)
	sets := make([][]telemetry.Span, len(targets))
	cut := make([]bool, len(targets))
	unavailable, err := eachCluster(r.Context(), targets, func(ctx context.Context, i int, t clusterTarget) error {
		var err error
		sets[i], cut[i], err = telemetry.Trace(ctx, t.run, t.scope, window, id)
		return err
	})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	spans, truncated := telemetry.MergeSpans(slices.Contains(cut, true), sets...)
	// The read is recorded in the environments the trace passed through.
	appEnv := map[string]*observableEnv{}
	for _, e := range envs {
		for _, a := range e.Apps {
			appEnv[a.ID.String()] = e
		}
	}
	var seen []*observableEnv
	for _, sp := range spans {
		if e := appEnv[sp.App]; e != nil && !slices.Contains(seen, e) {
			seen = append(seen, e)
		}
	}
	if err := s.auditGlobalRead(r, "environment.traces_view", seen, map[string]any{"trace": id}); err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"traceId": id, "spans": spans, "truncated": truncated, "unavailable": unavailable})
}

// globalAlert is an open alert, with where it fired.
type globalAlert struct {
	store.Alert
	ProjectName     string `json:"projectName"`
	EnvironmentName string `json:"environmentName"`
	AppName         string `json:"appName"`
}

// globalObservabilityAlerts lists the open alerts across the scope, newest first.
func (s *Server) globalObservabilityAlerts(w http.ResponseWriter, r *http.Request) {
	o, ok := s.globalObserved(w, r)
	if !ok {
		return
	}
	ids := []uuid.UUID{}
	envs := map[uuid.UUID]*observableEnv{}
	apps := map[uuid.UUID]string{}
	for _, e := range o.envs {
		ids, envs[e.ID] = append(ids, e.ID), e
		for _, a := range e.Apps {
			apps[a.ID] = a.Name
		}
	}
	rows, err := s.q.OpenAlertsIn(r.Context(), ids)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := []globalAlert{}
	for _, a := range rows {
		if o.app != nil && a.AppID != *o.app {
			continue
		}
		e := envs[a.EnvironmentID]
		out = append(out, globalAlert{Alert: a, ProjectName: e.ProjectName, EnvironmentName: e.Name, AppName: apps[a.AppID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": out})
}
