package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

// A deploy that brings in an image nobody scanned yet waits for the scan and then goes out
// by itself: whoever pressed Deploy has said what they want. What waits is exactly what they
// asked for, app by app and revision by revision. If any of those apps changes meanwhile, the
// deploy is cancelled rather than shipping something else.

const (
	heldWaiting   = "waiting"
	heldDeployed  = "deployed"
	heldRequested = "requested"
	heldBlocked   = "blocked"
	heldFailed    = "failed"
	heldCancelled = "cancelled"

	// deployScanning is a deploy's status while it waits for a scan.
	deployScanning = "scanning"
)

// waitsForScan tells whether a deploy was only stopped because an image is being scanned.
func waitsForScan(err error) (*gateAppError, bool) {
	var ge *gateAppError
	ok := errors.As(err, &ge) && ge.reason == "scanning"
	return ge, ok
}

// heldRequest is a deploy to hold.
type heldRequest struct {
	only      *uuid.UUID  // Set when just this app was deployed
	apps      []store.App // What it ships, at their latest revision
	message   string
	by        *uuid.UUID
	automatic bool
}

// holdDeploy records a deploy that waits for a scan. It replaces earlier ones of the same
// apps. Callers hold the Environment lock.
func holdDeploy(ctx context.Context, q *store.Queries, env store.Environment, h heldRequest) error {
	apps, ids := map[string]int32{}, []string{}
	for _, a := range h.apps {
		apps[a.ID.String()] = a.LatestRevision
		ids = append(ids, a.ID.String())
	}
	raw, err := json.Marshal(apps)
	if err != nil {
		return err
	}
	fingerprint, _, err := environmentFingerprint(ctx, q, env.ID)
	if err != nil {
		return err
	}
	if err := q.ReplaceHeldDeploys(ctx, store.ReplaceHeldDeploysParams{EnvironmentID: env.ID, AppIds: ids}); err != nil {
		return err
	}
	if _, err := q.CreateHeldDeploy(ctx, store.CreateHeldDeployParams{EnvironmentID: env.ID, AppID: h.only, Apps: raw, Fingerprint: fingerprint,
		Message: h.message, RequestedBy: h.by, Automatic: h.automatic}); err != nil {
		return err
	}
	return notifyAgent(ctx, q, agentEvent{Env: env.ID})
}

// heldApps are the apps a held deploy still ships, by ID, with their revisions. It reports
// false once any of them changed or is gone.
func heldApps(raw []byte, current []store.App) (map[uuid.UUID]int32, bool) {
	var want map[uuid.UUID]int32
	if err := json.Unmarshal(raw, &want); err != nil {
		return nil, false
	}
	found := 0
	for _, a := range current {
		number, ok := want[a.ID]
		if !ok {
			continue
		}
		found++
		if a.LatestRevision != number {
			return nil, false
		}
		if a.DeployedRevision != nil && *a.DeployedRevision == number {
			delete(want, a.ID) // Someone deployed it on its own
			found--
		}
	}
	return want, found == len(want) && found > 0
}

func appNames(apps []store.App) []string {
	out := make([]string, len(apps))
	for i, a := range apps {
		out[i] = a.Name
	}
	return out
}

// releaseHeldDeploys ships the held deploys whose scans are done, and ends the ones that
// can't go out.
func (s *Server) releaseHeldDeploys(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	rows, err := s.q.WaitingHeldDeploys(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "held deploys: listing", "error", err)
		}
		return
	}
	for _, r := range rows {
		err := s.releaseHeldDeploy(ctx, r.EnvironmentID, r.ID)
		if err == nil || errors.Is(err, audit.ErrNoChange) || ctx.Err() != nil {
			continue
		}
		// Shipping it failed and was rolled back. Trying again would fail the same way, so
		// whoever asked for it gets to see why and decide.
		slog.WarnContext(ctx, "held deploys: shipping", "deploy", r.ID, "environment", r.EnvironmentID, "error", err)
		reason := "Something went wrong. Deploy again to retry."
		var refused *apiError
		if errors.As(err, &refused) {
			reason = refused.Message
		}
		if err := s.endHeldDeploy(ctx, r.EnvironmentID, r.ID, heldFailed, reason); err != nil && !errors.Is(err, audit.ErrNoChange) {
			slog.ErrorContext(ctx, "held deploys: ending", "deploy", r.ID, "error", err)
		}
	}
}

