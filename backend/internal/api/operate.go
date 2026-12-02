package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

const maxCustomDomains = 50 // A Gateway allows 64 listeners, and base domains need some.

// appFingerprint describes exactly what one app's deploy would ship.
// errPlanChanged refuses a deploy whose changes differ from the plan the caller confirmed.
// MCP clients show people the plan first and send its fingerprint with the deploy.
var errPlanChanged = &apiError{http.StatusConflict, "plan_changed", "The changes are no longer the ones in the plan you confirmed. Review the new plan and confirm again."}

func appFingerprint(app store.App) string {
	return fmt.Sprintf("app:%s:%d", app.ID, app.LatestRevision)
}

// environmentFingerprint describes what a deploy of the whole Environment would ship.
func environmentFingerprint(ctx context.Context, q *store.Queries, envID uuid.UUID) (string, string, error) {
	apps, err := q.EnvironmentAppsForUpdate(ctx, envID)
	if err != nil {
		return "", "", err
	}
	return fingerprintOf(ctx, q, envID, apps)
}

func fingerprintOf(ctx context.Context, q *store.Queries, envID uuid.UUID, apps []store.App) (string, string, error) {
	parts, summary := []string{}, []string{}
	for _, a := range apps {
		parts = append(parts, appFingerprint(a))
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			summary = append(summary, a.Name)
		}
	}
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return "", "", err
	}
	egress, err := pendingDefaultEgress(ctx, q, env)
	if err != nil {
		return "", "", err
	}
	if egress != nil {
		ids := make([]string, len(egress.IDs))
		for i, id := range egress.IDs {
			ids[i] = id.String()
		}
		sort.Strings(ids)
		parts = append(parts, "egress:"+strings.Join(ids, ","))
		summary = append(summary, "default egress")
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:]), "Deploy " + strings.Join(summary, ", "), nil
}

// shipApp deploys one app's latest revision. Callers hold the Environment lock.
func (s *Server) shipApp(ctx context.Context, q *store.Queries, env store.Environment, app store.App, by *uuid.UUID, message string) (store.Bundle, error) {
	return s.shipAppAs(ctx, q, env, app, by, message, runOpts{kind: kindDeploy})
}

// shipAppAs is shipApp for a deploy of a given kind, such as a rollback or a build's deploy.
func (s *Server) shipAppAs(ctx context.Context, q *store.Queries, env store.Environment, app store.App, by *uuid.UUID, message string, opts runOpts) (store.Bundle, error) {
	// The registry allowlist holds for rollbacks too: an image whose registry left the list
	// doesn't come back that way.
	if err := s.allowDeploy(ctx, q, []store.App{app}); err != nil {
		return store.Bundle{}, err
	}
	// A rollback is the way out of a bad deploy, so the security gate lets it through.
	gate := ""
	if opts.kind != kindRollback {
		checked, err := s.gateDeploy(ctx, q, env, []store.App{app})
		if err != nil {
			return store.Bundle{}, err
		}
		gate = checked[app.ID]
	}
	if err := prepareRollout(ctx, q, app, app.LatestRevision); err != nil {
		return store.Bundle{}, err
	}
	if err := q.SetDeployedRevision(ctx, store.SetDeployedRevisionParams{ID: app.ID, DeployedRevision: &app.LatestRevision}); err != nil {
		return store.Bundle{}, err
	}
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return store.Bundle{}, err
	}
	prev, err := previousPayload(ctx, q, env)
	if err != nil {
		return store.Bundle{}, err
	}
	bundle, err := s.buildEnvironmentBundle(ctx, q, env, project)
	if err != nil {
		return bundle, err
	}
	dep, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{AppID: app.ID, AppRevision: app.LatestRevision, BundleID: bundle.ID, TriggeredBy: by, Message: message})
	if err != nil {
		return bundle, err
	}
	if gate != "" {
		if err := q.SetDeploymentGate(ctx, store.SetDeploymentGateParams{ID: dep.ID, Gate: gate}); err != nil {
			return bundle, err
		}
	}
	if err := markInPlace(ctx, q, dep, prev, bundle.Payload); err != nil {
		return bundle, err
	}
	return bundle, trackDeployment(ctx, q, dep, opts)
}

// shipped says what a deploy applied: apps rolling out now, and new repo apps whose first
// build started. Those deploy themselves when the build succeeds.
type shipped struct {
	Deploying []string `json:"deploying"`
	Building  []string `json:"building"`
}

