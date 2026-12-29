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
	"aduana/backend/internal/render"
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
// base image or builder back to an older one is a rollback of it, so the platform doesn't
// bring it back by itself. Callers hold the app's lock.
func (s *Server) noteBaseRollback(ctx context.Context, q *store.Queries, app store.App, next int32) error {
	if app.DeployedRevision == nil || *app.DeployedRevision == next {
		return nil
	}
	from, err := revisionBuild(ctx, q, app.ID, *app.DeployedRevision)
	if err != nil || from == nil {
		return err
	}
	to, err := revisionBuild(ctx, q, app.ID, next)
	if err != nil || to == nil {
		return err
	}
	for _, c := range []struct {
		source, from, to string
		skip             func(digest string) error
	}{
		{s.baseSource(), from.BaseImage, to.BaseImage, func(digest string) error {
			return q.SkipBaseImage(ctx, store.SkipBaseImageParams{AppID: app.ID, Digest: digest, Reason: skipRollback})
		}},
		{s.builderSource(), from.BuilderImage, to.BuilderImage, func(digest string) error {
			return q.SkipBuilder(ctx, store.SkipBuilderParams{AppID: app.ID, Digest: digest, Reason: skipRollback})
		}},
	} {
		current, err := q.GetBaseImage(ctx, c.source)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		_, was, _ := pinnedImage(c.from)
		_, is, _ := pinnedImage(c.to)
		if !slices.Contains(current.Digests, was) || is == "" || slices.Contains(current.Digests, is) {
			continue
		}
		if err := c.skip(current.Digest); err != nil {
			return err
		}
	}
	return nil
}

// revisionBuild is the build that made a revision's image, or nil when aduana didn't build it
// with buildpacks.
func revisionBuild(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32) (*store.Build, error) {
	spec, err := latestSpec(ctx, q, appID, number)
	if err != nil {
		return nil, err
	}
	_, digest, ok := pinnedImage(spec.Image)
	if !ok {
		return nil, nil
	}
	b, err := q.BuildOfImage(ctx, store.BuildOfImageParams{Digest: digest, AppID: appID})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && b.Builder != builderBuildpacks {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// runBaseUpdates does one round of automatic updates.
func (s *Server) runBaseUpdates(ctx context.Context) error {
	ctx = audit.WithActor(ctx, audit.System)
	if err := s.settleBaseUpdates(ctx); err != nil {
		return err
	}
	// Rebuilds first: one brings the current base image along, which saves a restart.
	if err := s.runRebuilds(ctx); err != nil {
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
	if paused, err := s.pauseBroken(ctx, base, "base_update.pause"); err != nil || paused {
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
			slog.WarnContext(ctx, "base images: updating an app", "app", a.ID, "error", err)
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
		room, err := s.roomToMove(ctx, q, base, a.ClusterID, a.ProjectID, buildKindRebase, maxBaseUpdates)
		if err != nil {
			return err
		}
		if !room {
			full[a.ClusterID] = true
			return audit.ErrNoChange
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
			slog.DebugContext(ctx, "base images: an app can't be updated", "app", a.ID, "reason", refused.Message)
			return audit.ErrNoChange
		}
		return err
	})
}

// roomToMove tells whether one more of a cluster's apps may move to a base image or builder
// now, given how many may at once. It is errTrialsUnderWay while the first apps are trying it.
func (s *Server) roomToMove(ctx context.Context, q *store.Queries, to store.BaseImage, clusterID, project uuid.UUID, kind string, most int32) (bool, error) {
	// The lock lets replicas count and queue one at a time.
	now, err := q.LockBaseImage(ctx, to.Source)
	if err != nil {
		return false, err
	}
	if now.Digest != to.Digest || now.PausedAt != nil {
		return false, audit.ErrNoChange
	}
	under, err := q.BaseUpdatesUnderWay(ctx, store.BaseUpdatesUnderWayParams{ClusterID: clusterID, Kind: kind})
	if err != nil {
		return false, err
	}
	if under >= most {
		return false, nil
	}
	broken, err := q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: to.Digest, Since: now.ResumedAt})
	if err != nil {
		return false, err
	}
	blamed, err := blameFor(ctx, q, broken)
	if err != nil {
		return false, err
	}
	if blamed.on(project) >= pauseAfter {
		return false, audit.ErrNoChange // Only this project's: the others go on
	}
	trials, err := q.BaseImageTrials(ctx, to.Digest)
	if err != nil {
		return false, err
	}
	if trials.Worked < pauseAfter && int(trials.UnderWay)+blamed.on(project) >= pauseAfter {
		if blamed.project != uuid.Nil && int(trials.UnderWay) < pauseAfter {
			return false, audit.ErrNoChange // Another project's app may still try
		}
		return false, errTrialsUnderWay
	}
	return true, nil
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
	outcomeNoGain     = "no_gain"  // A rebuild that fixed nothing, so it wasn't deployed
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
	never, err := s.q.UpdatesNeverStarted(ctx)
	if err != nil {
		return err
	}
	for _, id := range never {
		if err := s.failBuild(ctx, id, updateNeverStarted, buildQueued); err != nil {
			return err
		}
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
			slog.ErrorContext(ctx, "base images: settling an update", "app", u.AppID, "error", err)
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
	action := "app.base_update.skip"
	if u.Kind == buildKindRebuild {
		action = "app.rebuild.skip"
	}
	ev := audit.Event{Action: action, TargetType: "app", TargetID: u.AppID.String(), ProjectID: &u.ProjectID}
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
		ev.Changes = map[string]any{"app": u.Name, "build": b.ID, "reason": outcome, "undone": undone, "automatic": b.Automatic}
		if b.Kind == buildKindRebuild {
			note(ev, "builder", b.BuilderImage)
		} else {
			note(ev, "baseImage", b.BaseImage)
		}
		if err := s.noteProjectStop(ctx, q, b, u.ProjectID, ev); err != nil {
			return err
		}
		return skipUpdate(ctx, q, b, outcome)
	})
}

