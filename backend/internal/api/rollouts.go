package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// Blue/green rollouts. An app on blue/green runs in two slots, blue and green. The
// active slot serves; a deploy starts the new revision in the other slot, and promoting
// it moves all traffic at once by switching the Service to that slot. The previous
// revision keeps running for a while, so rolling back is only another switch.
//
// apps.deployed_revision is always the revision deployed last, as for any app, so changes,
// discards and history work the same. The rollout row says what serves.

const (
	rolloutTick = 5 * time.Second
	// failAfter is how long a candidate may stay degraded before the rollout is marked
	// failed. It is never aborted on its own: people decide.
	failAfter = 10 * time.Minute
	// minSlotAgent is the first agent that tells slots apart in its status reports.
	minSlotAgent = "0.3.1"
)

const (
	phaseEntering  = "entering"
	phaseIdle      = "idle"
	phaseDeploying = "deploying"
	phaseReady     = "ready"
	phaseFailed    = "failed"
	phasePromoted  = "promoted"
	phaseLeaving   = "leaving"
)

// slotStatus is a workload's status as the rollout keeps it, for the one that doesn't serve.
type slotStatus struct {
	Desired   int32            `json:"desired"`
	Ready     int32            `json:"ready"`
	Updated   int32            `json:"updated"`
	Restarts  int32            `json:"restarts"`
	Phase     string           `json:"phase"`
	Reason    string           `json:"reason"`
	Message   string           `json:"message"`
	Instances []instanceRecord `json:"instances"`
	// Revision is what the workload's Deployment is labelled with, so a status from before
	// a deploy, or about another revision, never counts.
	Revision   int32     `json:"revision"`
	ObservedAt time.Time `json:"observedAt"`
}

// healthy tells whether every instance of revision is ready.
func (st slotStatus) healthy(revision int32) bool {
	if st.Revision != revision || st.Phase != "healthy" || st.Desired == 0 || st.Ready < st.Desired {
		return false
	}
	for _, i := range st.Instances {
		if i.Outdated {
			return false
		}
	}
	return true
}

func statusFromRow(w store.WorkloadStatus) slotStatus {
	var inst []instanceRecord
	_ = json.Unmarshal(w.Instances, &inst)
	return slotStatus{Desired: w.Desired, Ready: w.Ready, Updated: w.Updated, Restarts: w.Restarts, Phase: w.Phase,
		Reason: w.Reason, Message: w.Message, Instances: inst, Revision: w.Revision, ObservedAt: w.ObservedAt}
}

func otherStatus(r store.AppRollout) *slotStatus {
	if len(r.OtherStatus) == 0 {
		return nil
	}
	var st slotStatus
	if err := json.Unmarshal(r.OtherStatus, &st); err != nil {
		return nil
	}
	return &st
}

// servingKey is the slot of the workload whose status is the app's own: the Deployment
// named after the app while the app moves onto or off slots, otherwise the active slot.
func servingKey(r store.AppRollout) string {
	if r.Phase == phaseEntering || r.Phase == phaseLeaving {
		return ""
	}
	return r.ActiveSlot
}

// otherKey is the slot of the workload that doesn't serve.
func otherKey(r store.AppRollout) string {
	if r.Phase == phaseEntering || r.Phase == phaseLeaving {
		return r.ActiveSlot
	}
	return render.OtherSlot(r.ActiveSlot)
}

func saveRollout(ctx context.Context, q *store.Queries, r store.AppRollout) error {
	return q.SaveRollout(ctx, store.SaveRolloutParams{
		AppID: r.AppID, ActiveSlot: r.ActiveSlot, LiveRevision: r.LiveRevision, OtherRevision: r.OtherRevision,
		Phase: r.Phase, ScaleDownAt: r.ScaleDownAt, OtherStatus: r.OtherStatus, Message: r.Message,
	})
}