func (s *Server) endHeldDeploy(ctx context.Context, envID, id uuid.UUID, status, reason string) error {
	ev := audit.Event{Action: "deploy.release", TargetType: "environment", TargetID: envID.String()}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		h, _, err := lockHeldDeploy(ctx, q, envID, id, ev)
		if err != nil {
			return err
		}
		return finishHeld(ctx, q, h, ev, status, reason)
	})
}

// lockHeldDeploy locks the environment and then the deploy, in the order deploys do. It
// returns audit.ErrNoChange when the deploy no longer waits.
func lockHeldDeploy(ctx context.Context, q *store.Queries, envID, id uuid.UUID, ev *audit.Event) (store.HeldDeploy, store.Environment, error) {
	var none store.HeldDeploy
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return none, env, err
	}
	ev.ProjectID = &env.ProjectID
	if env, err = q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: envID, ProjectID: env.ProjectID}); err != nil {
		return none, env, err
	}
	h, err := q.GetHeldDeployForUpdate(ctx, store.GetHeldDeployForUpdateParams{ID: id, EnvironmentID: envID})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && h.Status != heldWaiting {
		return none, env, audit.ErrNoChange
	}
	return h, env, err
}

func finishHeld(ctx context.Context, q *store.Queries, h store.HeldDeploy, ev *audit.Event, status, reason string) error {
	note(ev, "outcome", status)
	if reason != "" {
		note(ev, "reason", reason)
	}
	if h.RequestedBy != nil {
		who, err := q.GetUser(ctx, *h.RequestedBy)
		if err != nil {
			return err
		}
		note(ev, "requestedBy", who.Email)
	}
	if err := q.EndHeldDeploy(ctx, store.EndHeldDeployParams{ID: h.ID, Status: status, Reason: truncate(reason, 1000)}); err != nil {
		return err
	}
	return notifyAgent(ctx, q, agentEvent{Env: h.EnvironmentID})
}

func (s *Server) releaseHeldDeploy(ctx context.Context, envID, id uuid.UUID) error {
	ev := audit.Event{Action: "deploy.release", TargetType: "environment", TargetID: envID.String()}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		h, env, err := lockHeldDeploy(ctx, q, envID, id, ev)
		if err != nil {
			return err
		}
		all, err := q.EnvironmentAppsForUpdate(ctx, envID)
		if err != nil {
			return err
		}
		only, ok := heldApps(h.Apps, all)
		if !ok {
			return finishHeld(ctx, q, h, ev, heldCancelled, "What it would ship changed after it was asked for.")
		}
		var apps []store.App
		for _, a := range all {
			if _, ok := only[a.ID]; ok {
				apps = append(apps, a)
			}
		}
		note(ev, "apps", appNames(apps))
		if !h.Automatic {
			// Whoever asked may have lost the right to deploy while it waited.
			allowed := false
			if h.RequestedBy != nil {
				eff, err := authz.Load(ctx, q, *h.RequestedBy)
				if err != nil {
					return err
				}
				allowed = eff.CanIn(authz.AppDeploy, env.ProjectID, env.Name)
			}
			if !allowed {
				return finishHeld(ctx, q, h, ev, heldCancelled, "Whoever asked for it can't deploy here anymore.")
			}
		}
		_, err = s.gateApps(ctx, q, env, apps, scanOnce)
		if _, waits := waitsForScan(err); waits {
			if time.Since(h.CreatedAt) < gateHoldLimit {
				return audit.ErrNoChange
			}
			return finishHeld(ctx, q, h, ev, heldFailed, fmt.Sprintf("It gave up after waiting %d minutes for the scan. Deploy again to retry.", int(gateHoldLimit.Minutes())))
		}
		var refused *gateAppError
		if errors.As(err, &refused) {
			return finishHeld(ctx, q, h, ev, heldBlocked, refused.Error())
		}
		if err != nil {
			return err
		}
		if env.RequireApproval {
			return s.requestHeld(ctx, q, env, h, apps, ev)
		}
		shippedEv := audit.Event{}
		bundle, _, err := s.shipPending(ctx, q, env, h.RequestedBy, &shippedEv, h.Message, only)
		if _, waits := waitsForScan(err); waits {
			return audit.ErrNoChange // A tag moved just now, so there's another image to scan
		}
		if err != nil {
			return err
		}
		note(ev, "bundleRevision", bundle.Revision)
		if h.Message != "" {
			note(ev, "message", h.Message)
		}
		return finishHeld(ctx, q, h, ev, heldDeployed, "")
	})
}

