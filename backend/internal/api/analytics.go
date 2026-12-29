package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

// The Analytics page sums up every project the caller can see: how many there are, how
// healthy their apps are, how long deploys take, deploys per day, and recent activity.
// Each handler loads rows for every project and keeps those the caller may see, the
// same way the projects list does.

// analyticsScope is what the caller may see: their permissions and the visible projects
// by ID, with their names.
type analyticsScope struct {
	eff      *authz.Effective
	projects map[uuid.UUID]string
	ids      []uuid.UUID
}

func (s *Server) analyticsScope(ctx context.Context) (*analyticsScope, error) {
	eff, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	sc := &analyticsScope{eff: eff, projects: map[uuid.UUID]string{}, ids: []uuid.UUID{}}
	for _, p := range rows {
		if eff.CanSee(p.ID) {
			sc.projects[p.ID] = p.Name
			sc.ids = append(sc.ids, p.ID)
		}
	}
	return sc, nil
}

// sees reports whether the caller may see an environment of a project.
func (sc *analyticsScope) sees(project uuid.UUID, env string) bool {
	_, ok := sc.projects[project]
	return ok && sc.eff.SeesEnvironment(project, env)
}

// project reads an optional ?project= filter, which must be a project the caller sees.
func (sc *analyticsScope) project(r *http.Request) (*uuid.UUID, error) {
	raw := r.URL.Query().Get("project")
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, badRequest("project must be an ID")
	}
	if _, ok := sc.projects[id]; !ok {
		return nil, errNotFound
	}
	return &id, nil
}

// analyticsDays reads ?days=, keeping it to one of the allowed ranges.
func analyticsDays(r *http.Request, allowed ...int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && slices.Contains(allowed, v) {
		return v
	}
	return 7
}

type analyticsServices struct {
	Online int `json:"online"`
	Total  int `json:"total"` // Apps deployed at least once
}

type analyticsDeployTime struct {
	AvgSeconds      *float64 `json:"avgSeconds"`      // Build plus apply, per deploy
	AvgBuildSeconds *float64 `json:"avgBuildSeconds"` // Over the deploys that shipped a new build
	AvgApplySeconds *float64 `json:"avgApplySeconds"`
	Deploys         int      `json:"deploys"`
	Builds          int      `json:"builds"`
}

type analyticsStats struct {
	Days       int                 `json:"days"`
	Projects   int                 `json:"projects"`
	Services   analyticsServices   `json:"services"`
	DeployTime analyticsDeployTime `json:"deployTime"`
	Builds     analyticsBuilds     `json:"builds"`
}

// analyticsBuilds counts finished builds; skipped ones don't count either way.
type analyticsBuilds struct {
	Succeeded int64 `json:"succeeded"`
	Failed    int64 `json:"failed"`
}