func getRollout(ctx context.Context, q *store.Queries, appID uuid.UUID, lock bool) (store.AppRollout, bool, error) {
	var r store.AppRollout
	var err error
	if lock {
		r, err = q.GetRolloutForUpdate(ctx, appID)
	} else {
		r, err = q.GetRollout(ctx, appID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func revisionSpec(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32) (render.AppSpec, error) {
	var spec render.AppSpec
	raw, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: appID, Number: number})
	if err != nil {
		return spec, err
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, err
	}
	spec.Normalize()
	return spec, nil
}

// sameRevisionContent tells whether two revisions would run exactly the same, as a
// rollback's copy does with its original.
func sameRevisionContent(ctx context.Context, q *store.Queries, appID uuid.UUID, a, b int32) (bool, error) {
	ra, err := q.RevisionToRender(ctx, store.RevisionToRenderParams{AppID: appID, Number: a})
	if err != nil {
		return false, err
	}
	rb, err := q.RevisionToRender(ctx, store.RevisionToRenderParams{AppID: appID, Number: b})
	if err != nil {
		return false, err
	}
	same, err := sameSpec(ra.Spec, rb.Spec, func(s *render.AppSpec) { s.Delivery = nil })
	return same && bytes.Equal(ra.Secrets, rb.Secrets) && deref(ra.ResolvedImage) == deref(rb.ResolvedImage), err
}

// carryOverIfRoutingOnly tells whether revision next differs from live only in what
// doesn't reach the pods, such as routes. When it does, next takes live's pinned image,
// so it renders the very same pod template.
func carryOverIfRoutingOnly(ctx context.Context, q *store.Queries, appID uuid.UUID, live, next int32) (bool, error) {
	if live == next {
		return false, nil
	}
	rl, err := q.RevisionToRender(ctx, store.RevisionToRenderParams{AppID: appID, Number: live})
	if err != nil {
		return false, err
	}
	rn, err := q.RevisionToRender(ctx, store.RevisionToRenderParams{AppID: appID, Number: next})
	if err != nil {
		return false, err
	}
	same, err := podsUnchanged(rl.Spec, rn.Spec)
	if err != nil || !same || !bytes.Equal(rl.Secrets, rn.Secrets) {
		return false, err
	}
	if rn.ResolvedImage == nil && rl.ResolvedImage != nil {
		if err := q.SetRevisionResolvedImage(ctx, store.SetRevisionResolvedImageParams{AppID: appID, Number: next, ResolvedImage: rl.ResolvedImage}); err != nil {
			return false, err
		}
	} else if deref(rn.ResolvedImage) != deref(rl.ResolvedImage) {
		return false, nil
	}
	return true, nil
}

// podsUnchanged compares two revision specs, leaving out what never reaches the pods: the
// routes, and which versions the app follows, builds and updates to.
func podsUnchanged(a, b []byte) (bool, error) {
	return sameSpec(a, b, func(s *render.AppSpec) { s.Routes, s.Delivery = nil, nil })
}

// sameSpec compares two revision specs once without is applied to both.
func sameSpec(a, b []byte, without func(*render.AppSpec)) (bool, error) {
	var sa, sb render.AppSpec
	if err := json.Unmarshal(a, &sa); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &sb); err != nil {
		return false, err
	}
	sa.Normalize()
	sb.Normalize()
	without(&sa)
	without(&sb)
	ja, err := json.Marshal(sa)
	if err != nil {
		return false, err
	}
	jb, err := json.Marshal(sb)
	return bytes.Equal(ja, jb), err
}

func valuePtr[T any](v T) *T { return &v }