// noteProjectStop records that an app was the last one it took to stop its project's updates.
func (s *Server) noteProjectStop(ctx context.Context, q *store.Queries, b store.Build, project uuid.UUID, ev *audit.Event) error {
	source := s.baseSource()
	if b.Kind == buildKindRebuild {
		source = s.builderSource()
	}
	to, err := q.GetBaseImage(ctx, source)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && to.Digest != b.MovedTo {
		return nil
	}
	if err != nil {
		return err
	}
	broken, err := q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: to.Digest, Since: to.ResumedAt})
	if err != nil {
		return err
	}
	blamed, err := blameFor(ctx, q, broken)
	if err == nil && blamed.project == project && blamed.apps == pauseAfter {
		note(ev, "projectPaused", true)
	}
	return err
}

// undoRebase puts an app back on the image a rebase replaced. Changes that weren't deployed
// stay pending, on that image. On blue/green the old version never stopped serving, so the
// new one is only given up.
func (s *Server) undoRebase(ctx context.Context, q *store.Queries, env store.Environment, app store.App, b store.Build) error {
	message := "Base image update undone"
	if b.Kind == buildKindRebuild {
		message = "Automatic rebuild undone"
	}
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
	raw, _, err := onImage(latest.Spec, rebasedImage(b, b.ImageDigest), b.RebasedFrom, builderBuildpacks)
	if err != nil {
		return err
	}
	ro.Phase, ro.Message = phaseIdle, ""
	if err := saveRollout(ctx, q, ro); err != nil {
		return err
	}
	if _, err := moveTo(ctx, q, app, ro.LiveRevision, nil); err != nil {
		return err
	}
	if err := newRevisionBy(ctx, q, app.ID, app.LatestRevision+1, raw, latest.CreatedBy); err != nil {
		return err
	}
	return s.reship(ctx, q, env)
}

// blame is what the apps that broke on a base image or builder stop. When they're all of one
// project, that project is the likelier cause: only its own updates stop, and not everyone
// else's security fixes.
type blame struct {
	apps    int
	project uuid.UUID // The only one the apps are of, when others run such apps too
}

func blameFor(ctx context.Context, q *store.Queries, broken []store.BrokenByBaseRow) (blame, error) {
	out := blame{apps: len(broken)}
	if len(broken) == 0 {
		return out, nil
	}
	one := broken[0].ProjectID
	if slices.ContainsFunc(broken, func(b store.BrokenByBaseRow) bool { return b.ProjectID != one }) {
		return out, nil
	}
	others, err := q.OthersUseBuildpacks(ctx, one)
	if err != nil {
		return out, err
	}
	if others {
		out.project = one
	}
	return out, nil
}

// on is how many of the broken apps count against a project's own updates.
func (b blame) on(project uuid.UUID) int {
	if b.project != uuid.Nil && b.project != project {
		return 0
	}
	return b.apps
}

// everyone tells whether updates stop for every project.
func (b blame) everyone() bool { return b.project == uuid.Nil && b.apps >= pauseAfter }

// stoppedFor tells whether a project gets no updates to a base image or builder by itself.
func stoppedFor(ctx context.Context, q *store.Queries, to store.BaseImage, project uuid.UUID) (bool, error) {
	if to.PausedAt != nil {
		return true, nil
	}
	broken, err := q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: to.Digest, Since: to.ResumedAt})
	if err != nil {
		return false, err
	}
	blamed, err := blameFor(ctx, q, broken)
	return blamed.on(project) >= pauseAfter, err
}