func (s *Server) analyticsStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.analyticsScope(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	days := analyticsDays(r, 7, 14, 30, 90)
	out := analyticsStats{Days: days, Projects: len(sc.ids)}

	overview, err := s.q.ProjectsOverview(ctx, sc.ids)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	for _, row := range overview {
		if row.AppID == nil || !sc.sees(row.ProjectID, row.EnvironmentName) {
			continue
		}
		switch appState(row) {
		case "new":
			continue // Never deployed, so neither healthy nor not
		case "online":
			out.Services.Online++
		}
		out.Services.Total++
	}

	durations, err := s.q.AnalyticsDeployDurations(ctx, time.Now().AddDate(0, 0, -days))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var apply, build float64
	dt := &out.DeployTime
	for _, d := range durations {
		if !sc.sees(d.ProjectID, d.EnvironmentName) {
			continue
		}
		dt.Deploys++
		apply += d.ApplySeconds
		if d.BuildSeconds >= 0 {
			dt.Builds++
			build += d.BuildSeconds
		}
	}
	if dt.Deploys > 0 {
		avg, avgApply := (apply+build)/float64(dt.Deploys), apply/float64(dt.Deploys)
		dt.AvgSeconds, dt.AvgApplySeconds = &avg, &avgApply
	}
	if dt.Builds > 0 {
		avgBuild := build / float64(dt.Builds)
		dt.AvgBuildSeconds = &avgBuild
	}

	outcomes, err := s.q.AnalyticsBuildOutcomes(ctx, time.Now().AddDate(0, 0, -days))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	for _, b := range outcomes {
		if sc.sees(b.ProjectID, b.EnvironmentName) {
			out.Builds.Succeeded += b.Succeeded
			out.Builds.Failed += b.Failed
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type analyticsDay struct {
	Day    string `json:"day"` // YYYY-MM-DD in the caller's time zone
	Total  int64  `json:"total"`
	Failed int64  `json:"failed"`
}

// analyticsDeployments counts deployments per day, every day of the range included.
func (s *Server) analyticsDeployments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.analyticsScope(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	project, err := sc.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	tz := r.URL.Query().Get("tz")
	if tz == "" || tz == "Local" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		s.fail(w, r, badRequest("unknown time zone"))
		return
	}
	days := analyticsDays(r, 7, 14, 30, 90)
	now := time.Now().In(loc)
	first := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(days - 1))

	rows, err := s.q.AnalyticsDeploymentsPerDay(ctx, store.AnalyticsDeploymentsPerDayParams{Tz: tz, Since: first})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]analyticsDay, days)
	index := make(map[string]int, days)
	for i := range out {
		day := first.AddDate(0, 0, i).Format(time.DateOnly)
		out[i] = analyticsDay{Day: day}
		index[day] = i
	}
	for _, row := range rows {
		if (project != nil && row.ProjectID != *project) || !sc.sees(row.ProjectID, row.EnvironmentName) {
			continue
		}
		if i, ok := index[row.Day]; ok {
			out[i].Total += row.Total
			out[i].Failed += row.Failed
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": out})
}

// analyticsActivityItem is an activity item with the project it happened in.
type analyticsActivityItem struct {
	activityItem
	ProjectID   uuid.UUID `json:"projectId"`
	ProjectName string    `json:"projectName"`
}

// analyticsActivity lists activity across the caller's projects, newest first, filtered
// by project, app, person and time range.
func (s *Server) analyticsActivity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.analyticsScope(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	project, err := sc.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	query := r.URL.Query()
	params := store.ListAnalyticsActivityParams{ProjectIds: sc.ids, PageSize: 50}
	if project != nil {
		params.ProjectIds = []uuid.UUID{*project}
	}
	if raw := query.Get("app"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			s.fail(w, r, badRequest("app must be an ID"))
			return
		}
		target := id.String()
		params.TargetID = &target
	}
	if raw := query.Get("actor"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			s.fail(w, r, badRequest("actor must be an ID"))
			return
		}
		params.ActorID = &id
	}
	if v, err := strconv.Atoi(query.Get("limit")); err == nil && v >= 1 && v <= 100 {
		params.PageSize = int32(v)
	}
	if v, err := strconv.ParseInt(query.Get("before"), 10, 64); err == nil {
		params.BeforeSeq = &v
	}
	params.Since = time.Now().AddDate(0, 0, -analyticsDays(r, 1, 7, 30, 90))

	rows, err := s.q.ListAnalyticsActivity(ctx, params)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names, err := s.q.AnalyticsActivityNames(ctx, params.ProjectIds)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	byID := make(map[string]activityName, len(names))
	for _, n := range names {
		byID[n.ID] = activityName(n)
	}

	out := make([]analyticsActivityItem, 0, len(rows))
	for _, e := range rows {
		if e.ProjectID == nil {
			continue
		}
		item := newActivityItem(activityRow{
			ID: e.ID, Seq: e.Seq, OccurredAt: e.OccurredAt, ActorType: e.ActorType, ActorLabel: e.ActorLabel,
			Action: e.Action, TargetType: e.TargetType, TargetID: e.TargetID, Outcome: e.Outcome, Changes: e.Changes, UserAgent: e.UserAgent,
		}, byID)
		if item.EnvironmentID != nil && !sc.sees(*e.ProjectID, item.EnvironmentName) {
			continue // In an environment the caller has no permissions in
		}
		out = append(out, analyticsActivityItem{activityItem: item, ProjectID: *e.ProjectID, ProjectName: sc.projects[*e.ProjectID]})
	}
	var next *int64
	if len(rows) == int(params.PageSize) {
		next = &rows[len(rows)-1].Seq
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out, "next": next})
}