// prepareRollout updates an app's rollout for a deploy of revision next. It runs before
// deployed_revision moves to next, while app still holds the previous one.
func prepareRollout(ctx context.Context, q *store.Queries, app store.App, next int32) error {
	spec, err := revisionSpec(ctx, q, app.ID, next)
	if err != nil {
		return err
	}
	blueGreen := spec.Deploy.IsBlueGreen()
	r, exists, err := getRollout(ctx, q, app.ID, true)
	if err != nil {
		return err
	}
	switch {
	case !exists && !blueGreen:
		if app.DeployedRevision != nil {
			// Keep the running image, so a routes change can't bring in a tag that moved.
			_, err := carryOverIfRoutingOnly(ctx, q, app.ID, *app.DeployedRevision, next)
			return err
		}
		return nil
	case !exists && app.DeployedRevision == nil:
		// A first deploy has nothing to keep serving.
		return saveRollout(ctx, q, store.AppRollout{AppID: app.ID, ActiveSlot: render.SlotBlue, LiveRevision: next, Phase: phaseIdle})
	case !exists:
		// The running Deployment keeps serving beside the blue slot until the slot is healthy.
		return saveRollout(ctx, q, store.AppRollout{AppID: app.ID, ActiveSlot: render.SlotBlue, LiveRevision: *app.DeployedRevision, Phase: phaseEntering})
	case !blueGreen:
		if r.Phase == phaseEntering {
			// The Deployment named after the app never stopped serving: it simply updates.
			return q.DeleteRollout(ctx, app.ID)
		}
		// The new Deployment serves beside the active slot until it is healthy.
		if st, err := q.GetWorkloadStatus(ctx, app.ID); err == nil {
			raw, err := json.Marshal(statusFromRow(st))
			if err != nil {
				return err
			}
			r.OtherStatus = raw
		}
		r.Phase, r.ScaleDownAt, r.Message = phaseLeaving, nil, ""
		return saveRollout(ctx, q, r)
	}
	if r.Phase == phaseIdle || r.Phase == phasePromoted {
		// Only routing changed: the active slot keeps its pods, and the new revision
		// just updates the Service, routes and network policy in place.
		same, err := carryOverIfRoutingOnly(ctx, q, app.ID, r.LiveRevision, next)
		if err != nil {
			return err
		}
		if same {
			r.LiveRevision = next
			return saveRollout(ctx, q, r)
		}
	}
	switch r.Phase {
	case phaseEntering:
		return nil // The blue slot takes the newer revision; the old Deployment still serves
	case phaseLeaving:
		// Back to blue/green before the move finished: the active slot still runs what it served.
		if st, ok := otherStatusRow(r); ok {
			if err := q.ReplaceWorkloadStatus(ctx, st.replaceParams(app.ID)); err != nil {
				return err
			}
		}
	case phasePromoted:
		// Deploying what the previous slot still runs, as a rollback does, switches back at once.
		if r.OtherRevision != nil {
			same, err := sameRevisionContent(ctx, q, app.ID, next, *r.OtherRevision)
			if err != nil {
				return err
			}
			if same {
				return promoteSlot(ctx, q, &r, next, spec)
			}
		}
	}
	r.OtherRevision, r.OtherStatus = valuePtr(next), nil
	r.Phase, r.ScaleDownAt, r.Message = phaseDeploying, nil, ""
	return saveRollout(ctx, q, r)
}

func otherStatusRow(r store.AppRollout) (slotStatus, bool) {
	st := otherStatus(r)
	if st == nil {
		return slotStatus{}, false
	}
	return *st, true
}

func (st slotStatus) replaceParams(appID uuid.UUID) store.ReplaceWorkloadStatusParams {
	inst, _ := json.Marshal(st.Instances)
	if st.Instances == nil {
		inst = []byte("[]")
	}
	return store.ReplaceWorkloadStatusParams{AppID: appID, Desired: st.Desired, Ready: st.Ready, Updated: st.Updated,
		Restarts: st.Restarts, Phase: st.Phase, Reason: st.Reason, Message: st.Message, Instances: inst, Revision: st.Revision}
}