// shipEnvironment applies every pending change as one bundle. The bundle is empty when the
// only change was starting first builds.
func (s *Server) shipEnvironment(ctx context.Context, q *store.Queries, env store.Environment, by *uuid.UUID, ev *audit.Event, message string) (store.Bundle, shipped, error) {
	var none store.Bundle
	out := shipped{Deploying: []string{}, Building: []string{}}
	apps, err := q.EnvironmentAppsForUpdate(ctx, env.ID)
	if err != nil {
		return none, out, err
	}
	// A repo app has no image until its first build. Deploying it starts that build, and the
	// app deploys itself once it succeeds. One that doesn't follow its branch already has
	// its image, so it deploys like any other app.
	linked, err := q.EnvironmentFollowingRepoApps(ctx, env.ID)
	if err != nil {
		return none, out, err
	}
	waiting := map[uuid.UUID]bool{}
	for _, id := range linked {
		waiting[id] = true
	}
	ready := apps[:0:0]
	var unbuilt []store.App
	for _, a := range apps {
		if a.DeployedRevision != nil || !waiting[a.ID] {
			ready = append(ready, a)
			continue
		}
		needs, err := q.NeedsFirstBuild(ctx, a.ID)
		if err != nil {
			return none, out, err
		}
		if needs {
			unbuilt = append(unbuilt, a)
		}
	}
	apps = ready
	// Apps whose running configuration changes.
	changed := map[uuid.UUID]bool{}
	for _, a := range apps {
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			changed[a.ID] = true
		}
	}
	// A change to the admin's default destinations redeploys the apps it reaches.
	egress, err := pendingDefaultEgress(ctx, q, env)
	if err != nil {
		return none, out, err
	}
	if len(changed) == 0 && egress == nil && len(unbuilt) == 0 {
		return none, out, conflict("there's nothing to deploy")
	}
	for _, a := range unbuilt {
		if err := s.startFirstBuild(ctx, q, a, by); err != nil {
			return none, out, err
		}
		out.Building = append(out.Building, a.Name)
	}
	if len(out.Building) > 0 {
		changes := map[string]any{"building": out.Building}
		if message != "" {
			changes["message"] = message
		}
		ev.Changes = changes
		if err := notifyAgent(ctx, q, agentEvent{Env: env.ID}); err != nil {
			return none, out, err
		}
	}
	if len(changed) == 0 && egress == nil {
		return none, out, nil
	}
	if err := s.allowDeploy(ctx, q, changedApps(apps)); err != nil {
		return none, out, err
	}
	gates, err := s.gateDeploy(ctx, q, env, apps)
	if err != nil {
		return none, out, err
	}
	names := []string{}
	for _, a := range apps {
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			if err := prepareRollout(ctx, q, a, a.LatestRevision); err != nil {
				return none, out, err
			}
			if err := q.SetDeployedRevision(ctx, store.SetDeployedRevisionParams{ID: a.ID, DeployedRevision: &a.LatestRevision}); err != nil {
				return none, out, err
			}
		}
		if changed[a.ID] {
			names = append(names, a.Name)
		}
	}
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return none, out, err
	}
	prev, err := previousPayload(ctx, q, env)
	if err != nil {
		return none, out, err
	}
	bundle, err := s.buildEnvironmentBundle(ctx, q, env, project)
	if err != nil {
		return none, out, err
	}
	for _, a := range apps {
		if changed[a.ID] {
			dep, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{
				AppID: a.ID, AppRevision: a.LatestRevision, BundleID: bundle.ID, TriggeredBy: by, Message: message,
			})
			if err != nil {
				return none, out, err
			}
			if err := q.SetDeploymentGate(ctx, store.SetDeploymentGateParams{ID: dep.ID, Gate: gates[a.ID]}); err != nil {
				return none, out, err
			}
			if err := markInPlace(ctx, q, dep, prev, bundle.Payload); err != nil {
				return none, out, err
			}
			if err := trackDeployment(ctx, q, dep, runOpts{kind: kindDeploy}); err != nil {
				return none, out, err
			}
		}
	}
	if egress != nil {
		for _, a := range apps {
			if _, ok := egress.Apps[a.ID]; !ok || changed[a.ID] || a.DeployedRevision == nil {
				continue
			}
			msg := message
			if msg == "" {
				msg = "Default egress update"
			}
			dep, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{
				AppID: a.ID, AppRevision: *a.DeployedRevision, BundleID: bundle.ID, TriggeredBy: by, Message: msg,
			})
			if err != nil {
				return none, out, err
			}
			if err := markInPlace(ctx, q, dep, prev, bundle.Payload); err != nil {
				return none, out, err
			}
			names = append(names, a.Name)
		}
	}
	out.Deploying = names
	changes := map[string]any{"apps": names, "bundleRevision": bundle.Revision}
	if len(out.Building) > 0 {
		changes["building"] = out.Building
	}
	if egress != nil {
		changes["defaultEgress"] = egress.To
	}
	if message != "" {
		changes["message"] = message
	}
	ev.Changes = changes
	return bundle, out, nil
}