// analyticsSecurityService is one deployed app and what its image's latest scan found.
type analyticsSecurityService struct {
	ProjectID       uuid.UUID        `json:"projectId"`
	ProjectName     string           `json:"projectName"`
	EnvironmentID   uuid.UUID        `json:"environmentId"`
	EnvironmentName string           `json:"environmentName"`
	AppID           uuid.UUID        `json:"appId"`
	AppName         string           `json:"appName"`
	Counts          map[string]int64 `json:"counts"`
	Fixable         int64            `json:"fixable"`
	Secrets         int64            `json:"secrets"` // Open secrets found in the image's files
	CheckedAt       *time.Time       `json:"checkedAt"`
}

type analyticsSecurity struct {
	// Services counts deployed apps: how many have a scan result, and how many of those
	// run an image with critical, or high but no critical, vulnerabilities.
	Services struct {
		Deployed     int `json:"deployed"`
		Scanned      int `json:"scanned"`
		WithCritical int `json:"withCritical"`
		WithHigh     int `json:"withHigh"`
		WithSecrets  int `json:"withSecrets"` // Run an image with secrets in its files
	} `json:"services"`
	// Vulnerabilities counts open findings once per image, however many apps run it.
	Vulnerabilities struct {
		Counts  map[string]int64 `json:"counts"`
		Fixable int64            `json:"fixable"`
		Images  int              `json:"images"`
	} `json:"vulnerabilities"`
	// Secrets counts open secrets found in images' files, once per image.
	Secrets struct {
		Total  int64 `json:"total"`
		Images int   `json:"images"` // Images with at least one secret
	} `json:"secrets"`
	TopServices []analyticsSecurityService      `json:"topServices"` // Most exposed first, at most 10
	TopFindings []store.AnalyticsTopFindingsRow `json:"topFindings"`
}

// hasScanResult is true when an image's latest scan has findings to show: it succeeded,
// or it's a re-check of a scan that did.
func hasScanResult(status string, finished *time.Time) bool {
	return status == "succeeded" || ((status == "pending" || status == "matching") && finished != nil)
}

