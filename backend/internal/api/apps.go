package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/tmpl"
)

const maxSecretBytes = 64 * 1024

// projectIDFrom reads the project that guard has already authorized.
func projectIDFrom(r *http.Request) (uuid.UUID, error) { return pathUUID(r, "projectID") }

func (s *Server) environmentFrom(r *http.Request) (store.Environment, error) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		return store.Environment{}, err
	}
	id, err := pathUUID(r, "environmentID")
	if err != nil {
		return store.Environment{}, err
	}
	// Both IDs must match, so a project grant can't reach another project's Environment.
	return s.q.GetEnvironment(r.Context(), store.GetEnvironmentParams{ID: id, ProjectID: projectID})
}

type environmentView struct {
	store.ListEnvironmentsRow
	// Domains are the ones on the cluster that this project may use.
	Domains       []string `json:"domains"`
	DefaultDomain string   `json:"defaultDomain"`
	// ApprovalDomains are the ones whose endpoints wait for someone to approve them.
	ApprovalDomains []string `json:"approvalDomains"`
	Connected       bool     `json:"connected"`
	// PullRequest is set on a PR environment.
	PullRequest *prEnvironmentView `json:"pullRequest"`
}

func (s *Server) listEnvironments(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	eff, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	rows, err := s.q.ListEnvironments(ctx, projectID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	prs, err := s.q.ProjectPREnvironments(ctx, projectID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	prOf := map[uuid.UUID]store.ProjectPREnvironmentsRow{}
	for _, p := range prs {
		prOf[*p.EnvironmentID] = p
	}
	// Only environments where the person holds some permission are listed.
	out := []environmentView{}
	for _, e := range rows {
		if !eff.SeesEnvironment(projectID, e.Name) {
			continue
		}
		domains, err := s.q.EnvironmentDomains(ctx, store.EnvironmentDomainsParams{ClusterID: e.ClusterID, ProjectID: projectID})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		v := environmentView{ListEnvironmentsRow: e, Domains: []string{}, ApprovalDomains: []string{}}
		for _, d := range domains {
			v.Domains = append(v.Domains, d.Name)
			// The cluster's default comes first; without it, the first one the project may use.
			if v.DefaultDomain == "" {
				v.DefaultDomain = d.Name
			}
			if d.RequiresApproval {
				v.ApprovalDomains = append(v.ApprovalDomains, d.Name)
			}
		}
		v.Connected = e.ClusterLastSeenAt != nil && time.Since(*e.ClusterLastSeenAt) < connectedAfter
		if p, ok := prOf[e.ID]; ok {
			v.PullRequest = prViewOf(p)
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"environments": out})
}

type createEnvironmentRequest struct {
	Name      string    `json:"name"`
	ClusterID uuid.UUID `json:"clusterId"`
	// CopyFrom is an environment of the same project whose settings and apps the new one
	// starts with. See copyEnvironment.
	CopyFrom *uuid.UUID `json:"copyFrom,omitempty"`
}

func (s *Server) createEnvironment(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req createEnvironmentRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := render.ValidName(req.Name, 22); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	if reservedPRName(req.Name) {
		s.fail(w, r, badRequest("names with -pr- and a number are kept for PR environments"))
		return
	}
	ctx := r.Context()
	creator := sessionFrom(ctx).UserID
	eff, err := authz.Load(ctx, s.q, creator)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Someone limited to some environments may only create those.
	if !eff.CanIn(authz.EnvironmentManage, projectID, req.Name) {
		s.fail(w, r, forbidden("you can't manage an environment called "+req.Name+" in this project"))
		return
	}
	var env store.Environment
	ev := audit.Event{Action: "environment.create", TargetType: "environment", TargetID: req.Name, ProjectID: &projectID,
		Changes: map[string]any{"name": req.Name, "clusterId": req.ClusterID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		project, err := q.GetProject(ctx, projectID)
		if err != nil {
			return err
		}
		cluster, err := q.GetCluster(ctx, req.ClusterID)
		if errors.Is(err, pgx.ErrNoRows) {
			return badRequest("that cluster no longer exists")
		}
		if err != nil {
			return err
		}
		if cluster.Role != "apps" {
			return badRequest("that cluster only runs builds")
		}
		if err := checkPlacement(ctx, q, cluster, projectID, req.Name); err != nil {
			return err
		}
		namespace := project.Slug + "-" + req.Name
		if strings.HasPrefix(namespace, "kube-") || strings.HasPrefix(namespace, "aduana-") {
			return badRequest("that name is reserved. Rename the environment or project")
		}
		env, err = q.CreateEnvironment(ctx, store.CreateEnvironmentParams{
			ProjectID: projectID, ClusterID: req.ClusterID, Name: req.Name, Namespace: namespace, CreatedBy: &creator,
		})
		if err != nil {
			return err
		}
		ev.TargetID = env.ID.String()
		if req.CopyFrom != nil {
			if err := s.copyEnvironment(ctx, q, eff, *req.CopyFrom, &env, creator, ev); err != nil {
				return err
			}
		}
		_, err = s.buildEnvironmentBundle(ctx, q, env, project)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, env)
}

// copyEnvironment gives a new environment the settings and apps of another environment in
// the same project. Approval settings and the canvas layout carry over. Each app is copied
// as duplicateApp copies one, so routes and secrets stay behind, and nothing is deployed:
// the copied apps show up as changes to apply.
func (s *Server) copyEnvironment(ctx context.Context, q *store.Queries, eff *authz.Effective, fromID uuid.UUID, env *store.Environment, by uuid.UUID, ev *audit.Event) error {
	from, err := q.GetEnvironment(ctx, store.GetEnvironmentParams{ID: fromID, ProjectID: env.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return badRequest("the environment to copy from no longer exists")
	}
	if err != nil {
		return err
	}
	if pr, err := prEnvironmentFor(ctx, q, from.ID); err != nil {
		return err
	} else if pr != nil {
		return badRequest("a PR environment can't be copied. Copy its base environment instead")
	}
	if err := q.SetEnvironmentApproval(ctx, store.SetEnvironmentApprovalParams{
		ID: env.ID, RequireApproval: from.RequireApproval, AllowSelfApproval: from.AllowSelfApproval, ApproveBaseUpdates: from.ApproveBaseUpdates,
	}); err != nil {
		return err
	}
	env.RequireApproval, env.AllowSelfApproval, env.ApproveBaseUpdates = from.RequireApproval, from.AllowSelfApproval, from.ApproveBaseUpdates
	apps, err := q.EnvironmentApps(ctx, from.ID)
	if err != nil {
		return err
	}
	if len(apps) > 0 && !eff.CanIn(authz.AppWrite, env.ProjectID, env.Name) {
		return forbidden("you can't create apps in this project, so its apps can't be copied")
	}
	ids := map[string]string{}
	names := make([]string, 0, len(apps))
	for _, a := range apps {
		created, err := s.copyApp(ctx, q, eff, from, *env, a, a.Name, by)
		if err != nil {
			var apiErr *apiError
			if errors.As(err, &apiErr) {
				return &apiError{apiErr.Status, apiErr.Code, a.Name + ": " + apiErr.Message}
			}
			return err
		}
		ids[a.ID.String()] = created.ID.String()
		names = append(names, a.Name)
	}
	ev.Changes = map[string]any{"name": env.Name, "clusterId": env.ClusterID, "copyFrom": from.Name, "apps": names}
	return copyLayout(ctx, q, from.ID, env.ID, ids)
}

// copyLayout places copied apps where their originals sit on the source's canvas. ids maps
// each original app ID to its copy's.
func copyLayout(ctx context.Context, q *store.Queries, fromID, toID uuid.UUID, ids map[string]string) error {
	raw, err := q.GetCanvasLayout(ctx, fromID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var positions map[string]json.RawMessage
	if err := json.Unmarshal(raw, &positions); err != nil {
		return nil // A layout that can't be read just isn't copied
	}
	moved := map[string]json.RawMessage{}
	for id, pos := range positions {
		if to, ok := ids[id]; ok {
			moved[to] = pos
		}
	}
	if len(moved) == 0 {
		return nil
	}
	if raw, err = json.Marshal(moved); err != nil {
		return err
	}
	return q.SaveCanvasLayout(ctx, store.SaveCanvasLayoutParams{EnvironmentID: toID, Positions: raw})
}

func (s *Server) deleteEnvironment(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	// A PR environment goes with everything in it, and stays gone until the PR has a new commit.
	pr, err := prEnvironmentFor(ctx, s.q, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if pr != nil {
		who := sessionFrom(ctx).User.Email
		if err := s.deletePREnvironment(ctx, *pr, who); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ev := audit.Event{Action: "environment.delete", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"name": env.Name}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		if n, err := q.CountBasePREnvironments(ctx, env.ID); err != nil {
			return err
		} else if n > 0 {
			return conflict("this environment still has PR environments. Turn PR environments off and wait for them to go first")
		}
		n, err := q.CountEnvironmentApps(ctx, env.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("delete this environment's apps first")
		}
		// An empty bundle prunes everything in this scope, including the Namespace.
		if err := s.storeEmptyBundle(ctx, q, locked); err != nil {
			return err
		}
		return q.DeleteEnvironment(ctx, env.ID)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// revisionSecret is one secret as a revision pins it.
type revisionSecret struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version int32  `json:"version"`
}

// buildEnvironmentBundle renders every deployed app at its deployed revision. Other apps
// keep their exact image and secret versions, so a deploy can't change them by accident.
func (s *Server) buildEnvironmentBundle(ctx context.Context, q *store.Queries, env store.Environment, project store.Project) (store.Bundle, error) {
	cluster, err := q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return store.Bundle{}, err
	}
	rows, err := q.DeployedRevisions(ctx, env.ID)
	if err != nil {
		return store.Bundle{}, err
	}
	apps := make([]render.App, 0, len(rows))
	deployed := map[string]int32{}
	for _, row := range rows {
		w, err := workloadFrom(row.Spec, row.Secrets, row.ResolvedImage)
		if err != nil {
			return store.Bundle{}, err
		}
		a := render.App{ID: row.ID.String(), Name: row.Name, Spec: w.Spec, Image: w.Image, Secrets: w.Secrets}
		if row.RestartedAt != nil {
			a.RestartedAt = row.RestartedAt.UTC().Format(time.RFC3339)
		}
		a.Stopped = row.StoppedAt != nil
		deployed[a.ID] = row.Number
		apps = append(apps, a)
	}
	if err := applyRollouts(ctx, q, env.ID, apps, deployed); err != nil {
		return store.Bundle{}, err
	}
	// Endpoints that wait for approval, or were refused, are left out until someone
	// approves them. Everything else about their apps deploys as usual.
	gate, err := reconcileEndpoints(ctx, q, store.RouteSpecsParams{EnvironmentID: &env.ID}, nil)
	if err != nil {
		return store.Bundle{}, err
	}
	for i := range apps {
		id, err := uuid.Parse(apps[i].ID)
		if err != nil {
			return store.Bundle{}, err
		}
		apps[i].Spec.Routes = gate.servable(id, apps[i].Spec.Routes)
		for j := range apps[i].Workloads {
			apps[i].Workloads[j].Spec.Routes = gate.servable(id, apps[i].Workloads[j].Spec.Routes)
		}
	}
	repoApps, err := q.EnvironmentRepoApps(ctx, env.ID)
	if err != nil {
		return store.Bundle{}, err
	}
	built := map[string]bool{}
	for _, id := range repoApps {
		built[id.String()] = true
	}
	for i := range apps {
		apps[i].Built = built[apps[i].ID]
	}
	sources, err := q.ListRegistrySources(ctx)
	if err != nil {
		return store.Bundle{}, err
	}
	pulls := pullSecrets(sources, apps)
	revision, err := q.NextBundleRevision(ctx, store.NextBundleRevisionParams{ClusterID: env.ClusterID, Scope: env.ID.String()})
	if err != nil {
		return store.Bundle{}, err
	}
	applied, err := applyDefaultEgress(ctx, q, apps)
	if err != nil {
		return store.Bundle{}, err
	}
	if err := q.SetEnvironmentDefaultEgress(ctx, store.SetEnvironmentDefaultEgressParams{ID: env.ID, Applied: applied}); err != nil {
		return store.Bundle{}, err
	}
	// Workload security is the defaults plus each app's overrides.
	for i := range apps {
		apps[i].Spec.Security = apps[i].Spec.AppSecurity.Effective()
	}
	destinations, err := destinationCIDRs(ctx, q, apps)
	if err != nil {
		return store.Bundle{}, err
	}
	restorable, err := q.RestorableAppIDs(ctx, store.RestorableAppIDsParams{EnvironmentID: env.ID, RetentionDays: deletedRetentionDays})
	if err != nil {
		return store.Bundle{}, err
	}
	keep := make([]string, len(restorable))
	for i, id := range restorable {
		keep[i] = id.String()
	}
	payload, err := render.EnvironmentBundle(render.Environment{
		ID: env.ID.String(), Project: project.Slug, ProjectID: project.ID.String(), ProjectName: project.Name, Name: env.Name, Namespace: env.Namespace, GatewayFrom: cluster.GatewayNamespace,
		RegistryKey: "registry:" + env.ClusterID.String(), PullSecrets: pulls, Destinations: destinations,
		RestorableApps: keep,
	}, apps, env.ClusterID.String(), revision)
	var refErr *render.RefError
	if errors.As(err, &refErr) {
		return store.Bundle{}, conflict(refErr.Message)
	}
	if err != nil {
		return store.Bundle{}, err
	}
	return s.storeBundle(ctx, q, env.ClusterID, payload)
}

// systemEnvironment is what system variables need to know about an Environment.
func systemEnvironment(env store.Environment, project store.Project) render.Environment {
	return render.Environment{ID: env.ID.String(), Name: env.Name, Namespace: env.Namespace,
		Project: project.Slug, ProjectID: project.ID.String(), ProjectName: project.Name}
}

type appStatus struct {
	Ready int32 `json:"ready"`
	// Updated counts instances already on the latest revision; during a rollout it
	// trails Desired, which tells the UI which instances are still being replaced.
	Updated int32     `json:"updated"`
	Desired int32     `json:"desired"`
	Phase   string    `json:"phase"`
	Message string    `json:"message"`
	Usage   *appUsage `json:"usage"`
	// Instances lists each pod. It's empty until an agent that reports pods sends status.
	Instances []instanceView `json:"instances"`
	// Volumes is how full each instance's volume is, fullest first. Empty until an agent
	// that reports volumes sends status.
	Volumes []volumeRecord `json:"volumes"`
}

// volumeViews reads stored volume usage, fullest first.
func volumeViews(raw []byte) []volumeRecord {
	out := []volumeRecord{}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []volumeRecord{}
	}
	share := func(v volumeRecord) float64 {
		if v.CapacityBytes == 0 {
			return 0
		}
		return float64(v.UsedBytes) / float64(v.CapacityBytes)
	}
	slices.SortStableFunc(out, func(a, b volumeRecord) int { return cmp.Compare(share(b), share(a)) })
	return out
}

// instanceRecord is one pod as stored in workload_status.instances.
type instanceRecord struct {
	Name     string `json:"name"`
	State    string `json:"state"`
	Outdated bool   `json:"outdated"`
	Restarts int32  `json:"restarts"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
}

// instanceView is one pod as the UI sees it: Kubernetes reasons become plain words.
type instanceView struct {
	Name     string `json:"name"`
	State    string `json:"state"` // ready, starting, failed, terminating
	Outdated bool   `json:"outdated"`
	Restarts int32  `json:"restarts"`
	Message  string `json:"message"`
}

func instanceViews(raw []byte) []instanceView {
	var recs []instanceRecord
	_ = json.Unmarshal(raw, &recs) // Rows written before instances existed hold '[]'.
	out := make([]instanceView, len(recs))
	for i, r := range recs {
		msg := plainStatus(r.Reason, r.Message)
		if msg == "" {
			msg = r.Reason // Better a Kubernetes word than no hint at all.
		}
		out[i] = instanceView{Name: r.Name, State: r.State, Outdated: r.Outdated, Restarts: r.Restarts, Message: msg}
	}
	return out
}

// appUsage is live usage over all running instances. Requested is the CPU request and
// Limit the memory limit, both summed, so the UI can show usage as a share.
type appUsage struct {
	CPUMillicores    int64 `json:"cpuMillicores"`
	CPURequested     int64 `json:"cpuRequestedMillicores"`
	MemoryBytes      int64 `json:"memoryBytes"`
	MemoryLimitBytes int64 `json:"memoryLimitBytes"`
}

type appView struct {
	ID               uuid.UUID       `json:"id"`
	Name             string          `json:"name"`
	LatestRevision   int32           `json:"latestRevision"`
	DeployedRevision *int32          `json:"deployedRevision"`
	Spec             json.RawMessage `json:"spec"`
	Status           *appStatus      `json:"status"`
	DeployStatus     string          `json:"deployStatus"`
	DeployError      string          `json:"deployError"`
	// Rollout is set for an app on blue/green slots.
	Rollout *rolloutView `json:"rollout"`
	// StoppedAt is when someone shut the app down; nil while it runs.
	StoppedAt *time.Time `json:"stoppedAt"`
	// SystemVariables are what the platform sets on the app, from its latest settings.
	SystemVariables []render.SystemVariable `json:"systemVariables"`
	// TemplateInstance is the template deploy the app came from, if any, and
	// TemplateService its service in that template.
	TemplateInstance *uuid.UUID `json:"templateInstance"`
	TemplateService  string     `json:"templateService,omitempty"`
	// Tech is what the app's image runs, such as laravel or nginx, once a scan has told.
	Tech string `json:"tech,omitempty"`
}

// plainStatus rewrites Kubernetes reasons, because developers shouldn't need to know them.
func plainStatus(reason, message string) string {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName":
		return "We couldn't download this image. Check its name and that it's public."
	case "CrashLoopBackOff":
		return "The app keeps crashing on start. Check its logs."
	case "OOMKilled":
		return "The app ran out of memory. Give it more memory in its settings."
	case "CreateContainerConfigError":
		if strings.Contains(message, "runAsNonRoot") || strings.Contains(message, "non-root") {
			return "This image runs as root, which isn't allowed here. Use an image that runs as a normal user."
		}
		return "The app's settings couldn't be applied."
	case "Unschedulable", "FailedScheduling", "FailedCreate":
		return "There isn't enough capacity to start this app right now."
	}
	return ""
}

func (s *Server) listApps(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	rows, err := s.q.ListApps(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	rollouts, err := s.q.EnvironmentRollouts(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	rolloutOf := map[uuid.UUID]store.AppRollout{}
	for _, ro := range rollouts {
		rolloutOf[ro.AppID] = ro
	}
	project, err := s.q.GetProject(ctx, env.ProjectID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	renv := systemEnvironment(env, project)
	out := make([]appView, len(rows))
	saved := map[uuid.UUID]*render.Delivery{} // Settings show as last saved, deployed or not
	for i, a := range rows {
		v := appView{ID: a.ID, Name: a.Name, LatestRevision: a.LatestRevision, DeployedRevision: a.DeployedRevision,
			Spec: normalizedSpec(a.Spec), DeployStatus: a.DeployStatus, DeployError: a.DeployError, StoppedAt: a.StoppedAt,
			TemplateInstance: a.TemplateInstanceID, Tech: a.Tech}
		if a.TemplateService != nil {
			v.TemplateService = *a.TemplateService
		}
		var spec render.AppSpec
		if err := json.Unmarshal(a.Spec, &spec); err == nil {
			spec.Normalize()
			saved[a.ID] = spec.Delivery
			v.SystemVariables = render.SystemVariables(renv, render.App{ID: a.ID.String(), Name: a.Name, Spec: spec})
		}
		if a.Phase != nil {
			v.Status = &appStatus{Ready: *a.Ready, Updated: deref(a.Updated), Desired: *a.Desired, Phase: *a.Phase, Message: plainStatus(*a.Reason, *a.Message),
				Instances: instanceViews(a.Instances), Volumes: volumeViews(a.Volumes)}
			if a.CpuMillicores != nil && a.MemoryBytes != nil {
				v.Status.Usage = &appUsage{CPUMillicores: *a.CpuMillicores, MemoryBytes: *a.MemoryBytes,
					CPURequested: deref(a.CpuRequestMillicores), MemoryLimitBytes: deref(a.MemoryLimitBytes)}
			}
		}
		if ro, ok := rolloutOf[a.ID]; ok {
			v.Rollout = viewRollout(ro)
		}
		out[i] = v
	}
	positions, err := s.q.GetCanvasLayout(ctx, env.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		positions = []byte("{}")
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	links, err := s.environmentLinks(ctx, env, rows)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	external, err := s.environmentExternal(ctx, env, rows)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	repoApps, err := s.q.EnvironmentRepoApps(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	srcRows, err := s.q.EnvironmentRepoSources(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	type repoSource struct {
		URL        string `json:"url"`
		Branch     string `json:"branch"`
		Dockerfile string `json:"dockerfile"`
		WaitForCI  bool   `json:"waitForCi"`
		builderOptions
		buildOptions
	}
	sources := map[string]repoSource{}
	for _, row := range srcRows {
		src := repoSource{URL: gitprovider.WebURL(row.Provider, row.BaseUrl, row.Repo), Branch: row.Branch, Dockerfile: row.DockerfilePath, WaitForCI: row.WaitForCi,
			builderOptions: linkBuilder(row.Builder, row.StaticSite, row.StaticScript, row.StaticOutput),
			buildOptions:   linkOptions(row.BuildContext, row.BuildTarget, row.BuildArgs)}
		if d := saved[row.AppID]; d != nil && d.Repo != nil {
			src.Branch, src.Dockerfile, src.WaitForCI = d.Repo.Branch, d.Repo.Dockerfile, d.Repo.WaitForCI
			src.builderOptions, src.buildOptions = asLink(d.Repo.RepoBuildOptions)
		}
		sources[row.AppID.String()] = src
	}
	names, err := s.q.EnvironmentSecretNames(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Secret names, never values, so people can pick what to reference.
	secretNames := map[string][]string{}
	for _, n := range names {
		secretNames[n.AppID.String()] = append(secretNames[n.AppID.String()], n.Name)
	}
	// Each repo app's latest build, so the canvas can show it building.
	latest, err := s.q.EnvironmentLatestBuilds(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	builds := map[string]store.EnvironmentLatestBuildsRow{}
	for _, b := range latest {
		builds[b.AppID.String()] = b
	}
	// Each app's last successful deploy, so the canvas can mark the moment one goes live.
	succeeded, err := s.q.EnvironmentLiveRuns(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	liveRuns := map[string]store.EnvironmentLiveRunsRow{}
	for _, run := range succeeded {
		liveRuns[run.AppID.String()] = run
	}
	watched, err := s.q.EnvironmentAutoDeploys(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	autoDeploy := map[string]autoDeployView{}
	for _, d := range watched {
		autoDeploy[d.AppID.String()] = viewAutoDeploy(d)
	}
	for id, d := range saved {
		if d == nil || d.AutoDeploy == nil {
			continue
		}
		if !d.AutoDeploy.Enabled {
			delete(autoDeploy, id.String())
			continue
		}
		v := autoDeploy[id.String()] // What the watcher last found stays
		live := render.AutoDeploy{Enabled: v.Policy != "", Policy: v.Policy, SemverLevel: v.SemverLevel, Prerelease: v.Prerelease, TagFilter: v.TagFilter, DeployNow: v.DeployNow}
		v.Waiting = live != *d.AutoDeploy
		v.Policy, v.SemverLevel, v.Prerelease, v.TagFilter, v.DeployNow = d.AutoDeploy.Policy, d.AutoDeploy.SemverLevel, d.AutoDeploy.Prerelease, d.AutoDeploy.TagFilter, d.AutoDeploy.DeployNow
		autoDeploy[id.String()] = v
	}
	// What the scan of each app's deployed image found, so the canvas can flag it.
	security, err := s.environmentSecurity(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	instances, err := s.q.EnvironmentTemplateInstances(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if instances == nil {
		instances = []store.EnvironmentTemplateInstancesRow{}
	}
	// Endpoints that don't serve yet: waiting for approval, or refused.
	endpoints, err := environmentNotices(ctx, s.q, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Open alerts, so the canvas can flag the apps they're about.
	alerts, err := s.environmentAlertFlags(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": out, "alerts": alerts, "endpoints": endpoints, "templateInstances": instances, "repoApps": repoApps, "repoSources": sources, "builds": builds, "liveRuns": liveRuns, "secretNames": secretNames, "links": links, "external": external, "autoDeploy": autoDeploy, "security": security, "positions": json.RawMessage(positions)})
}

func (s *Server) checkSpec(ctx context.Context, q *store.Queries, env store.Environment, appID uuid.UUID, spec *render.AppSpec) error {
	spec.Normalize()
	if appID == uuid.Nil {
		// A new app's delivery settings go straight to where they apply, as it doesn't run yet.
		// This also keeps out what a copied or made up spec says about them.
		spec.Delivery = nil
	}
	if err := s.checkVolume(ctx, q, env, appID, spec); err != nil {
		return err
	}
	allowed, err := q.EnvironmentDomains(ctx, store.EnvironmentDomainsParams{ClusterID: env.ClusterID, ProjectID: env.ProjectID})
	if err != nil {
		return err
	}
	domains := make([]string, len(allowed))
	for i, d := range allowed {
		domains[i] = d.Name
	}
	// A domain that is on the cluster but not this project's to use gets its own message.
	onCluster, err := q.ClusterDomainFlags(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	for _, r := range spec.Routes {
		base := baseDomain(r.Host)
		if slices.Contains(domains, base) {
			continue
		}
		for _, d := range onCluster {
			if d.Name == base {
				return forbidden(fmt.Sprintf("this project isn't allowed to use %s. Ask whoever manages domains to add it", base))
			}
		}
	}
	if err := spec.Validate(domains); err != nil {
		return badRequest(err.Error())
	}
	if spec.Deploy.StartOrder == render.StartParallel {
		cluster, err := q.GetCluster(ctx, env.ClusterID)
		if err != nil {
			return err
		}
		if !agentAtLeast(cluster.AgentVersion, minStartOrderAgent) {
			return badRequest(fmt.Sprintf("starting all instances together needs the cluster agent at version %s or later. Ask an admin to upgrade %s", minStartOrderAgent, cluster.Name))
		}
	}
	if spec.Deploy.IsBlueGreen() {
		cluster, err := q.GetCluster(ctx, env.ClusterID)
		if err != nil {
			return err
		}
		if !agentSupportsSlots(cluster.AgentVersion) {
			return badRequest(fmt.Sprintf("blue/green needs the cluster agent at version %s or later. Ask an admin to upgrade %s", minSlotAgent, cluster.Name))
		}
	}
	return checkRouteCollisions(ctx, q, env.ClusterID, appID, spec.ClaimedRoutes())
}

// minVolumeAgent is the first agent that grows claims, and releases them when a volume
// is detached or its app is gone for good.
const minVolumeAgent = "0.7.0"

// minStartOrderAgent is the first agent that replaces a StatefulSet whose start order
// changed, which Kubernetes doesn't allow in place.
const minStartOrderAgent = "0.8.1"

// checkVolume names a newly attached volume, keeps the name of one already deployed, and
// refuses what the cluster can't do: shrinking a claim, or volumes on an older agent.
func (s *Server) checkVolume(ctx context.Context, q *store.Queries, env store.Environment, appID uuid.UUID, spec *render.AppSpec) error {
	v := spec.Volume
	if v == nil {
		return nil
	}
	cluster, err := q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	if !agentAtLeast(cluster.AgentVersion, minVolumeAgent) {
		return badRequest(fmt.Sprintf("volumes need the cluster agent at version %s or later. Ask an admin to upgrade %s", minVolumeAgent, cluster.Name))
	}
	var deployed, saved *render.Volume
	if appID != uuid.Nil {
		app, err := q.GetApp(ctx, store.GetAppParams{ID: appID, EnvironmentID: env.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			latest, err := latestSpec(ctx, q, appID, app.LatestRevision)
			if err != nil {
				return err
			}
			saved = latest.Volume
			if app.DeployedRevision != nil {
				was, err := latestSpec(ctx, q, appID, *app.DeployedRevision)
				if err != nil {
					return err
				}
				deployed = was.Volume
			}
		}
	}
	// A volume sent without a name is the one already there, or a new one.
	if v.Name == "" {
		switch {
		case saved != nil:
			v.Name = saved.Name
		case deployed != nil:
			v.Name = deployed.Name
		default:
			v.Name = render.NewVolumeName()
		}
	}
	if err := render.CheckVolumeChange(deployed, v); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

// newRevision stores an immutable spec and pins the app's secret versions alongside it.
func newRevision(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32, spec []byte, by uuid.UUID) error {
	return newRevisionBy(ctx, q, appID, number, spec, &by)
}

func newRevisionBy(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32, spec []byte, by *uuid.UUID) error {
	rows, err := q.ListAppSecrets(ctx, appID)
	if err != nil {
		return err
	}
	pinned := make([]revisionSecret, len(rows))
	for i, sec := range rows {
		pinned[i] = revisionSecret{ID: sec.ID.String(), Name: sec.Name, Version: sec.CurrentVersion}
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		return err
	}
	if err := q.CreateRevision(ctx, store.CreateRevisionParams{AppID: appID, Number: number, Spec: spec, Secrets: raw, CreatedBy: by}); err != nil {
		return err
	}
	if err := q.SetLatestRevision(ctx, store.SetLatestRevisionParams{ID: appID, LatestRevision: number}); err != nil {
		return err
	}
	// Whoever saved the revision is who added any endpoint that is new in it.
	return reconcileApp(ctx, q, appID, by)
}

type createAppRequest struct {
	Name string         `json:"name"`
	Spec render.AppSpec `json:"spec"`
	Repo *repoRequest   `json:"repo,omitempty"` // Set for apps built from a repo
	// AutoDeploy follows the image's newer tags. Only apps that run an image may set it.
	AutoDeploy *autoDeployRequest `json:"autoDeploy,omitempty"`
}

func (s *Server) createApp(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req createAppRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := render.ValidName(req.Name, 40); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	for k, v := range req.Spec.Variables {
		generated, err := tmpl.Generate(v)
		if err != nil {
			s.fail(w, r, badRequest(k+": "+err.Error()))
			return
		}
		req.Spec.Variables[k] = generated
	}
	ctx := r.Context()
	creator := sessionFrom(ctx).UserID
	var app store.App
	watch := req.AutoDeploy != nil && req.AutoDeploy.Enabled
	if watch && req.Repo != nil {
		s.fail(w, r, badRequest("auto-deploy is for apps that run an image. Apps built from a repo deploy on every push already"))
		return
	}
	ev := audit.Event{Action: "app.create", TargetType: "app", TargetID: req.Name, ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if req.Repo != nil {
			reg, err := q.GetRegistry(ctx, env.ClusterID)
			if err != nil {
				return badRequest("this cluster needs a registry before it can build apps. Ask your Platform team")
			}
			req.Spec.Image = reg.Host + "/building/" + req.Name + ":first-build"
		}
		// New apps start locked down. When there are default destinations, egress is limited
		// to those, which each deploy adds.
		// Security is filled in at deploy. Network settings have their own permission.
		req.Spec.Security, req.Spec.ImageBuilder = render.SecuritySpec{}, ""
		network, err := defaultNetwork(ctx, q)
		if err != nil {
			return err
		}
		req.Spec.Network = network
		if err := s.checkSpec(ctx, q, env, uuid.Nil, &req.Spec); err != nil {
			return err
		}
		if req.Repo == nil {
			if err := s.checkImageAllowed(ctx, q, req.Name, req.Spec.Image); err != nil {
				return err
			}
		}
		if watch {
			if _, err := checkAutoDeploy(ctx, q, env, uuid.Nil, req.Spec.Image, req.AutoDeploy); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(req.Spec)
		if err != nil {
			return err
		}
		app, err = q.CreateApp(ctx, store.CreateAppParams{EnvironmentID: env.ID, Name: req.Name, CreatedBy: &creator})
		if err != nil {
			return err
		}
		ev.TargetID = app.ID.String()
		changes := map[string]any{"name": req.Name, "spec": req.Spec}
		ev.Changes = changes
		if err := newRevision(ctx, q, app.ID, 1, raw, creator); err != nil {
			return err
		}
		if watch {
			changes["autoDeploy"] = req.AutoDeploy.audited()
			return saveAutoDeploy(ctx, q, app.ID, *req.AutoDeploy, creator)
		}
		if req.Repo != nil {
			return s.linkRepo(ctx, q, env, app, req.Repo)
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, app)
}

type updateAppRequest struct {
	Spec render.AppSpec `json:"spec"`
}

func (s *Server) updateApp(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "appID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req updateAppRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.update", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		// Network and delivery settings change only through their own routes.
		latest, err := latestSpec(ctx, q, id, app.LatestRevision)
		if err != nil {
			return err
		}
		req.Spec.Security, req.Spec.Network, req.Spec.Delivery = latest.Security, latest.Network, latest.Delivery
		// How the image was built is known, not chosen: it follows the image.
		if req.Spec.ImageBuilder = ""; req.Spec.Image == latest.Image {
			req.Spec.ImageBuilder = latest.ImageBuilder
		}
		if err := s.checkSpec(ctx, q, env, id, &req.Spec); err != nil {
			return err
		}
		if err := checkReferences(ctx, q, env, app, req.Spec); err != nil {
			return err
		}
		// A new image must come from an allowed registry. Other edits still save for an app
		// whose registry left the list; it is the deploy that is refused.
		if req.Spec.Image != latest.Image {
			if _, err := q.GetRepoLink(ctx, id); errors.Is(err, pgx.ErrNoRows) {
				if err := s.checkImageAllowed(ctx, q, app.Name, req.Spec.Image); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		raw, err := json.Marshal(req.Spec)
		if err != nil {
			return err
		}
		shown := req.Spec
		shown.Delivery = nil // Not what changed, and build args stay out of the audit log
		ev.Changes = map[string]any{"revision": app.LatestRevision + 1, "spec": shown}
		return newRevision(ctx, q, id, app.LatestRevision+1, raw, by)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteApp(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "appID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	events, remove := s.removal(r.Context(), env, []uuid.UUID{id})
	if err := s.audit.MutateEach(r.Context(), events, remove); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type appIDsRequest struct {
	AppIDs []uuid.UUID `json:"appIds"`
}

// appIDs reads the apps a request names, each once.
func appIDs(r *http.Request) ([]uuid.UUID, error) {
	var req appIDsRequest
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	slices.SortFunc(req.AppIDs, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	ids := slices.Compact(req.AppIDs)
	if len(ids) == 0 {
		return nil, badRequest("name at least one app")
	}
	return ids, nil
}

// deleteApps deletes several apps at once. Apps that use each other's variables or secrets
// go together, so nobody has to work out an order.
func (s *Server) deleteApps(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ids, err := appIDs(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	events, remove := s.removal(r.Context(), env, ids)
	if err := s.audit.MutateEach(r.Context(), events, remove); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// removal is the change that deletes apps, all of them or none, with a record for each.
func (s *Server) removal(ctx context.Context, env store.Environment, ids []uuid.UUID) ([]audit.Event, func(*store.Queries) error) {
	events := make([]audit.Event, len(ids))
	leaving := map[uuid.UUID]bool{}
	for i, id := range ids {
		events[i] = audit.Event{Action: "app.delete", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
		leaving[id] = true
	}
	return events, func(q *store.Queries) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		apps := make([]store.App, len(ids))
		var held []string // Why apps can't go, all of it at once
		for i, id := range ids {
			if apps[i], err = q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: id, EnvironmentID: env.ID}); err != nil {
				return err
			}
			events[i].Changes = map[string]any{"name": apps[i].Name, "restorableDays": deletedRetentionDays}
			err := checkNotReferenced(ctx, q, env.ID, apps[i], leaving)
			var refused *apiError
			if errors.As(err, &refused) {
				held = append(held, refused.Message)
			} else if err != nil {
				return err
			}
		}
		if len(held) > 0 {
			slices.Sort(held)
			return conflict(strings.Join(held, ". "))
		}
		deployed := false
		for _, app := range apps {
			// Kept for a while, so the deletion can be undone.
			if err := snapshotApp(ctx, q, app, sessionFrom(ctx).UserID); err != nil {
				return err
			}
			if err := q.DeleteApp(ctx, app.ID); err != nil {
				return err
			}
			deployed = deployed || app.DeployedRevision != nil
		}
		if !deployed {
			return nil
		}
		project, err := q.GetProject(ctx, env.ProjectID)
		if err != nil {
			return err
		}
		_, err = s.buildEnvironmentBundle(ctx, q, locked, project)
		return err
	}
}

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListDeployments(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.fillCommitMessages(r.Context(), app.ID, rows)
	// Deploys that have no deployment yet, or never got one: a build under way or waiting
	// for approval, one the gate refused, a build that failed. Only those as recent as the
	// deployments listed, so the two lists read as one history.
	runs, err := s.q.UndeployedRuns(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if len(rows) == 20 {
		oldest := rows[len(rows)-1].CreatedAt
		kept := runs[:0]
		for _, run := range runs {
			if run.StartedAt.After(oldest) || run.FinishedAt == nil {
				kept = append(kept, run)
			}
		}
		runs = kept
	}
	builds, err := s.q.UnstartedBuilds(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deployments": rows, "runs": runs, "builds": builds})
}

func (s *Server) appFrom(r *http.Request) (store.App, error) {
	env, err := s.environmentFrom(r)
	if err != nil {
		return store.App{}, err
	}
	id, err := pathUUID(r, "appID")
	if err != nil {
		return store.App{}, err
	}
	return s.q.GetApp(r.Context(), store.GetAppParams{ID: id, EnvironmentID: env.ID})
}

func (s *Server) listSecrets(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListAppSecrets(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": rows}) // Names and versions only
}

type secretRequest struct {
	Value string `json:"value"`
}

func (s *Server) putSecret(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := chi.URLParam(r, "name")
	if err := render.ValidSecretName(name); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	var req secretRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Value == "" || len(req.Value) > maxSecretBytes {
		s.fail(w, r, badRequest("enter a value of up to 64 KB"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "secret.set", TargetType: "app", TargetID: app.ID.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: app.EnvironmentID})
		if err != nil {
			return err
		}
		sec, err := q.UpsertSecret(ctx, store.UpsertSecretParams{AppID: app.ID, Name: name, UpdatedBy: &by})
		if err != nil {
			return err
		}
		ref, err := s.secrets.Put(ctx, sec.ID, sec.CurrentVersion, []byte(req.Value))
		if err != nil {
			return err
		}
		if err := q.InsertSecretVersion(ctx, store.InsertSecretVersionParams{
			SecretID: sec.ID, Version: sec.CurrentVersion, Ciphertext: ref.Ciphertext, WrappedDek: ref.WrappedDEK, KekID: ref.KEKID,
		}); err != nil {
			return err
		}
		// The audit record names the secret and its version, never the value.
		ev.Changes = map[string]any{"secret": name, "version": sec.CurrentVersion}
		return bumpRevision(ctx, q, locked, by)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteSecret takes a secret out of the app's next deploy. What already runs, and any
// revision it could be rolled back to, keeps the value until then.
func (s *Server) deleteSecret(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := chi.URLParam(r, "name")
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "secret.delete", TargetType: "app", TargetID: app.ID.String(), Changes: map[string]any{"secret": name}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: app.EnvironmentID})
		if err != nil {
			return err
		}
		n, err := q.DeleteSecret(ctx, store.DeleteSecretParams{AppID: app.ID, Name: name})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		return bumpRevision(ctx, q, locked, by)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// bumpRevision records a secret change as a new revision, so it goes live through the
// same deploy step as everything else.
func bumpRevision(ctx context.Context, q *store.Queries, app store.App, by uuid.UUID) error {
	spec, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: app.ID, Number: app.LatestRevision})
	if err != nil {
		return err
	}
	return newRevision(ctx, q, app.ID, app.LatestRevision+1, spec, by)
}

type layoutRequest struct {
	Positions map[string]struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	} `json:"positions"`
}

func (s *Server) saveLayout(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req layoutRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	raw, err := json.Marshal(req.Positions)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "canvas.layout_update", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SaveCanvasLayout(ctx, store.SaveCanvasLayoutParams{EnvironmentID: env.ID, Positions: raw})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeEmptyBundle queues a final bundle for an Environment that is being deleted.
func (s *Server) storeEmptyBundle(ctx context.Context, q *store.Queries, env store.Environment) error {
	revision, err := q.NextBundleRevision(ctx, store.NextBundleRevisionParams{ClusterID: env.ClusterID, Scope: env.ID.String()})
	if err != nil {
		return err
	}
	payload, err := render.EmptyBundle(env.ID.String(), env.ClusterID.String(), revision)
	if err != nil {
		return err
	}
	_, err = s.storeBundle(ctx, q, env.ClusterID, payload)
	return err
}

// checkRouteCollisions makes sure no other app, in any project, serves the same host and
// path on the cluster, in its latest settings or in what is running. A domain can be on
// several clusters, and a hostname under it belongs to one of them: whichever claimed
// it first.
func checkRouteCollisions(ctx context.Context, q *store.Queries, clusterID, appID uuid.UUID, routes []render.Route) error {
	if len(routes) == 0 {
		return nil
	}
	var names []string
	for _, r := range routes {
		if d := baseDomain(r.Host); !slices.Contains(names, d) {
			names = append(names, d)
		}
	}
	clusters, err := q.ClustersServing(ctx, names)
	if err != nil {
		return err
	}
	if !slices.Contains(clusters, clusterID) {
		clusters = append(clusters, clusterID)
	}
	others, err := q.ClusterRouteSpecs(ctx, store.ClusterRouteSpecsParams{ClusterIds: clusters, AppID: appID})
	if err != nil {
		return err
	}
	taken := map[string]store.ClusterRouteSpecsRow{}
	elsewhere := map[string]store.ClusterRouteSpecsRow{} // Hosts in use on another cluster
	for _, o := range others {
		var spec render.AppSpec
		if err := json.Unmarshal(o.Spec, &spec); err != nil {
			return err
		}
		spec.Normalize()
		for _, r := range spec.ClaimedRoutes() {
			if o.ClusterID == clusterID {
				taken[r.Key()] = o
			} else {
				elsewhere[r.Host] = o
			}
		}
	}
	for _, r := range routes {
		if o, ok := taken[r.Key()]; ok {
			return conflict(fmt.Sprintf("%s is already used by %s in %s (%s)", r.URL(), o.AppName, o.ProjectName, o.EnvironmentName))
		}
		if o, ok := elsewhere[r.Host]; ok {
			return conflict(fmt.Sprintf("%s is already used on the %s cluster, by %s in %s (%s). A hostname is served by one cluster", r.Host, o.ClusterName, o.AppName, o.ProjectName, o.EnvironmentName))
		}
	}
	return nil
}

// normalizedSpec returns a stored spec in its current shape, so clients never see the
// older one. Delivery settings are shown on their own, not as part of it.
func normalizedSpec(raw []byte) json.RawMessage {
	var spec render.AppSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return raw
	}
	spec.Normalize()
	spec.Delivery = nil
	out, err := json.Marshal(spec)
	if err != nil {
		return raw
	}
	return out
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