// promoteSlot makes the other slot, running revision live, the one that serves. Statuses swap
// with it, since the agent only reports changes and neither slot changes here.
func promoteSlot(ctx context.Context, q *store.Queries, r *store.AppRollout, live int32, spec render.AppSpec) error {
	served, err := q.GetWorkloadStatus(ctx, r.AppID)
	hasServed := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if st, ok := otherStatusRow(*r); ok {
		if err := q.ReplaceWorkloadStatus(ctx, st.replaceParams(r.AppID)); err != nil {
			return err
		}
	}
	r.OtherStatus = nil
	if hasServed {
		if r.OtherStatus, err = json.Marshal(statusFromRow(served)); err != nil {
			return err
		}
	}
	previous := r.LiveRevision
	r.ActiveSlot = render.OtherSlot(r.ActiveSlot)
	r.LiveRevision, r.OtherRevision = live, &previous
	r.Phase, r.Message = phasePromoted, ""
	r.ScaleDownAt = valuePtr(time.Now().Add(time.Duration(spec.Deploy.BlueGreen.ScaleDownDelaySeconds) * time.Second))
	return saveRollout(ctx, q, *r)
}

// loadWorkload reads one revision as rendering needs it.
func loadWorkload(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32) (render.Workload, error) {
	row, err := q.RevisionToRender(ctx, store.RevisionToRenderParams{AppID: appID, Number: number})
	if err != nil {
		return render.Workload{}, err
	}
	return workloadFrom(row.Spec, row.Secrets, row.ResolvedImage)
}

func workloadFrom(rawSpec, rawSecrets []byte, resolved *string) (render.Workload, error) {
	var w render.Workload
	if err := json.Unmarshal(rawSpec, &w.Spec); err != nil {
		return w, err
	}
	w.Spec.Normalize() // Revisions saved before a setting existed get its default
	var secrets []revisionSecret
	if err := json.Unmarshal(rawSecrets, &secrets); err != nil {
		return w, err
	}
	w.Image = w.Spec.Image
	if resolved != nil {
		w.Image = *resolved
	}
	for _, sec := range secrets {
		w.Secrets = append(w.Secrets, render.Secret{ID: sec.ID, Name: sec.Name, Version: sec.Version})
	}
	return w, nil
}

// applyRollouts lays out the workloads of each app with a rollout. apps hold their
// deployed revision, numbered in deployed.
func applyRollouts(ctx context.Context, q *store.Queries, envID uuid.UUID, apps []render.App, deployed map[string]int32) error {
	rows, err := q.EnvironmentRollouts(ctx, envID)
	if err != nil {
		return err
	}
	byApp := map[string]store.AppRollout{}
	for _, r := range rows {
		byApp[r.AppID.String()] = r
	}
	for i := range apps {
		a := &apps[i]
		r, ok := byApp[a.ID]
		if !ok {
			continue
		}
		id := r.AppID
		dep := render.Workload{Spec: a.Spec, Image: a.Image, Secrets: a.Secrets, Revision: deployed[a.ID]}
		load := func(n int32) (render.Workload, error) {
			if n == deployed[a.ID] {
				return dep, nil
			}
			w, err := loadWorkload(ctx, q, id, n)
			w.Revision = n
			return w, err
		}
		live, err := load(r.LiveRevision)
		if err != nil {
			return err
		}
		active, other := r.ActiveSlot, render.OtherSlot(r.ActiveSlot)
		primary := live
		switch r.Phase {
		case phaseEntering:
			legacy, slot := live, dep
			slot.Slot = active
			a.Workloads, a.ServeSlot = []render.Workload{legacy, slot}, ""
		case phaseLeaving:
			primary = dep
			slot := live
			slot.Slot = active
			a.Workloads, a.ServeSlot = []render.Workload{dep, slot}, ""
		default:
			live.Slot = active
			a.Workloads, a.ServeSlot = []render.Workload{live}, active
			if r.OtherRevision != nil {
				w, err := load(*r.OtherRevision)
				if errors.Is(err, pgx.ErrNoRows) {
					break // An aborted revision that was then discarded: the slot simply goes away
				}
				if err != nil {
					return err
				}
				w.Slot = other
				switch r.Phase {
				case phaseIdle:
					w.Replicas = valuePtr(int32(0)) // Kept, so the next deploy reuses it, but stopped
				case phaseDeploying, phaseReady, phaseFailed:
					// The candidate starts as large as what serves, so promoting it holds the load.
					if st, err := q.GetWorkloadStatus(ctx, id); err == nil && st.Desired > w.Spec.Instances.Min {
						w.Replicas = valuePtr(min(st.Desired, max(w.Spec.Instances.Max, w.Spec.Instances.Min)))
					}
					a.PreviewSlot = other
				}
				a.Workloads = append(a.Workloads, w)
			}
		}
		a.Spec, a.Image, a.Secrets = primary.Spec, primary.Image, primary.Secrets
	}
	return nil
}