// pauseBroken stops automatic updates to a base image or builder that broke too many apps.
func (s *Server) pauseBroken(ctx context.Context, base store.BaseImage, action string) (bool, error) {
	broken, err := s.q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: base.Digest, Since: base.ResumedAt})
	if err != nil {
		return false, err
	}
	if blamed, err := blameFor(ctx, s.q, broken); err != nil || !blamed.everyone() {
		return false, err
	}
	names := make([]string, len(broken))
	for i, b := range broken {
		names[i] = b.Project + " / " + b.Environment + " / " + b.App
	}
	ev := audit.Event{Action: action, TargetType: "base_image", TargetID: base.Digest,
		Changes: map[string]any{"image": base.Image, "apps": len(broken), "broken": names, "automatic": true}}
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
	slog.WarnContext(ctx, "base images: paused automatic updates", "action", action, "image", base.Image, "digest", base.Digest, "apps", len(broken))
	return true, nil
}

// --- Settings ---

func baseUpdateMode(ctx context.Context, q *store.Queries, appID uuid.UUID) (store.AppBaseUpdate, error) {
	set, err := q.GetAppBaseUpdates(ctx, appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.AppBaseUpdate{AppID: appID, Mode: modeFixes, Rebuild: true}, nil
	}
	return set, err
}

type baseUpdateSettings struct {
	Mode string `json:"mode"` // fixes, every or manual
}

// setBaseUpdate chooses when an app moves to a new base image by itself. On an app that
// runs, the choice waits for a deploy.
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
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		return saveDelivery(ctx, q, locked, by, ev, func(d *render.Delivery) error {
			ev.Changes = map[string]any{"app": app.Name, "from": d.BaseUpdates.Mode, "to": req.Mode}
			d.BaseUpdates.Mode = req.Mode
			return nil
		})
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
	// StoppedProject is the project whose own apps broke, so only its updates stopped.
	StoppedProject string `json:"stoppedProject,omitempty"`
}

// getBaseImage shows the base image apps move to and the builder they're rebuilt with, and the
// apps each one broke. Each is null until an app was built with buildpacks.
func (s *Server) getBaseImage(w http.ResponseWriter, r *http.Request) {
	base, err := s.moveStatus(r.Context(), s.baseSource())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	builder, err := s.moveStatus(r.Context(), s.builderSource())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"baseImage": base, "builder": builder})
}

func (s *Server) moveStatus(ctx context.Context, source string) (*baseImageStatus, error) {
	base, err := s.q.GetBaseImage(ctx, source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	broken, err := s.q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: base.Digest, Since: base.ResumedAt})
	if err != nil {
		return nil, err
	}
	if broken == nil {
		broken = []store.BrokenByBaseRow{}
	}
	stopped := ""
	if blamed, err := blameFor(ctx, s.q, broken); err != nil {
		return nil, err
	} else if base.PausedAt == nil && blamed.project != uuid.Nil && blamed.apps >= pauseAfter {
		stopped = broken[0].Project
	}
	return &baseImageStatus{StoppedProject: stopped, Image: base.Image, Digest: shortDigest(base.Digest),
		CheckedAt: base.CheckedAt, ChangedAt: base.ChangedAt, PausedAt: base.PausedAt, Broken: broken}, nil
}

// resumeBaseUpdates lets apps move to a paused base image by themselves again. The ones it
// broke still skip it.
func (s *Server) resumeBaseUpdates(w http.ResponseWriter, r *http.Request) {
	ev, err := s.movesEvent(r.Context(), "base_update.resume", s.baseSource())
	if err == nil {
		err = s.audit.Mutate(r.Context(), ev, resumeMoves(r.Context(), s.baseSource(), "automatic base image updates aren't paused"))
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resumeRebuilds does the same for a paused builder.
func (s *Server) resumeRebuilds(w http.ResponseWriter, r *http.Request) {
	ev, err := s.movesEvent(r.Context(), "rebuild.resume", s.builderSource())
	if err == nil {
		err = s.audit.Mutate(r.Context(), ev, resumeMoves(r.Context(), s.builderSource(), "automatic rebuilds aren't paused"))
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) movesEvent(ctx context.Context, action, source string) (audit.Event, error) {
	base, err := s.q.GetBaseImage(ctx, source)
	return audit.Event{Action: action, TargetType: "base_image", TargetID: base.Digest, Changes: map[string]any{"image": base.Image}}, err
}

func resumeMoves(ctx context.Context, source, notPaused string) func(*store.Queries, *audit.Event) error {
	return func(q *store.Queries, _ *audit.Event) error {
		base, err := q.GetBaseImage(ctx, source)
		if err != nil {
			return err
		}
		broken, err := q.BrokenByBase(ctx, store.BrokenByBaseParams{Digest: base.Digest, Since: base.ResumedAt})
		if err != nil {
			return err
		}
		n, err := q.ResumeBaseImage(ctx, store.ResumeBaseImageParams{Source: source, Stopped: len(broken) >= pauseAfter})
		if err == nil && n == 0 {
			return conflict(notPaused)
		}
		return err
	}
}
