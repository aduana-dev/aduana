package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// Automatic base image updates. Each app says when it gets a new base image by itself. The
// platform then updates a few apps at a time, and only healthy ones. An app that breaks goes
// back to the image it had and skips that base image; after a few such apps, automatic
// updates to it stop everywhere until an admin resumes them or a newer one comes out.

// When an app moves to a new base image by itself.
const (
	modeFixes  = "fixes"  // When that fixes vulnerabilities. The default
	modeEvery  = "every"  // Always
	modeManual = "manual" // Never: someone chooses to
)

// Why an app skips a base image. Someone can still move it there by hand.
const (
	skipRollback   = "rollback"        // Someone went back from it
	skipUnhealthy  = outcomeUnhealthy  // The app broke on it
	skipNotApplied = outcomeNotApplied // The cluster never took the deploy
	skipBlocked    = "blocked"         // The security gate refused it
	skipRejected   = "rejected"        // Someone turned the request down
	skipStopped    = "stopped"         // Someone stopped the update
)

const (
	// maxBaseUpdates is how many apps of a cluster move to a new base image at once.
	maxBaseUpdates = 5
	// pauseAfter is how many apps may break on a base image before nobody else moves to it.
	// It's also how many try a new one first, on all clusters together: until that many run
	// healthy on it, no more are started than may break.
	pauseAfter = 3
	// trialPeriod is how long an app has to stay healthy on a new base image to say it works.
	trialPeriod = 5 * time.Minute
	// maxTrialRestarts is how many times its instances may restart meanwhile.
	maxTrialRestarts = 3
)

// skipBase makes an app leave a base image out of its automatic updates.
func skipBase(ctx context.Context, q *store.Queries, appID uuid.UUID, baseImage, reason string) error {
	_, digest, ok := pinnedImage(baseImage)
	if !ok {
		return nil
	}
	return q.SkipBaseImage(ctx, store.SkipBaseImageParams{AppID: appID, Digest: digest, Reason: reason})
}

// noteBaseRollback is called before an app moves to another revision. Going from the current
// base image back to an older one is a rollback of it, so the platform doesn't bring it
// back by itself. Callers hold the app's lock.
func (s *Server) noteBaseRollback(ctx context.Context, q *store.Queries, app store.App, next int32) error {
	if app.DeployedRevision == nil || *app.DeployedRevision == next {
		return nil
	}
	base, err := q.GetBaseImage(ctx, s.baseSource())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	from, err := revisionBase(ctx, q, app.ID, *app.DeployedRevision)
	if err != nil || !slices.Contains(base.Digests, from) {
		return err
	}
	to, err := revisionBase(ctx, q, app.ID, next)
	if err != nil || to == "" || slices.Contains(base.Digests, to) {
		return err
	}
	return q.SkipBaseImage(ctx, store.SkipBaseImageParams{AppID: app.ID, Digest: base.Digest, Reason: skipRollback})
}