// recordSlotStatus files a status report for an app with a rollout. It reports whether
// the status belongs to the app itself, to be stored as usual.
func (s *Server) recordSlotStatus(ctx context.Context, cluster store.Cluster, id uuid.UUID, wl *agentv1.WorkloadStatus, instances []byte) (own bool, changed bool, err error) {
	r, exists, err := getRollout(ctx, s.q, id, false)
	if err != nil || !exists {
		// A slot without a rollout is one being removed.
		return wl.Slot == "", false, err
	}
	switch wl.Slot {
	case servingKey(r):
		return true, false, nil
	case otherKey(r):
		var inst []instanceRecord
		_ = json.Unmarshal(instances, &inst)
		raw, err := json.Marshal(slotStatus{Desired: wl.Desired, Ready: wl.Ready, Updated: wl.Updated, Restarts: wl.Restarts,
			Phase: truncate(wl.Phase, 32), Reason: truncate(wl.Reason, 128), Message: truncate(wl.Message, 1000),
			Instances: inst, Revision: wl.Revision, ObservedAt: time.Now()})
		if err != nil {
			return false, false, err
		}
		n, err := s.q.SetRolloutOtherStatus(ctx, store.SetRolloutOtherStatusParams{AppID: id, ClusterID: cluster.ID, OtherStatus: raw})
		return false, n > 0, err
	}
	return false, false, nil
}

// --- The driver ---

// RunRollouts moves rollouts on: it marks candidates ready or failed, promotes the ones
// set to promote themselves, finishes moves onto and off slots, and stops previous
// revisions once they've been kept long enough.
func (s *Server) RunRollouts(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	t := time.NewTicker(rolloutTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "rollouts", s.advanceRollouts)
		}
	}
}

func (s *Server) advanceRollouts(ctx context.Context) {
	rows, err := s.q.PendingRollouts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "rollouts: listing", "error", err)
		}
		return
	}
	for _, row := range rows {
		if err := s.advanceRollout(ctx, row); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "rollouts: advancing", "app", row.AppID, "error", err)
		}
	}
}