// requestHeld asks for the approval a held deploy needs, now that its images may ship.
func (s *Server) requestHeld(ctx context.Context, q *store.Queries, env store.Environment, h store.HeldDeploy, apps []store.App, ev *audit.Event) error {
	if h.AppID != nil {
		summary := "Deploy " + apps[0].Name
		if h.Automatic {
			summary = h.Message
		}
		if err := requestApp(ctx, q, env, apps[0], summary, h.RequestedBy); err != nil {
			return err
		}
		return finishHeld(ctx, q, h, ev, heldRequested, "")
	}
	fingerprint, summary, err := environmentFingerprint(ctx, q, env.ID)
	if err != nil {
		return err
	}
	// Approving ships everything pending, so the request must not cover more than was asked for.
	if fingerprint != h.Fingerprint {
		return finishHeld(ctx, q, h, ev, heldFailed, "Other changes were saved while the image was scanned, and the request would cover those too. Request the deploy again.")
	}
	if waiting, err := q.HasPendingEnvironmentRequest(ctx, store.HasPendingEnvironmentRequestParams{EnvironmentID: env.ID, Fingerprint: fingerprint}); err != nil {
		return err
	} else if !waiting {
		if _, err := q.CreateDeployRequest(ctx, store.CreateDeployRequestParams{
			EnvironmentID: env.ID, Fingerprint: fingerprint, Summary: summary, RequestedBy: h.RequestedBy, Message: h.Message,
		}); err != nil {
			return err
		}
	}
	return finishHeld(ctx, q, h, ev, heldRequested, "")
}

// heldView is a deploy that waits for a scan, or that didn't go out after one.
type heldView struct {
	ID          uuid.UUID     `json:"id"`
	Status      string        `json:"status"` // waiting, blocked or failed
	Reason      string        `json:"reason"`
	Apps        []heldAppView `json:"apps"`
	RequestedBy *string       `json:"requestedBy"` // Empty when auto-deploy started it
	CreatedAt   time.Time     `json:"createdAt"`
}

type heldAppView struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// heldDeploys lists an environment's held deploys that still match its apps.
func heldDeploys(ctx context.Context, q *store.Queries, envID uuid.UUID) ([]heldView, error) {
	rows, err := q.EnvironmentHeldDeploys(ctx, envID)
	if err != nil || len(rows) == 0 {
		return []heldView{}, err
	}
	apps, err := q.EnvironmentApps(ctx, envID)
	if err != nil {
		return nil, err
	}
	out := []heldView{}
	for _, r := range rows {
		only, ok := heldApps(r.Apps, apps)
		if !ok {
			continue
		}
		v := heldView{ID: r.ID, Status: r.Status, Reason: r.Reason, Apps: []heldAppView{}, RequestedBy: r.RequestedByEmail, CreatedAt: r.CreatedAt}
		for _, a := range apps {
			if _, ok := only[a.ID]; ok {
				v.Apps = append(v.Apps, heldAppView{ID: a.ID, Name: a.Name})
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// cancelHeldDeploy calls off a deploy that waits for a scan. The changes stay pending.
func (s *Server) cancelHeldDeploy(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "heldID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "deploy.cancel", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		h, _, err := lockHeldDeploy(ctx, q, env.ID, id, ev)
		if errors.Is(err, audit.ErrNoChange) {
			return conflict("this deploy isn't waiting anymore")
		}
		if err != nil {
			return err
		}
		return finishHeld(ctx, q, h, ev, heldCancelled, "")
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