// revisionBase is the digest of the base image under a revision's image, or "" when aduana
// didn't build it with buildpacks.
func revisionBase(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32) (string, error) {
	spec, err := latestSpec(ctx, q, appID, number)
	if err != nil {
		return "", err
	}
	_, digest, ok := pinnedImage(spec.Image)
	if !ok {
		return "", nil
	}
	b, err := q.BuildOfImage(ctx, store.BuildOfImageParams{Digest: digest, AppID: appID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	_, base, _ := pinnedImage(b.BaseImage)
	return base, nil
}

// runBaseUpdates does one round of automatic updates.
func (s *Server) runBaseUpdates(ctx context.Context) error {
	ctx = audit.WithActor(ctx, audit.System)
	if err := s.settleBaseUpdates(ctx); err != nil {
		return err
	}
	base, err := s.q.GetBaseImage(ctx, s.baseSource())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if base.PausedAt != nil {
		return nil
	}
	if paused, err := s.pauseBrokenBase(ctx, base); err != nil || paused {
		return err
	}
	apps, err := s.q.BaseUpdateCandidates(ctx, store.BaseUpdateCandidatesParams{Digests: base.Digests, Digest: base.Digest})
	if err != nil {
		return err
	}
	full := map[uuid.UUID]bool{}
	for _, a := range apps {
		if full[a.ClusterID] {
			continue
		}
		if err := s.autoUpdate(ctx, base, a, full); errors.Is(err, errTrialsUnderWay) {
			return nil
		} else if err != nil && !errors.Is(err, audit.ErrNoChange) {
			if ctx.Err() != nil {
				return nil
			}
			slog.Warn("base images: updating an app", "app", a.ID, "error", err)
		}
	}
	return nil
}

// errTrialsUnderWay ends a round: the first apps on a new base image show whether it works.
var errTrialsUnderWay = fmt.Errorf("the first apps are still trying this base image: %w", audit.ErrNoChange)

// autoUpdate queues an app's update when its mode asks for it and its cluster has room. It
// marks a cluster that has none in full.
func (s *Server) autoUpdate(ctx context.Context, base store.BaseImage, a store.BaseUpdateCandidatesRow, full map[uuid.UUID]bool) error {
	app, err := s.q.GetApp(ctx, store.GetAppParams{ID: a.ID, EnvironmentID: a.EnvironmentID})
	if err != nil {
		return err
	}
	c, err := s.compareBase(ctx, s.q, app)
	if err != nil || !c.wantedBy(a.Mode) {
		return err
	}
	env, err := s.q.GetEnvironmentByID(ctx, a.EnvironmentID)
	if err != nil {
		return err
	}
	ev := audit.Event{Action: "build.rebase", TargetType: "app", TargetID: a.ID.String(), ProjectID: &a.ProjectID}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		// The lock lets replicas count and queue one at a time.
		now, err := q.LockBaseImage(ctx, base.Source)
		if err != nil {
			return err
		}
		if now.Digest != base.Digest || now.PausedAt != nil {
			return audit.ErrNoChange
		}
		under, err := q.BaseUpdatesUnderWay(ctx, a.ClusterID)
		if err != nil {
			return err
		}
		if under >= maxBaseUpdates {
			full[a.ClusterID] = true
			return audit.ErrNoChange
		}
		trials, err := q.BaseImageTrials(ctx, base.Digest)
		if err != nil {
			return err
		}
		if trials.Worked < pauseAfter {
			broken, err := q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: base.Digest, Since: now.ResumedAt})
			if err != nil {
				return err
			}
			blamed, err := blameBase(ctx, q, base.Digest, broken)
			if err != nil {
				return err
			}
			if int(trials.UnderWay)+blamed >= pauseAfter {
				return errTrialsUnderWay
			}
		}
		// The mode may have changed since the app was listed.
		if set, err := q.GetAppBaseUpdates(ctx, a.ID); err == nil && (set.Mode != a.Mode || set.SkippedDigest == base.Digest) {
			return audit.ErrNoChange
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = s.queueRebase(ctx, q, env, a.ID, nil, true, ev)
		var refused *apiError
		if errors.As(err, &refused) {
			// Such as a cluster whose agent is too old. The panel says so to whoever tries.
			slog.Debug("base images: an app can't be updated", "app", a.ID, "reason", refused.Message)
			return audit.ErrNoChange
		}
		return err
	})
}

// wantedBy tells whether an app with a mode moves to the current base image by itself.
func (b *appBase) wantedBy(mode string) bool {
	if b == nil || b.status != baseAvailable {
		return false
	}
	return mode == modeEvery || mode == modeFixes && b.compared && len(b.fixes) > 0
}

// How an app did on a new base image, kept on the rebase that put it there.
const (
	outcomeHealthy    = "healthy"
	outcomeUnhealthy  = "unhealthy"
	outcomeNotApplied = "not_applied"
	outcomeReplaced   = "replaced" // Something else was deployed, or nothing can be told
)

// judge says how an app did on a new base image, or "" while it's too soon. A deploy counts
// as done once every instance is ready, but an app without a health check is ready the moment
// it starts, even when it crashes right after. So the app has to stay healthy for a while.
// live is nil until the cluster reports the version that was deployed.
func judge(u store.BaseUpdatesToJudgeRow, current bool, live *slotStatus, now time.Time) string {
	crashing := live != nil && live.Restarts >= maxTrialRestarts
	switch {
	case u.Run == runDeploying:
		// The deploy itself waits longer before it fails. Nobody watches an update that came
		// by itself, so one that keeps crashing goes back now.
		if u.Automatic && u.Applied && current && crashing && live.Phase == "degraded" {
			return outcomeUnhealthy
		}
		return ""
	case u.Run == runFailed || u.Run == runTimedOut:
		if !u.Applied {
			return outcomeNotApplied
		}
		return outcomeUnhealthy
	case u.Run == runSuperseded || !current || u.FinishedAt == nil:
		return outcomeReplaced
	}
	age := now.Sub(*u.FinishedAt)
	if live != nil {
		switch {
		case live.Phase == "degraded" && (crashing || age >= trialPeriod):
			return outcomeUnhealthy
		case live.Phase == "healthy" && age >= trialPeriod:
			if crashing {
				return outcomeUnhealthy // Caught between two crashes
			}
			return outcomeHealthy
		}
	}
	if age > 6*trialPeriod {
		return outcomeReplaced
	}
	return ""
}