// rolloutStep is what the driver would do to a rollout now. Empty is nothing.
func rolloutStep(ctx context.Context, q *store.Queries, r store.AppRollout, app store.App) (string, error) {
	if app.DeployedRevision == nil {
		return "", nil
	}
	appliedAt, err := q.RevisionAppliedAt(ctx, store.RevisionAppliedAtParams{AppID: app.ID, AppRevision: *app.DeployedRevision})
	if errors.Is(err, pgx.ErrNoRows) {
		appliedAt, err = nil, nil
	}
	if err != nil {
		return "", err
	}
	// A status counts once the deploy reached the cluster, and only if it is about the
	// deployed revision.
	fresh := func(st *slotStatus) bool {
		return st != nil && appliedAt != nil && st.healthy(*app.DeployedRevision)
	}
	other := otherStatus(r)
	switch r.Phase {
	case phaseEntering:
		if fresh(other) {
			return "enter", nil
		}
	case phaseLeaving:
		st, err := q.GetWorkloadStatus(ctx, app.ID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		if err == nil {
			own := statusFromRow(st)
			if fresh(&own) {
				return "leave", nil
			}
		}
	case phaseDeploying, phaseFailed:
		if fresh(other) {
			return "ready", nil
		}
		if r.Phase == phaseDeploying && other != nil && other.Phase == "degraded" && time.Since(r.PhaseSince) > failAfter {
			return "fail", nil
		}
	case phaseReady:
		spec, err := revisionSpec(ctx, q, app.ID, *app.DeployedRevision)
		if err != nil {
			return "", err
		}
		if spec.Deploy.BlueGreen.AutoPromote {
			return "promote", nil
		}
	case phasePromoted:
		if r.ScaleDownAt == nil || !time.Now().Before(*r.ScaleDownAt) {
			return "settle", nil
		}
	}
	return "", nil
}

var rolloutActions = map[string]string{
	"enter": "app.rollout_complete", "leave": "app.rollout_complete", "ready": "app.rollout_ready",
	"fail": "app.rollout_failed", "promote": "app.rollout_promote", "settle": "app.rollout_settle",
}

func (s *Server) advanceRollout(ctx context.Context, row store.PendingRolloutsRow) error {
	r, exists, err := getRollout(ctx, s.q, row.AppID, false)
	if err != nil || !exists {
		return err
	}
	app, err := s.q.GetApp(ctx, store.GetAppParams{ID: row.AppID, EnvironmentID: row.EnvironmentID})
	if err != nil {
		return err
	}
	step, err := rolloutStep(ctx, s.q, r, app)
	if err != nil || step == "" {
		return err
	}
	projectID := row.ProjectID
	ev := audit.Event{Action: rolloutActions[step], TargetType: "app", TargetID: app.ID.String(), ProjectID: &projectID}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		env, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: row.EnvironmentID, ProjectID: row.ProjectID})
		if err != nil {
			return err
		}
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: row.AppID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		r, exists, err := getRollout(ctx, q, app.ID, true)
		if err != nil {
			return err
		}
		// Something else moved it on meanwhile.
		if !exists {
			ev.Changes = map[string]any{"app": app.Name, "skipped": true}
			return nil
		}
		if again, err := rolloutStep(ctx, q, r, app); err != nil || again != step {
			ev.Changes = map[string]any{"app": app.Name, "skipped": true}
			return err
		}
		changes, ship, err := s.takeStep(ctx, q, &r, app, step)
		if err != nil {
			return err
		}
		changes["app"] = app.Name
		ev.Changes = changes
		if !ship {
			return nil
		}
		return s.reship(ctx, q, env)
	})
}

// takeStep applies one driver step. It reports what changed and whether the cluster
// needs a new bundle.
func (s *Server) takeStep(ctx context.Context, q *store.Queries, r *store.AppRollout, app store.App, step string) (map[string]any, bool, error) {
	switch step {
	case "enter":
		if st, ok := otherStatusRow(*r); ok {
			if err := q.ReplaceWorkloadStatus(ctx, st.replaceParams(r.AppID)); err != nil {
				return nil, false, err
			}
		}
		r.Phase, r.LiveRevision, r.OtherRevision, r.OtherStatus = phaseIdle, *app.DeployedRevision, nil, nil
		return map[string]any{"revision": r.LiveRevision, "slot": r.ActiveSlot, "step": "moved onto blue/green slots"}, true, saveRollout(ctx, q, *r)
	case "leave":
		return map[string]any{"revision": *app.DeployedRevision, "step": "moved off blue/green slots"}, true, q.DeleteRollout(ctx, r.AppID)
	case "ready":
		r.Phase, r.Message = phaseReady, ""
		return map[string]any{"revision": *app.DeployedRevision, "slot": render.OtherSlot(r.ActiveSlot)}, false, saveRollout(ctx, q, *r)
	case "fail":
		r.Phase = phaseFailed
		if st := otherStatus(*r); st != nil {
			r.Message = plainStatus(st.Reason, st.Message)
			if r.Message == "" {
				r.Message = st.Reason
			}
		}
		return map[string]any{"revision": *app.DeployedRevision, "reason": r.Message}, false, saveRollout(ctx, q, *r)
	case "promote":
		return s.promoteNow(ctx, q, r, app)
	case "settle":
		r.Phase, r.ScaleDownAt = phaseIdle, nil
		return map[string]any{"revision": r.LiveRevision, "stopped": deref(r.OtherRevision)}, true, saveRollout(ctx, q, *r)
	}
	return nil, false, fmt.Errorf("unknown rollout step %q", step)
}