func requestApp(ctx context.Context, q *store.Queries, env store.Environment, app store.App, summary string, by *uuid.UUID) error {
	id := app.ID
	if _, err := q.CreateDeployRequest(ctx, store.CreateDeployRequestParams{
		EnvironmentID: env.ID, AppID: &id, Fingerprint: appFingerprint(app), Summary: summary, RequestedBy: by,
	}); err != nil {
		return err
	}
	return notifyAgent(ctx, q, agentEvent{Env: env.ID})
}

type deployResult struct {
	Status string `json:"status"` // deploying, or requested when approval is needed
	shipped
}

// newRepoApp tells whether deploying an app starts its first build: it never ran, and no
// build was started yet or the last one failed.
func newRepoApp(ctx context.Context, q *store.Queries, app store.App) (bool, error) {
	if app.DeployedRevision != nil {
		return false, nil
	}
	if _, err := q.GetRepoLink(ctx, app.ID); errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return q.NeedsFirstBuild(ctx, app.ID)
}

func (s *Server) deployApp(w http.ResponseWriter, r *http.Request) {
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
	// An optional plan fingerprint: the deploy goes ahead only if the app still has exactly
	// the changes that plan showed.
	var req struct {
		Fingerprint string `json:"fingerprint"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	result := deployResult{Status: "deploying", shipped: shipped{Deploying: []string{}, Building: []string{}}}
	ev := audit.Event{Action: "app.deploy", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		// Locking the Environment gives its bundles one strict order.
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if req.Fingerprint != "" && req.Fingerprint != appFingerprint(app) {
			return errPlanChanged
		}
		unbuilt, err := newRepoApp(ctx, q, app)
		if err != nil {
			return err
		}
		if !unbuilt && app.DeployedRevision == nil {
			if _, err := q.GetRepoLink(ctx, id); err == nil {
				return conflict("this app deploys itself once its build succeeds")
			}
		}
		if locked.RequireApproval {
			// The registry allowlist and the security gate are checked now too, so nobody is
			// asked to approve an image they would refuse.
			if err := s.allowDeploy(ctx, q, []store.App{app}); err != nil {
				return err
			}
			if _, err := s.gateDeploy(ctx, q, locked, []store.App{app}); err != nil {
				return err
			}
			result.Status = "requested"
			ev.Action = "deploy.request"
			ev.Changes = map[string]any{"app": app.Name, "appRevision": app.LatestRevision}
			return requestApp(ctx, q, locked, app, fmt.Sprintf("Deploy %s", app.Name), &by)
		}
		if unbuilt {
			result.Building = append(result.Building, app.Name)
			ev.Changes = map[string]any{"app": app.Name, "building": true}
			if err := s.startFirstBuild(ctx, q, app, &by); err != nil {
				return err
			}
			return notifyAgent(ctx, q, agentEvent{Env: env.ID})
		}
		bundle, err := s.shipApp(ctx, q, locked, app, &by, "")
		if err != nil {
			return err
		}
		result.Deploying = append(result.Deploying, app.Name)
		ev.Changes = map[string]any{"app": app.Name, "appRevision": app.LatestRevision, "bundleRevision": bundle.Revision}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

func (s *Server) deployEnvironment(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req struct {
		Message     string `json:"message"`
		Fingerprint string `json:"fingerprint"` // Optional: deploy only if the changes still match this plan
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	req.Message = strings.TrimSpace(req.Message)
	if len(req.Message) > 500 {
		s.fail(w, r, badRequest("keep the message under 500 characters"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	result := deployResult{Status: "deploying", shipped: shipped{Deploying: []string{}, Building: []string{}}}
	ev := audit.Event{Action: "environment.deploy", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		if req.Fingerprint != "" {
			current, _, err := environmentFingerprint(ctx, q, env.ID)
			if err != nil {
				return err
			}
			if current != req.Fingerprint {
				return errPlanChanged
			}
		}
		if locked.RequireApproval {
			fingerprint, summary, err := environmentFingerprint(ctx, q, env.ID)
			if err != nil {
				return err
			}
			waiting, err := q.HasPendingEnvironmentRequest(ctx, store.HasPendingEnvironmentRequestParams{EnvironmentID: env.ID, Fingerprint: fingerprint})
			if err != nil {
				return err
			}
			if waiting {
				return conflict("these changes are already waiting for approval")
			}
			apps, err := q.EnvironmentAppsForUpdate(ctx, env.ID)
			if err != nil {
				return err
			}
			if err := s.allowDeploy(ctx, q, changedApps(apps)); err != nil {
				return err
			}
			if _, err := s.gateDeploy(ctx, q, locked, apps); err != nil {
				return err
			}
			result.Status = "requested"
			ev.Action = "deploy.request"
			ev.Changes = map[string]any{"summary": summary}
			if _, err := q.CreateDeployRequest(ctx, store.CreateDeployRequestParams{
				EnvironmentID: env.ID, Fingerprint: fingerprint, Summary: summary, RequestedBy: &by, Message: req.Message,
			}); err != nil {
				return err
			}
			return notifyAgent(ctx, q, agentEvent{Env: env.ID})
		}
		_, result.shipped, err = s.shipEnvironment(ctx, q, locked, &by, ev, req.Message)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

func (s *Server) listDeployRequests(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	rows, err := s.q.ListDeployRequests(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// requested tells whether the changes as they are now already wait for approval, so
	// the UI doesn't offer to request them again.
	requested := false
	if len(rows) > 0 {
		apps, err := s.q.EnvironmentApps(ctx, env.ID)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		fingerprint, _, err := fingerprintOf(ctx, s.q, env.ID, apps)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if requested, err = s.q.HasPendingEnvironmentRequest(ctx, store.HasPendingEnvironmentRequestParams{EnvironmentID: env.ID, Fingerprint: fingerprint}); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": rows, "requested": requested, "requireApproval": env.RequireApproval, "allowSelfApproval": env.AllowSelfApproval})
}

var errStaleRequest = conflict("this changed after it was requested. Ask for a new deploy")

func (s *Server) approveDeploy(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "requestID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	stale := false
	ev := audit.Event{Action: "deploy.approve", TargetType: "deploy_request", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		req, err := q.GetDeployRequest(ctx, store.GetDeployRequestParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if req.Status != "pending" {
			return conflict("this request was already decided")
		}
		if req.RequestedBy != nil && *req.RequestedBy == by && !locked.AllowSelfApproval {
			return &apiError{http.StatusForbidden, "self_approval", "someone else must approve your own request"}
		}
		ev.Changes = map[string]any{"summary": req.Summary, "requestedBy": req.RequestedBy}
		var current string
		var app store.App
		if req.AppID != nil {
			app, err = q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: *req.AppID, EnvironmentID: env.ID})
			if err != nil {
				return err
			}
			current = appFingerprint(app)
		} else if current, _, err = environmentFingerprint(ctx, q, env.ID); err != nil {
			return err
		}
		if current != req.Fingerprint {
			stale = true
			ev.Outcome = audit.OutcomeFailed
			return q.DecideDeployRequest(ctx, store.DecideDeployRequestParams{ID: id, Status: "stale", DecidedBy: &by})
		}
		var bundle store.Bundle
		if req.AppID != nil {
			unbuilt, err := newRepoApp(ctx, q, app)
			if err != nil {
				return err
			}
			if unbuilt {
				err = s.startFirstBuild(ctx, q, app, req.RequestedBy)
			} else {
				bundle, err = s.shipApp(ctx, q, locked, app, req.RequestedBy, req.Message)
			}
			if err != nil {
				return err
			}
		} else if bundle, _, err = s.shipEnvironment(ctx, q, locked, req.RequestedBy, &audit.Event{}, req.Message); err != nil {
			return err
		}
		// Approving only first builds sends no bundle; each app deploys once built.
		if bundle.ID == uuid.Nil {
			if err := notifyAgent(ctx, q, agentEvent{Env: env.ID}); err != nil {
				return err
			}
			return q.DecideDeployRequest(ctx, store.DecideDeployRequestParams{ID: id, Status: "approved", DecidedBy: &by})
		}
		if err := q.SetBundleApprover(ctx, store.SetBundleApproverParams{BundleID: bundle.ID, ApprovedBy: &by}); err != nil {
			return err
		}
		return q.DecideDeployRequest(ctx, store.DecideDeployRequestParams{ID: id, Status: "approved", DecidedBy: &by})
	})
	if err == nil && stale {
		err = errStaleRequest
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) rejectDeploy(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "requestID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "deploy.reject", TargetType: "deploy_request", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		req, err := q.GetDeployRequest(ctx, store.GetDeployRequestParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if req.Status != "pending" {
			return conflict("this request was already decided")
		}
		if err := q.DecideDeployRequest(ctx, store.DecideDeployRequestParams{ID: id, Status: "rejected", DecidedBy: &by}); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type approvalSettings struct {
	RequireApproval   bool `json:"requireApproval"`
	AllowSelfApproval bool `json:"allowSelfApproval"`
}

func (s *Server) setApproval(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req approvalSettings
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "environment.approval_update", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"requireApproval": req.RequireApproval, "allowSelfApproval": req.AllowSelfApproval}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SetEnvironmentApproval(ctx, store.SetEnvironmentApprovalParams{ID: env.ID, RequireApproval: req.RequireApproval, AllowSelfApproval: req.AllowSelfApproval})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type rollbackRequest struct {
	Revision int32 `json:"revision"`
	// Fingerprint is optional: the rollback goes ahead only if the app's latest revision is
	// still the one the confirmed plan was made from.
	Fingerprint string `json:"fingerprint,omitempty"`
}

// rollback makes an old revision the newest one. History only ever grows, so a rollback
// is itself a revision, with the same image digest and secret versions as the original.
func (s *Server) rollback(w http.ResponseWriter, r *http.Request) {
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
	var req rollbackRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	result := deployResult{Status: "deploying"}
	ev := audit.Event{Action: "app.rollback", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if req.Fingerprint != "" && req.Fingerprint != appFingerprint(app) {
			return errPlanChanged
		}
		if _, err := q.GetRevision(ctx, store.GetRevisionParams{AppID: id, Number: req.Revision}); err != nil {
			return badRequest("that revision doesn't exist")
		}
		volume, err := keptVolume(ctx, q, app, req.Revision)
		if err != nil {
			return err
		}
		number := app.LatestRevision + 1
		if err := q.CopyRevision(ctx, store.CopyRevisionParams{NewNumber: number, CreatedBy: &by, AppID: id, FromNumber: req.Revision, Volume: volume}); err != nil {
			return err
		}
		if err := q.SetLatestRevision(ctx, store.SetLatestRevisionParams{ID: id, LatestRevision: number}); err != nil {
			return err
		}
		app.LatestRevision = number
		ev.Changes = map[string]any{"app": app.Name, "toRevision": req.Revision, "newRevision": number}
		if locked.RequireApproval {
			if err := s.allowDeploy(ctx, q, []store.App{app}); err != nil {
				return err
			}
			result.Status = "requested"
			return requestApp(ctx, q, locked, app, fmt.Sprintf("Roll %s back to revision %d", app.Name, req.Revision), &by)
		}
		_, err = s.shipAppAs(ctx, q, locked, app, &by, "", runOpts{kind: kindRollback})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
}

// keptVolume is the volume a rollback to revision keeps, as a spec fragment: the one that
// runs now, since rolling back must neither drop a volume's data nor shrink its claims.
func keptVolume(ctx context.Context, q *store.Queries, app store.App, revision int32) ([]byte, error) {
	from := revision
	if app.DeployedRevision != nil {
		from = *app.DeployedRevision
	}
	spec, err := latestSpec(ctx, q, app.ID, from)
	if err != nil {
		return nil, err
	}
	if spec.Volume == nil {
		return []byte("{}"), nil
	}
	target, err := latestSpec(ctx, q, app.ID, revision)
	if err != nil {
		return nil, err
	}
	if !target.Deploy.IsStateful() {
		return nil, conflict(fmt.Sprintf("revision %d ran without a volume, as stateless. Rolling back to it would lose the volume's data", revision))
	}
	return json.Marshal(map[string]any{"volume": spec.Volume})
}

type domainView struct {
	store.CustomDomain
	Verified bool `json:"verified"`
}

func (s *Server) listDomains(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListAppDomains(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]domainView, len(rows))
	for i, d := range rows {
		out[i] = domainView{d, d.VerifiedAt != nil}
	}
	writeJSON(w, http.StatusOK, map[string]any{"domains": out})
}

type customDomainRequest struct {
	Host string `json:"host"`
}

func (s *Server) addDomain(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req customDomainRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	host := strings.ToLower(strings.TrimSpace(req.Host))
	if err := render.ValidDomain(host); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	ctx := r.Context()
	env, err := s.q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var d store.CustomDomain
	ev := audit.Event{Action: "domain.add", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID, Changes: map[string]any{"host": host}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		rev, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: app.ID, Number: app.LatestRevision})
		if err != nil {
			return err
		}
		var spec render.AppSpec
		if err := json.Unmarshal(rev, &spec); err != nil {
			return err
		}
		if len(spec.Routes) == 0 {
			return badRequest("give this app a public address first, so a custom domain has something to point at")
		}
		bases, err := q.ListClusterDomains(ctx, env.ClusterID)
		if err != nil {
			return err
		}
		for _, b := range bases {
			if host == b.Domain || strings.HasSuffix(host, "."+b.Domain) {
				return badRequest("that's under a base domain. Add it as an address instead")
			}
		}
		n, err := q.CountClusterDomains(ctx, env.ClusterID)
		if err != nil {
			return err
		}
		if n >= maxCustomDomains {
			return conflict("this cluster has reached its limit of custom domains")
		}
		d, err = q.CreateCustomDomain(ctx, store.CreateCustomDomainParams{AppID: app.ID, ClusterID: env.ClusterID, Host: host, Target: spec.Routes[0].Host})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, domainView{d, false})
}

func (s *Server) refreshDomainBundles(ctx context.Context, q *store.Queries, env store.Environment) error {
	cluster, err := q.GetClusterForUpdate(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	if err := s.buildClusterBundle(ctx, q, cluster); err != nil {
		return err
	}
	locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
	if err != nil {
		return err
	}
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}
	_, err = s.buildEnvironmentBundle(ctx, q, locked, project)
	return err
}

// verifyDomain checks the CNAME aduana asked for, which proves control of the name.
func (s *Server) verifyDomain(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "domainID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	env, err := s.q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ev := audit.Event{Action: "domain.verify", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		d, err := q.GetCustomDomain(ctx, store.GetCustomDomainParams{ID: id, AppID: app.ID})
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"host": d.Host}
		lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		got, err := s.lookupCNAME(lookupCtx, d.Host)
		if err != nil || !strings.EqualFold(strings.TrimSuffix(got, "."), d.Target) {
			return badRequest(fmt.Sprintf("%s doesn't point at %s yet. DNS changes can take a while", d.Host, d.Target))
		}
		if err := q.VerifyCustomDomain(ctx, id); err != nil {
			return err
		}
		return s.refreshDomainBundles(ctx, q, env)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteDomain(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "domainID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	env, err := s.q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ev := audit.Event{Action: "domain.delete", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		d, err := q.GetCustomDomain(ctx, store.GetCustomDomainParams{ID: id, AppID: app.ID})
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"host": d.Host}
		if err := q.DeleteCustomDomain(ctx, id); err != nil {
			return err
		}
		if d.VerifiedAt == nil {
			return nil
		}
		return s.refreshDomainBundles(ctx, q, env)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// appLogs streams an app's logs for as long as someone is watching. The read is audited,
// because logs can hold sensitive data.
func (s *Server) appLogs(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	env, err := s.q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.internal(w, r, errors.New("streaming is not supported"))
		return
	}
	if err := s.audit.Record(ctx, audit.Event{Action: "app.logs_view", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}); err != nil {
		s.internal(w, r, err)
		return
	}
	lines, err := s.watchLogs(ctx, env.ClusterID, app.ID)
	if errors.Is(err, errUnreachable) {
		writeError(w, http.StatusServiceUnavailable, "unreachable", errUnreachable.Error())
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	keepAlive := time.NewTicker(25 * time.Second)
	defer keepAlive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case l, ok := <-lines:
			if !ok {
				return
			}
			raw, err := json.Marshal(l)
			if err != nil {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", raw)
		case <-keepAlive.C:
			fmt.Fprint(w, ": keep-alive\n\n")
		}
		flusher.Flush()
	}
}

func (s *Server) upgradeManifest(w http.ResponseWriter, r *http.Request) {
	if _, err := pathUUID(r, "clusterID"); err != nil {
		s.fail(w, r, err)
		return
	}
	manifest, err := s.installManifest("")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"manifest": manifest})
}
