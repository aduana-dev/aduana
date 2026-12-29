package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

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
	if err := s.noteBaseRollback(ctx, q, app, app.LatestRevision); err != nil {
		return store.Bundle{}, err
	}
	if err := prepareRollout(ctx, q, app, app.LatestRevision); err != nil {
		return store.Bundle{}, err
	}
	if _, err := moveTo(ctx, q, app, app.LatestRevision, by); err != nil {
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
	return s.shipPending(ctx, q, env, by, ev, message, nil)
}

// shipPending is shipEnvironment for some of the pending changes: with only, the other apps
// stay as they are, and what they have pending stays pending. When the gate holds the deploy
// for a scan, the first builds have started, and the error lists the apps left to ship.
func (s *Server) shipPending(ctx context.Context, q *store.Queries, env store.Environment, by *uuid.UUID, ev *audit.Event, message string, only map[uuid.UUID]int32) (store.Bundle, shipped, error) {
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
		if _, wanted := only[a.ID]; only != nil && !wanted {
			if a.DeployedRevision == nil {
				continue
			}
			a.LatestRevision = *a.DeployedRevision
		}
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
	if g, waits := waitsForScan(err); waits {
		g.waiting = changedApps(apps)
	}
	if err != nil {
		return none, out, err
	}
	names := []string{}
	for _, a := range apps {
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			if err := s.noteBaseRollback(ctx, q, a, a.LatestRevision); err != nil {
				return none, out, err
			}
			if err := prepareRollout(ctx, q, a, a.LatestRevision); err != nil {
				return none, out, err
			}
			rebuild, err := moveTo(ctx, q, a, a.LatestRevision, by)
			if err != nil {
				return none, out, err
			}
			if rebuild {
				out.Building = append(out.Building, a.Name)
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
	// Status is deploying, requested when approval is needed, or scanning when the deploy
	// waits for the scan of an image and then goes out, or is requested, by itself.
	Status string `json:"status"`
	shipped
	Scanning []string `json:"scanning,omitempty"` // The apps whose images are being scanned
}

// hold makes a deploy the gate stopped for a scan wait for it. It returns err when the gate
// stopped it for good, or something else did.
func (res *deployResult) hold(ctx context.Context, q *store.Queries, env store.Environment, h heldRequest, ev *audit.Event, err error) error {
	g, waits := waitsForScan(err)
	if !waits {
		return err
	}
	if h.apps == nil {
		h.apps = g.waiting
	}
	if err := holdDeploy(ctx, q, env, h); err != nil {
		return err
	}
	res.Status, res.Scanning = deployScanning, g.names
	ev.Action = "deploy.hold"
	note(ev, "apps", appNames(h.apps))
	note(ev, "scanning", g.names)
	return nil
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
				return result.hold(ctx, q, locked, heldRequest{only: &app.ID, apps: []store.App{app}, by: &by}, ev, err)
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
		if err != nil { // The gate is checked before anything is written, so nothing is half done
			return result.hold(ctx, q, locked, heldRequest{only: &app.ID, apps: []store.App{app}, by: &by}, ev, err)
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
				return result.hold(ctx, q, locked, heldRequest{apps: changedApps(apps), message: req.Message, by: &by}, ev, err)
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
		if err != nil {
			return result.hold(ctx, q, locked, heldRequest{message: req.Message, by: &by}, ev, err)
		}
		return nil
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
	writeJSON(w, http.StatusOK, map[string]any{"requests": rows, "requested": requested, "requireApproval": env.RequireApproval, "allowSelfApproval": env.AllowSelfApproval, "approveBaseUpdates": env.ApproveBaseUpdates})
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
		if req.BuildID != nil {
			var bundle store.Bundle
			ok, err := s.approveRebase(ctx, q, locked, req, &bundle)
			if err != nil {
				return err
			}
			if !ok {
				stale = true
				ev.Outcome = audit.OutcomeFailed
				return q.DecideDeployRequest(ctx, store.DecideDeployRequestParams{ID: id, Status: "stale", DecidedBy: &by})
			}
			if err := q.SetBundleApprover(ctx, store.SetBundleApproverParams{BundleID: bundle.ID, ApprovedBy: &by}); err != nil {
				return err
			}
			return q.DecideDeployRequest(ctx, store.DecideDeployRequestParams{ID: id, Status: "approved", DecidedBy: &by})
		}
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
	if g, waits := waitsForScan(err); waits {
		// Its images were scanned before it was requested, so one of their tags moved since.
		g.apiError.Message = fmt.Sprintf("%s has a newer image under the same tag, which is being scanned. Approve again once that finishes, usually within a few minutes.", strings.Join(g.names, ", "))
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
		if req.BuildID != nil {
			b, err := q.GetBuildByID(ctx, *req.BuildID)
			if err != nil {
				return err
			}
			if err := skipUpdate(ctx, q, b, skipRejected); err != nil {
				return err
			}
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
	// ApproveBaseUpdates makes base image updates wait for approval too. Omitted keeps it.
	ApproveBaseUpdates *bool `json:"approveBaseUpdates,omitempty"`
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
	base := env.ApproveBaseUpdates
	if req.ApproveBaseUpdates != nil {
		base = *req.ApproveBaseUpdates
	}
	ev := audit.Event{Action: "environment.approval_update", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"requireApproval": req.RequireApproval, "allowSelfApproval": req.AllowSelfApproval, "approveBaseUpdates": base}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.SetEnvironmentApproval(ctx, store.SetEnvironmentApprovalParams{ID: env.ID, RequireApproval: req.RequireApproval, AllowSelfApproval: req.AllowSelfApproval, ApproveBaseUpdates: base})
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
		target, err := loadRevision(ctx, q, id, req.Revision)
		if err != nil {
			return err
		}
		if err := checkSecretsKept(ctx, q, req.Revision, target); err != nil {
			return err
		}
		kept, err := keptSettings(ctx, q, app, req.Revision)
		if err != nil {
			return err
		}
		number := app.LatestRevision + 1
		if err := q.CopyRevision(ctx, store.CopyRevisionParams{NewNumber: number, CreatedBy: &by, AppID: id, FromNumber: req.Revision, Kept: kept}); err != nil {
			return err
		}
		if err := q.SetLatestRevision(ctx, store.SetLatestRevisionParams{ID: id, LatestRevision: number}); err != nil {
			return err
		}
		app.LatestRevision = number
		// Secrets deleted since are part of the app again, so its next change keeps them.
		for _, pin := range target.secrets {
			if _, err := reviveSecret(ctx, q, id, pin, by); err != nil {
				return err
			}
		}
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

// checkSecretsKept refuses a rollback to a revision whose secrets are gone, which would
// start the app without them. Only secrets deleted before aduana kept their values are.
func checkSecretsKept(ctx context.Context, q *store.Queries, revision int32, target revisionState) error {
	var gone []string
	for name, pin := range target.secrets {
		id, err := uuid.Parse(pin.ID)
		if err != nil {
			return err
		}
		_, err = q.GetSecretVersion(ctx, store.GetSecretVersionParams{SecretID: id, Version: pin.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			gone = append(gone, name)
		} else if err != nil {
			return err
		}
	}
	if len(gone) == 0 {
		return nil
	}
	slices.Sort(gone)
	return conflict(fmt.Sprintf("can't roll back to revision %d: it uses secrets that were deleted and whose values are gone (%s). Set them again on the app, change its settings to what you need, and deploy", revision, strings.Join(gone, ", ")))
}

// keptSettings are what a rollback to revision leaves as it is, as a spec fragment. The
// volume, since rolling back must neither drop its data nor shrink its claims. And the
// delivery settings: going back to older code mustn't change what the app follows or builds.
func keptSettings(ctx context.Context, q *store.Queries, app store.App, revision int32) ([]byte, error) {
	from := revision
	if app.DeployedRevision != nil {
		from = *app.DeployedRevision
	}
	spec, err := latestSpec(ctx, q, app.ID, from)
	if err != nil {
		return nil, err
	}
	kept := map[string]any{}
	if app.DeployedRevision != nil && spec.Delivery != nil {
		kept["delivery"] = spec.Delivery
	}
	if spec.Volume == nil {
		return json.Marshal(kept)
	}
	target, err := latestSpec(ctx, q, app.ID, revision)
	if err != nil {
		return nil, err
	}
	if !target.Deploy.IsStateful() {
		return nil, conflict(fmt.Sprintf("revision %d ran without a volume, as stateless. Rolling back to it would lose the volume's data", revision))
	}
	kept["volume"] = spec.Volume
	return json.Marshal(kept)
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
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	cluster, err := s.q.GetCluster(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	manifest, err := s.installManifest("", cluster.ID, cluster.Name)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"manifest": manifest})
}