// settleBaseUpdates judges the updates that were deployed. An app that broke skips that base
// image, and goes back to the image it had if the platform moved it.
func (s *Server) settleBaseUpdates(ctx context.Context) error {
	if err := s.q.ExpireQueuedRebases(ctx); err != nil {
		return err
	}
	updates, err := s.q.BaseUpdatesToJudge(ctx)
	if err != nil {
		return err
	}
	for _, u := range updates {
		// The next round tries again. One app must not hold up the others.
		if err := s.settleBaseUpdate(ctx, u); err != nil && !errors.Is(err, audit.ErrNoChange) {
			if ctx.Err() != nil {
				return nil
			}
			slog.Error("base images: settling an update", "app", u.AppID, "error", err)
		}
	}
	return nil
}

func (s *Server) settleBaseUpdate(ctx context.Context, u store.BaseUpdatesToJudgeRow) error {
	b, err := s.q.GetBuildByID(ctx, u.ID)
	if err != nil {
		return err
	}
	verdict := func(q *store.Queries) (string, bool, store.App, error) {
		app, err := q.GetApp(ctx, store.GetAppParams{ID: u.AppID, EnvironmentID: u.EnvironmentID})
		if err != nil {
			return "", false, app, err
		}
		current, err := stillRuns(ctx, q, app, rebasedImage(b, b.ImageDigest))
		if err != nil {
			return "", false, app, err
		}
		var live *slotStatus
		if current {
			if live, err = liveStatus(ctx, q, app, *app.DeployedRevision); err != nil {
				return "", false, app, err
			}
		}
		return judge(u, current, live, time.Now()), current, app, nil
	}
	outcome, _, _, err := verdict(s.q)
	if err != nil || outcome == "" {
		return err
	}
	if outcome == outcomeHealthy || outcome == outcomeReplaced {
		_, err := s.q.SetRebaseOutcome(ctx, store.SetRebaseOutcomeParams{ID: b.ID, Outcome: outcome})
		return err
	}
	ev := audit.Event{Action: "app.base_update.skip", TargetType: "app", TargetID: u.AppID.String(), ProjectID: &u.ProjectID}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: u.EnvironmentID, ProjectID: u.ProjectID})
		if err != nil {
			return err
		}
		if _, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: u.AppID, EnvironmentID: u.EnvironmentID}); err != nil {
			return err
		}
		again, current, app, err := verdict(q) // Someone may have deployed since
		if err != nil {
			return err
		}
		if again != outcome {
			return audit.ErrNoChange
		}
		if n, err := q.SetRebaseOutcome(ctx, store.SetRebaseOutcomeParams{ID: b.ID, Outcome: outcome}); err != nil {
			return err
		} else if n == 0 {
			return audit.ErrNoChange // Another replica did it
		}
		undone := b.Automatic && current
		if undone {
			if err := s.undoRebase(ctx, q, locked, app, b); err != nil {
				return err
			}
		}
		ev.Changes = map[string]any{"app": u.Name, "baseImage": b.BaseImage, "reason": outcome, "undone": undone}
		return skipBase(ctx, q, app.ID, b.BaseImage, outcome)
	})
}

// undoRebase puts an app back on the image a rebase replaced. Changes that weren't deployed
// stay pending, on that image. On blue/green the old version never stopped serving, so the
// new one is only given up.
func (s *Server) undoRebase(ctx context.Context, q *store.Queries, env store.Environment, app store.App, b store.Build) error {
	const message = "Base image update undone"
	ro, exists, err := getRollout(ctx, q, app.ID, true)
	if err != nil {
		return err
	}
	if !exists || ro.Phase != phaseDeploying && ro.Phase != phaseReady && ro.Phase != phaseFailed {
		_, err := s.shipOnImage(ctx, q, env, app, b.RebasedFrom, nil, message, runOpts{kind: kindRollback, alone: true})
		return err
	}
	latest, err := q.GetRevision(ctx, store.GetRevisionParams{AppID: app.ID, Number: app.LatestRevision})
	if err != nil {
		return err
	}
	raw, _, err := onImage(latest.Spec, rebasedImage(b, b.ImageDigest), b.RebasedFrom)
	if err != nil {
		return err
	}
	ro.Phase, ro.Message = phaseIdle, ""
	if err := saveRollout(ctx, q, ro); err != nil {
		return err
	}
	if err := q.SetDeployedRevision(ctx, store.SetDeployedRevisionParams{ID: app.ID, DeployedRevision: &ro.LiveRevision}); err != nil {
		return err
	}
	if err := newRevisionBy(ctx, q, app.ID, app.LatestRevision+1, raw, latest.CreatedBy); err != nil {
		return err
	}
	return s.reship(ctx, q, env)
}