func (s *Server) promoteNow(ctx context.Context, q *store.Queries, r *store.AppRollout, app store.App) (map[string]any, bool, error) {
	spec, err := revisionSpec(ctx, q, app.ID, *app.DeployedRevision)
	if err != nil {
		return nil, false, err
	}
	from := r.LiveRevision
	if err := promoteSlot(ctx, q, r, *app.DeployedRevision, spec); err != nil {
		return nil, false, err
	}
	return map[string]any{"fromRevision": from, "revision": r.LiveRevision, "slot": r.ActiveSlot}, true, nil
}

// reship renders the environment again, after a rollout step that changes what runs.
func (s *Server) reship(ctx context.Context, q *store.Queries, env store.Environment) error {
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}
	_, err = s.buildEnvironmentBundle(ctx, q, env, project)
	return err
}

// --- People's actions ---

func (s *Server) promoteRollout(w http.ResponseWriter, r *http.Request) {
	req, err := s.rolloutRequest(r, "app.rollout_promote")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Revision, when given, is the one the caller means to promote, so a confirmed plan
	// can't promote one deployed since.
	var body struct {
		Revision *int32 `json:"revision"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		s.fail(w, r, badRequest("the request body is not valid"))
		return
	}
	err = s.audit.Mutate(req.ctx, req.ev, req.run(s, func(ctx context.Context, q *store.Queries, ro *store.AppRollout, app store.App) (map[string]any, error) {
		if ro.Phase != phaseReady {
			return nil, conflict("only a healthy new revision can be promoted")
		}
		if body.Revision != nil && *body.Revision != *app.DeployedRevision {
			return nil, errPlanChanged
		}
		changes, _, err := s.promoteNow(ctx, q, ro, app)
		return changes, err
	}))
	s.rolloutDone(w, r, err)
}

func (s *Server) abortRollout(w http.ResponseWriter, r *http.Request) {
	req, err := s.rolloutRequest(r, "app.rollout_abort")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	err = s.audit.Mutate(req.ctx, req.ev, req.run(s, func(ctx context.Context, q *store.Queries, ro *store.AppRollout, app store.App) (map[string]any, error) {
		if ro.Phase != phaseDeploying && ro.Phase != phaseReady && ro.Phase != phaseFailed {
			return nil, conflict("there's no new revision waiting to be promoted")
		}
		aborted := *app.DeployedRevision
		ro.Phase, ro.Message = phaseIdle, ""
		if err := saveRollout(ctx, q, *ro); err != nil {
			return nil, err
		}
		if err := s.noteBaseRollback(ctx, q, app, ro.LiveRevision); err != nil {
			return nil, err
		}
		// What serves is what's deployed again; the aborted revision shows as a pending change.
		if _, err := moveTo(ctx, q, app, ro.LiveRevision, nil); err != nil {
			return nil, err
		}
		return map[string]any{"abortedRevision": aborted, "revision": ro.LiveRevision}, nil
	}))
	s.rolloutDone(w, r, err)
}

type rolloutRequest struct {
	ctx context.Context
	env store.Environment
	id  uuid.UUID
	ev  audit.Event
}

func (s *Server) rolloutRequest(r *http.Request, action string) (rolloutRequest, error) {
	env, err := s.environmentFrom(r)
	if err != nil {
		return rolloutRequest{}, err
	}
	id, err := pathUUID(r, "appID")
	if err != nil {
		return rolloutRequest{}, err
	}
	return rolloutRequest{ctx: r.Context(), env: env, id: id,
		ev: audit.Event{Action: action, TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}}, nil
}

// run locks the Environment and the app, applies fn to the app's rollout, and ships
// the result.
func (req rolloutRequest) run(s *Server, fn func(context.Context, *store.Queries, *store.AppRollout, store.App) (map[string]any, error)) func(*store.Queries, *audit.Event) error {
	ctx := req.ctx
	return func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: req.env.ID, ProjectID: req.env.ProjectID})
		if err != nil {
			return err
		}
		app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: req.id, EnvironmentID: req.env.ID})
		if err != nil {
			return err
		}
		ro, exists, err := getRollout(ctx, q, req.id, true)
		if err != nil {
			return err
		}
		if !exists || app.DeployedRevision == nil {
			return conflict("this app has no blue/green rollout")
		}
		changes, err := fn(ctx, q, &ro, app)
		if err != nil {
			return err
		}
		changes["app"] = app.Name
		ev.Changes = changes
		return s.reship(ctx, q, locked)
	}
}

func (s *Server) rolloutDone(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// --- Views ---

type rolloutView struct {
	Phase        string `json:"phase"`
	ActiveSlot   string `json:"activeSlot"`
	LiveRevision int32  `json:"liveRevision"`
	// CandidateRevision is the revision waiting to be promoted, while there is one.
	CandidateRevision *int32 `json:"candidateRevision"`
	// PreviousRevision is the one still running after a promotion, until ScaleDownAt.
	PreviousRevision *int32     `json:"previousRevision"`
	PhaseSince       time.Time  `json:"phaseSince"`
	ScaleDownAt      *time.Time `json:"scaleDownAt"`
	Message          string     `json:"message"`
	// Other is the status of the workload that doesn't serve.
	Other *appStatus `json:"other"`
}

func viewRollout(r store.AppRollout) *rolloutView {
	v := &rolloutView{Phase: r.Phase, ActiveSlot: r.ActiveSlot, LiveRevision: r.LiveRevision, PhaseSince: r.PhaseSince,
		ScaleDownAt: r.ScaleDownAt, Message: r.Message}
	switch r.Phase {
	case phaseDeploying, phaseReady, phaseFailed:
		v.CandidateRevision = r.OtherRevision
	case phasePromoted:
		v.PreviousRevision = r.OtherRevision
	}
	if st := otherStatus(r); st != nil && r.Phase != phaseIdle {
		inst, _ := json.Marshal(st.Instances)
		v.Other = &appStatus{Ready: st.Ready, Updated: st.Updated, Desired: st.Desired, Phase: st.Phase,
			Message: plainStatus(st.Reason, st.Message), Instances: instanceViews(inst)}
	}
	return v
}

// agentSupportsSlots tells whether an agent version reports blue/green slots apart. An
// agent that never connected, or a development build, is taken to.
func agentSupportsSlots(version string) bool { return agentAtLeast(version, minSlotAgent) }

// agentAtLeast says whether an agent version is minVersion or later. Versions that aren't
// numbered, such as dev builds, count as recent.
func agentAtLeast(version, minVersion string) bool {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" {
		return true
	}
	have, ok := parseVersion(v)
	if !ok {
		return true
	}
	want, _ := parseVersion(minVersion)
	for i := range want {
		if have[i] != want[i] {
			return have[i] > want[i]
		}
	}
	return true
}

func parseVersion(v string) ([3]int, bool) {
	var out [3]int
	core, _, _ := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