// analyticsSecurity sums up what scans found in the deployed images of the projects and
// environments the caller can see, optionally for one project.
func (s *Server) analyticsSecurity(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.analyticsScope(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	project, err := sc.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.AnalyticsSecurityApps(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := analyticsSecurity{TopServices: []analyticsSecurityService{}, TopFindings: []store.AnalyticsTopFindingsRow{}}
	out.Vulnerabilities.Counts = map[string]int64{"critical": 0, "high": 0, "medium": 0, "low": 0, "unknown": 0}
	type imageOpen struct {
		counts           map[string]int64
		fixable, secrets int64
	}
	images := map[string]*imageOpen{}
	visible := []uuid.UUID{}
	for _, row := range rows {
		if (project != nil && row.ProjectID != *project) || !sc.sees(row.ProjectID, row.EnvironmentName) {
			continue
		}
		visible = append(visible, row.AppID)
		out.Services.Deployed++
		if !hasScanResult(row.Status, row.FinishedAt) {
			continue
		}
		out.Services.Scanned++
		switch {
		case row.Critical > 0:
			out.Services.WithCritical++
		case row.High > 0:
			out.Services.WithHigh++
		}
		counts := map[string]int64{"critical": row.Critical, "high": row.High, "medium": row.Medium, "low": row.Low, "unknown": row.Unknown}
		if row.Secrets > 0 {
			out.Services.WithSecrets++
		}
		// An image counts once however many services run it. Services can ignore different
		// findings of it, so it counts with the most any of them leaves open.
		img := images[row.Digest]
		if img == nil {
			img = &imageOpen{counts: map[string]int64{}}
			images[row.Digest] = img
		}
		for k, v := range counts {
			img.counts[k] = max(img.counts[k], v)
		}
		img.fixable, img.secrets = max(img.fixable, row.Fixable), max(img.secrets, row.Secrets)
		if row.Critical+row.High+row.Medium+row.Low+row.Unknown+row.Secrets > 0 {
			out.TopServices = append(out.TopServices, analyticsSecurityService{
				ProjectID: row.ProjectID, ProjectName: sc.projects[row.ProjectID], EnvironmentID: row.EnvironmentID, EnvironmentName: row.EnvironmentName,
				AppID: row.AppID, AppName: row.AppName, Counts: counts, Fixable: row.Fixable, Secrets: row.Secrets, CheckedAt: row.FinishedAt,
			})
		}
	}
	for _, img := range images {
		for k, v := range img.counts {
			out.Vulnerabilities.Counts[k] += v
		}
		out.Vulnerabilities.Fixable += img.fixable
		out.Secrets.Total += img.secrets
		if img.secrets > 0 {
			out.Secrets.Images++
		}
	}
	out.Vulnerabilities.Images = len(images)
	slices.SortStableFunc(out.TopServices, func(a, b analyticsSecurityService) int {
		for _, sev := range []string{"critical", "high"} {
			if d := b.Counts[sev] - a.Counts[sev]; d != 0 {
				return int(d)
			}
		}
		if d := b.Secrets - a.Secrets; d != 0 { // A leaked secret ranks with the high ones
			return int(d)
		}
		for _, sev := range []string{"medium", "low", "unknown"} {
			if d := b.Counts[sev] - a.Counts[sev]; d != 0 {
				return int(d)
			}
		}
		return strings.Compare(a.AppName, b.AppName)
	})
	if len(out.TopServices) > 10 {
		out.TopServices = out.TopServices[:10]
	}
	if len(visible) > 0 {
		if out.TopFindings, err = s.q.AnalyticsTopFindings(ctx, visible); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// analyticsAppAdvice is one deployed app's advisory, with where it runs.
type analyticsAppAdvice struct {
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
	appAdvice
}

// analyticsAdvisoryWorkers bounds how many environments are checked at once. Each may ask
// its cluster for log shapes, so a slow cluster mustn't hold up the rest.
const analyticsAdvisoryWorkers = 4

// analyticsAdvisory runs the advisory over every deployed app the caller can see, or those
// of one project with ?project=. Like the environment advisory, it's worked out on request.
func (s *Server) analyticsAdvisory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.analyticsScope(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	project, err := sc.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	envs, err := s.q.EnvironmentsWithDeployedApps(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	envs = slices.DeleteFunc(envs, func(e store.Environment) bool {
		return (project != nil && e.ProjectID != *project) || !sc.sees(e.ProjectID, e.Name) ||
			!sc.eff.CanIn(authz.AppRead, e.ProjectID, e.Name)
	})

	results := make([][]analyticsAppAdvice, len(envs))
	errs := make([]error, len(envs))
	sem := make(chan struct{}, analyticsAdvisoryWorkers)
	var wg sync.WaitGroup
	for i, env := range envs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			apps, err := s.q.DeployedRevisions(ctx, env.ID)
			if err != nil {
				errs[i] = err
				return
			}
			advice, err := s.adviseApps(ctx, env, apps)
			if err != nil {
				errs[i] = err
				return
			}
			for _, a := range advice {
				results[i] = append(results[i], analyticsAppAdvice{
					ProjectID: env.ProjectID, ProjectName: sc.projects[env.ProjectID],
					EnvironmentID: env.ID, EnvironmentName: env.Name, appAdvice: a,
				})
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		s.internal(w, r, err)
		return
	}
	out := []analyticsAppAdvice{}
	for _, r := range results {
		out = append(out, r...)
	}
	slices.SortStableFunc(out, func(a, b analyticsAppAdvice) int {
		return cmp.Or(strings.Compare(a.ProjectName, b.ProjectName), strings.Compare(a.EnvironmentName, b.EnvironmentName), strings.Compare(a.AppName, b.AppName))
	})
	writeJSON(w, http.StatusOK, map[string]any{"apps": out, "checkedAt": time.Now().UTC()})
}

// analyticsIgnores lists the findings apps ignore, or ignored before, across the projects
// the caller sees, so the security team can review the reasons. ?project= keeps one
// project; ?status= keeps active, expired or removed ones.
func (s *Server) analyticsIgnores(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.analyticsScope(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	project, err := sc.project(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	status := r.URL.Query().Get("status")
	if status != "" && status != "active" && status != "expired" && status != "removed" {
		s.fail(w, r, badRequest("status must be active, expired or removed"))
		return
	}
	rows, err := s.q.AnalyticsFindingIgnores(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := []store.AnalyticsFindingIgnoresRow{}
	for _, row := range rows {
		if (project != nil && row.ProjectID != *project) || !sc.sees(row.ProjectID, row.EnvironmentName) || (status != "" && row.Status != status) {
			continue
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ignores": out})
}
