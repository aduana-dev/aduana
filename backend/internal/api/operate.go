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

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

const maxCustomDomains = 50 // A Gateway allows 64 listeners, and base domains need some.

// appFingerprint describes exactly what one app's deploy would ship.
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
	bundle, err := s.buildEnvironmentBundle(ctx, q, env, project)
	if err != nil {
		return bundle, err
	}
	_, err = q.CreateDeployment(ctx, store.CreateDeploymentParams{AppID: app.ID, AppRevision: app.LatestRevision, BundleID: bundle.ID, TriggeredBy: by, Message: message})
	return bundle, err
}

// shipEnvironment applies every pending change as one bundle.
func (s *Server) shipEnvironment(ctx context.Context, q *store.Queries, env store.Environment, by *uuid.UUID, ev *audit.Event, message string) (store.Bundle, error) {
	var none store.Bundle
	apps, err := q.EnvironmentAppsForUpdate(ctx, env.ID)
	if err != nil {
		return none, err
	}
	// A repo app deploys itself after its first build; until then it has no image.
	linked, err := q.EnvironmentRepoApps(ctx, env.ID)
	if err != nil {
		return none, err
	}
	waiting := map[uuid.UUID]bool{}
	for _, id := range linked {
		waiting[id] = true
	}
	ready := apps[:0:0]
	for _, a := range apps {
		if a.DeployedRevision != nil || !waiting[a.ID] {
			ready = append(ready, a)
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
		return none, err
	}
	if len(changed) == 0 && egress == nil {
		return none, conflict("there's nothing to deploy")
	}
	names := []string{}
	for _, a := range apps {
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			if err := prepareRollout(ctx, q, a, a.LatestRevision); err != nil {
				return none, err
			}
			if err := q.SetDeployedRevision(ctx, store.SetDeployedRevisionParams{ID: a.ID, DeployedRevision: &a.LatestRevision}); err != nil {
				return none, err
			}
		}
		if changed[a.ID] {
			names = append(names, a.Name)
		}
	}
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return none, err
	}
	bundle, err := s.buildEnvironmentBundle(ctx, q, env, project)
	if err != nil {
		return none, err
	}
	for _, a := range apps {
		if changed[a.ID] {
			if _, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{
				AppID: a.ID, AppRevision: a.LatestRevision, BundleID: bundle.ID, TriggeredBy: by, Message: message,
			}); err != nil {
				return none, err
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
			if _, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{
				AppID: a.ID, AppRevision: *a.DeployedRevision, BundleID: bundle.ID, TriggeredBy: by, Message: msg,
			}); err != nil {
				return none, err
			}
			names = append(names, a.Name)
		}
	}
	changes := map[string]any{"apps": names, "bundleRevision": bundle.Revision}
	if egress != nil {
		changes["defaultEgress"] = egress.To
	}
	if message != "" {
		changes["message"] = message
	}
	ev.Changes = changes
	return bundle, nil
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
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	result := deployResult{"deploying"}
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
		if _, err := q.GetRepoLink(ctx, id); err == nil && app.DeployedRevision == nil {
			return conflict("this app deploys itself after its first build")
		}
		if locked.RequireApproval {
			result.Status = "requested"
			ev.Action = "deploy.request"
			ev.Changes = map[string]any{"app": app.Name, "appRevision": app.LatestRevision}
			return requestApp(ctx, q, locked, app, fmt.Sprintf("Deploy %s", app.Name), &by)
		}
		bundle, err := s.shipApp(ctx, q, locked, app, &by, "")
		if err != nil {
			return err
		}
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
		Message string `json:"message"`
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
	result := deployResult{"deploying"}
	ev := audit.Event{Action: "environment.deploy", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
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
		_, err = s.shipEnvironment(ctx, q, locked, &by, ev, req.Message)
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
			bundle, err = s.shipApp(ctx, q, locked, app, req.RequestedBy, req.Message)
		} else {
			bundle, err = s.shipEnvironment(ctx, q, locked, req.RequestedBy, &audit.Event{}, req.Message)
		}
		if err != nil {
			return err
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
	result := deployResult{"deploying"}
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
		if _, err := q.GetRevision(ctx, store.GetRevisionParams{AppID: id, Number: req.Revision}); err != nil {
			return badRequest("that revision doesn't exist")
		}
		number := app.LatestRevision + 1
		if err := q.CopyRevision(ctx, store.CopyRevisionParams{NewNumber: number, CreatedBy: &by, AppID: id, FromNumber: req.Revision}); err != nil {
			return err
		}
		if err := q.SetLatestRevision(ctx, store.SetLatestRevisionParams{ID: id, LatestRevision: number}); err != nil {
			return err
		}
		app.LatestRevision = number
		ev.Changes = map[string]any{"app": app.Name, "toRevision": req.Revision, "newRevision": number}
		if locked.RequireApproval {
			result.Status = "requested"
			return requestApp(ctx, q, locked, app, fmt.Sprintf("Roll %s back to revision %d", app.Name, req.Revision), &by)
		}
		_, err = s.shipApp(ctx, q, locked, app, &by, "")
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, result)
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
	stream := uuid.NewString()
	chunks, cancel := s.hub.openLogs(stream)
	defer cancel()
	start := &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StreamLogs{StreamLogs: &agentv1.StreamLogs{StreamId: stream, AppId: app.ID.String(), TailLines: 200}}}
	if err := s.hub.send(ctx, env.ClusterID, start); err != nil {
		writeError(w, http.StatusServiceUnavailable, "unreachable", "this environment's cluster isn't connected right now")
		return
	}
	defer func() {
		stop := &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StopLogs{StopLogs: &agentv1.StopLogs{StreamId: stream}}}
		_ = s.hub.send(context.WithoutCancel(ctx), env.ClusterID, stop) // Gone already means stopped.
	}()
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
		case c := <-chunks:
			raw, err := json.Marshal(map[string]string{"instance": c.Instance, "text": c.Text, "time": c.Time})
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