// blameBase counts the broken apps that speak against a base image. When they're all of one
// project and it works for others, that project is the likelier cause, and it must not stop
// everyone else's security fixes.
func blameBase(ctx context.Context, q *store.Queries, digest string, broken []store.BrokenByBaseRow) (int, error) {
	if len(broken) == 0 {
		return 0, nil
	}
	works, err := q.ProjectsHealthyOnBase(ctx, digest)
	if err != nil {
		return 0, err
	}
	one := broken[0].ProjectID
	if slices.ContainsFunc(broken, func(b store.BrokenByBaseRow) bool { return b.ProjectID != one }) ||
		!slices.ContainsFunc(works, func(p uuid.UUID) bool { return p != one }) {
		return len(broken), nil
	}
	return 0, nil
}

// pauseBrokenBase stops automatic updates to a base image that broke too many apps.
func (s *Server) pauseBrokenBase(ctx context.Context, base store.BaseImage) (bool, error) {
	broken, err := s.q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: base.Digest, Since: base.ResumedAt})
	if err != nil {
		return false, err
	}
	if blamed, err := blameBase(ctx, s.q, base.Digest, broken); err != nil || blamed < pauseAfter {
		return false, err
	}
	ev := audit.Event{Action: "base_update.pause", TargetType: "base_image", TargetID: base.Digest,
		Changes: map[string]any{"image": base.Image, "apps": len(broken)}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.PauseBaseImage(ctx, store.PauseBaseImageParams{Source: base.Source, Digest: base.Digest})
		if err == nil && n == 0 {
			return audit.ErrNoChange
		}
		return err
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		return false, err
	}
	slog.Warn("base images: paused automatic updates", "image", base.Image, "digest", base.Digest, "apps", len(broken))
	return true, nil
}

// --- Settings ---

func baseUpdateMode(ctx context.Context, q *store.Queries, appID uuid.UUID) (store.AppBaseUpdate, error) {
	set, err := q.GetAppBaseUpdates(ctx, appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.AppBaseUpdate{AppID: appID, Mode: modeFixes}, nil
	}
	return set, err
}

type baseUpdateSettings struct {
	Mode string `json:"mode"` // fixes, every or manual
}

// setBaseUpdate chooses when an app moves to a new base image by itself.
func (s *Server) setBaseUpdate(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req baseUpdateSettings
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Mode != modeFixes && req.Mode != modeEvery && req.Mode != modeManual {
		s.fail(w, r, badRequest("choose fixes, every or manual"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.base_update.set", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		before, err := baseUpdateMode(ctx, q, app.ID)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"app": app.Name, "from": before.Mode, "to": req.Mode}
		return q.SetBaseUpdateMode(ctx, store.SetBaseUpdateModeParams{AppID: app.ID, Mode: req.Mode, UpdatedBy: &by})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// baseImageStatus is the current base image, for the people who run the platform.
type baseImageStatus struct {
	Image     string                  `json:"image"`
	Digest    string                  `json:"digest"` // Shortened
	CheckedAt time.Time               `json:"checkedAt"`
	ChangedAt *time.Time              `json:"changedAt"`
	PausedAt  *time.Time              `json:"pausedAt"`
	Broken    []store.BrokenByBaseRow `json:"broken"` // Apps that became unhealthy on it
}

// getBaseImage shows the base image apps move to, and the apps it broke. The answer is null
// until an app was built with buildpacks.
func (s *Server) getBaseImage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base, err := s.q.GetBaseImage(ctx, s.baseSource())
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, map[string]any{"baseImage": nil})
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	broken, err := s.q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: base.Digest, Since: base.ResumedAt})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if broken == nil {
		broken = []store.BrokenByBaseRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"baseImage": baseImageStatus{Image: base.Image, Digest: shortDigest(base.Digest),
		CheckedAt: base.CheckedAt, ChangedAt: base.ChangedAt, PausedAt: base.PausedAt, Broken: broken}})
}

// resumeBaseUpdates lets apps move to a paused base image by themselves again. The ones it
// broke still skip it.
func (s *Server) resumeBaseUpdates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	base, err := s.q.GetBaseImage(ctx, s.baseSource())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ev := audit.Event{Action: "base_update.resume", TargetType: "base_image", TargetID: base.Digest, Changes: map[string]any{"image": base.Image}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.ResumeBaseImage(ctx, base.Source)
		if err == nil && n == 0 {
			return conflict("automatic base image updates aren't paused")
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
