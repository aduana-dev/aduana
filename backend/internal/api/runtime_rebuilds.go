package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Automatic rebuilds. A new base image doesn't fix a language's runtime, such as Node: it's in
// another part of the image, and only building the app again brings a newer one. When newer
// buildpacks come out, the platform does that for the apps whose runtime has vulnerabilities.
//
// A rebuild builds the commit the app runs, and like a base image update it changes nothing
// else: edits nobody deployed stay pending. It can't be known beforehand whether it helps,
// since the repo may pin the runtime's version. So its image is scanned first, and only
// deploys when vulnerabilities are gone. From there on it goes as a base image update does: a
// few apps try new buildpacks first, and one that breaks goes back to the image it had.

const (
	buildKindRebuild = "rebuild"

	// maxRebuilds is how many apps of a cluster are rebuilt at once. A build takes far more of
	// a cluster than a base image update.
	maxRebuilds = 2
	// maxNamedFindings is how many vulnerabilities the audit log names.
	maxNamedFindings = 20
)

// patchesRunning tells whether a build replaces the image an app runs with one of the same
// commit, rather than bringing new code.
func patchesRunning(b store.Build) bool { return b.Kind != "build" }

// skipUpdate makes an app leave out, from its automatic updates, what one of them moved it to.
func skipUpdate(ctx context.Context, q *store.Queries, b store.Build, reason string) error {
	if b.Kind == buildKindRebuild {
		if b.MovedTo == "" {
			return nil
		}
		return q.SkipBuilder(ctx, store.SkipBuilderParams{AppID: b.AppID, Digest: b.MovedTo, Reason: reason})
	}
	return skipBase(ctx, q, b.AppID, b.BaseImage, reason)
}

// builderSource names the row in base_images that follows the configured builder.
func (s *Server) builderSource() string { return "builder:" + s.cfg.Buildpacks.Builder }

// checkBuilder reads which builder is current, once an hour.
func (s *Server) checkBuilder(ctx context.Context) error {
	builder := s.cfg.Buildpacks.Builder
	if builder == "" || !s.cfg.Scan.Enabled {
		return nil
	}
	return s.everyHour(ctx, s.builderSource(), func() error {
		auth, err := s.imageAuth(ctx, builder)
		if err != nil {
			return err
		}
		p, err := s.imagePlatforms(ctx, builder, auth)
		if err != nil {
			return err
		}
		row := store.SetBaseImageParams{Source: s.builderSource(), Image: builder, Digest: p.Digest, Digests: []string{p.Digest}, Arch: p.Arch}
		for _, d := range p.Images {
			row.Digests = append(row.Digests, d)
		}
		slices.Sort(row.Digests)
		return s.q.SetBaseImage(ctx, row)
	})
}

// buildSettings identifies the settings an app's repo is built with. A rebuild must not bring
// in ones that someone changed and hasn't built with yet.
func buildSettings(link store.RepoLink) string {
	raw, _ := json.Marshal([]any{link.GitConnectionID, link.Repo, link.BuildContext, linkOptions(link.BuildContext, link.BuildTarget, link.BuildArgs).BuildArgs,
		link.Builder, link.StaticSite, link.StaticScript, link.StaticOutput})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// runRebuilds does one round of automatic rebuilds.
func (s *Server) runRebuilds(ctx context.Context) error {
	if !s.cfg.Scan.Enabled {
		return nil // What a rebuild fixes can't be known
	}
	builder, err := s.q.GetBaseImage(ctx, s.builderSource())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if builder.PausedAt != nil {
		return nil
	}
	if paused, err := s.pauseBroken(ctx, builder, "rebuild.pause"); err != nil || paused {
		return err
	}
	apps, err := s.q.RebuildCandidates(ctx, store.RebuildCandidatesParams{Digests: builder.Digests, Digest: builder.Digest})
	if err != nil {
		return err
	}
	full := map[uuid.UUID]bool{}
	for _, a := range apps {
		if full[a.ClusterID] {
			continue
		}
		if err := s.autoRebuild(ctx, builder, a, full); errors.Is(err, errTrialsUnderWay) {
			return nil
		} else if err != nil && !errors.Is(err, audit.ErrNoChange) {
			if ctx.Err() != nil {
				return nil
			}
			slog.WarnContext(ctx, "rebuilds: queueing an app", "app", a.ID, "error", err)
		}
	}
	return nil
}

func (s *Server) autoRebuild(ctx context.Context, builder store.BaseImage, a store.RebuildCandidatesRow, full map[uuid.UUID]bool) error {
	ev := audit.Event{Action: "build.rebuild", TargetType: "app", TargetID: a.ID.String(), ProjectID: &a.ProjectID}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		room, err := s.roomToMove(ctx, q, builder, a.ClusterID, a.ProjectID, buildKindRebuild, maxRebuilds)
		if err != nil {
			return err
		}
		if !room {
			full[a.ClusterID] = true
			return audit.ErrNoChange
		}
		return s.queueRebuild(ctx, q, builder, a, ev)
	})
}

// queueRebuild queues a build of the commit an app runs with the current builder, unless
// something about the app changed since it was listed.
func (s *Server) queueRebuild(ctx context.Context, q *store.Queries, builder store.BaseImage, a store.RebuildCandidatesRow, ev *audit.Event) error {
	env, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: a.EnvironmentID, ProjectID: a.ProjectID})
	if err != nil {
		return err
	}
	app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: a.ID, EnvironmentID: a.EnvironmentID})
	if err != nil {
		return err
	}
	set, err := baseUpdateMode(ctx, q, app.ID)
	if err != nil {
		return err
	}
	if !rebuildsItself(set) || set.SkippedBuilder == builder.Digest || app.StoppedAt != nil || app.DeployedRevision == nil {
		return audit.ErrNoChange
	}
	img, err := q.AppDeployedImage(ctx, app.ID)
	if err != nil {
		return err
	}
	repo, digest, ok := pinnedImage(img.Image)
	if !ok {
		return audit.ErrNoChange
	}
	made, err := q.BuildOfImage(ctx, store.BuildOfImageParams{Digest: digest, AppID: app.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return audit.ErrNoChange
	}
	if err != nil {
		return err
	}
	link, err := q.GetRepoLink(ctx, app.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return audit.ErrNoChange
	}
	if err != nil {
		return err
	}
	if made.SettingsHash == "" || made.SettingsHash != buildSettings(link) {
		return audit.ErrNoChange // The next build of new code takes the new settings, and the fix
	}
	if open, err := q.OpenRebase(ctx, app.ID); err == nil {
		// One that waits for approval gives way: a rebuild brings the current base image too.
		if !open.Requested || open.MovedTo == builder.Digest {
			return audit.ErrNoChange
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	cluster, err := q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	reg, err := q.GetRegistry(ctx, cluster.ID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !strings.HasPrefix(repo, reg.Host+"/") {
		return audit.ErrNoChange
	}
	if err != nil {
		return err
	}
	found, err := q.RuntimeFindings(ctx, store.RuntimeFindingsParams{Subject: digest, AppID: app.ID})
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return audit.ErrNoChange
	}
	from, _, err := imageRepo(builder.Image)
	if err != nil {
		return err
	}
	// A tag of its own, as for a base image update: the image a rollback needs keeps its own.
	image := fmt.Sprintf("%s:%s-b%s-%s", repo, made.CommitSha[:min(12, len(made.CommitSha))], shortDigest(builder.Digest), uuid.NewString()[:8])
	b, err := q.CreateRebuild(ctx, store.CreateRebuildParams{AppID: app.ID, ClusterID: buildCluster(cluster), CommitSha: made.CommitSha, CommitMessage: made.CommitMessage,
		Image: image, RebasedFrom: repo + "@" + digest, BuilderImage: from + "@" + builder.Digest, SettingsHash: made.SettingsHash})
	if err != nil {
		return err
	}
	ev.Changes = map[string]any{"app": app.Name, "automatic": true, "build": b.ID, "commit": b.CommitSha, "builder": b.BuilderImage, "from": b.RebasedFrom,
		"vulnerabilities": len(found), "because": nameFindings(found)}
	return notifyAgent(ctx, q, agentEvent{Env: env.ID})
}

// nameFindings names the worst vulnerabilities, for the audit log.
func nameFindings(found []store.RuntimeFindingsRow) []string {
	var out []string
	for _, f := range found[:min(len(found), maxNamedFindings)] {
		out = append(out, fmt.Sprintf("%s in %s %s", f.RuleID, f.Package, f.Installed))
	}
	return out
}

// rebuildsItself tells whether an app's settings let the platform rebuild it. One set to
// manual only ever restarts when someone says so.
func rebuildsItself(set store.AppBaseUpdate) bool { return set.Rebuild && set.Mode != modeManual }

const (
	errNoGain       = "The new image has the same vulnerabilities in its runtime, so it wasn't deployed. The repo may ask for a version that has no fix."
	errRuntimeUnkno = "The new image doesn't say which runtime it has, so what it fixes can't be told and it wasn't deployed."
	errNotScanned   = "The new image couldn't be scanned, so what it fixes can't be told and it wasn't deployed."
	waitingForGain  = "The new image is being scanned to see what it fixes."
	errOptedOut     = "Automatic updates were turned off for this app meanwhile, so it wasn't deployed."
	// errSettingsChanged is why a rebuild isn't sent. It would try settings nobody deployed.
	errSettingsChanged = "The app's build settings changed before its rebuild started. The next build uses the new ones."
)

// rebuildGain decides whether a rebuild's image is worth deploying: only when it was scanned
// and vulnerabilities of the running image's runtime are gone from it.
func (s *Server) rebuildGain(ctx context.Context, q *store.Queries, b store.Build, digest string) (v gateVerdict, fixed []store.RuntimeFindingsRow, err error) {
	last, err := q.LatestImageScan(ctx, digest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return v, nil, err
	}
	if err == nil && busyScan(last.Status) {
		return hold(waitingForGain), nil, nil
	}
	if err != nil || last.Status == "failed" {
		if expected, err := q.BuildScanExpected(ctx, digest); err != nil || expected {
			return hold(waitingForGain), nil, err
		}
		slog.WarnContext(ctx, "rebuilds: an image wasn't scanned", "build", b.ID, "digest", digest, "error", last.Message)
		return refuse(errNotScanned), nil, nil
	}
	_, was, _ := pinnedImage(b.RebasedFrom)
	before, err := q.ImageRuntimes(ctx, was)
	if err != nil {
		return v, nil, err
	}
	after, err := q.ImageRuntimes(ctx, digest)
	if err != nil {
		return v, nil, err
	}
	// A runtime that isn't named has no findings, which looks as if they were all fixed.
	if len(before) > 0 && len(after) == 0 {
		return gateVerdict{gateDropped, errRuntimeUnkno}, nil, nil
	}
	found, err := q.RuntimeFindings(ctx, store.RuntimeFindingsParams{Subject: was, AppID: b.AppID})
	if err != nil {
		return v, nil, err
	}
	rows, err := q.StillInImage(ctx, digest)
	if err != nil {
		return v, nil, err
	}
	still := map[store.StillInImageRow]bool{}
	for _, r := range rows {
		still[r] = true
	}
	for _, f := range found {
		if !still[store.StillInImageRow{RuleID: f.RuleID, Package: f.Package}] {
			fixed = append(fixed, f)
		}
	}
	if len(fixed) == 0 {
		return gateVerdict{gateDropped, errNoGain}, nil, nil
	}
	return allow(), fixed, nil
}

// --- What the app shows ---

// runtimeView is what an app's panel shows about the vulnerabilities in its runtime. A rebuild
// needs scanning, so without it there's nothing to show.
type runtimeView struct {
	Fixes  int            `json:"fixes"` // Vulnerabilities newer buildpacks could fix
	Counts severityCounts `json:"counts"`
	// Runtimes are the packages that have them, such as Node.js 22.10.0.
	Runtimes []string `json:"runtimes"`
	// Update is the rebuild under way.
	Update *baseUpdateRun `json:"update,omitempty"`
	// Automatic says a rebuild comes by itself once newer buildpacks are out. When the app's
	// settings ask for that but it won't, Skipped says why the current ones are left out, or
	// Paused that they are for every app.
	Automatic bool   `json:"automatic"`
	Skipped   string `json:"skipped,omitempty"`
	Paused    bool   `json:"paused,omitempty"`
	// Failed says why the last rebuild didn't go out.
	Failed string `json:"failed,omitempty"`
}

// viewRuntime shows the vulnerabilities in the runtime of an app that aduana can rebuild. It
// is nil for any other app.
func (s *Server) viewRuntime(ctx context.Context, q *store.Queries, app store.App) (*runtimeView, error) {
	if !s.cfg.Scan.Enabled || app.DeployedRevision == nil {
		return nil, nil
	}
	link, err := q.GetRepoLink(ctx, app.ID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && link.Builder != builderBuildpacks {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := q.GetPREnvironmentOf(ctx, &app.EnvironmentID); err == nil {
		return nil, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	img, err := q.AppDeployedImage(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	made, err := q.BuildOfImage(ctx, store.BuildOfImageParams{Digest: img.Digest, AppID: app.ID})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && made.Builder != builderBuildpacks {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	found, err := q.RuntimeFindings(ctx, store.RuntimeFindingsParams{Subject: img.Digest, AppID: app.ID})
	if err != nil {
		return nil, err
	}
	v := &runtimeView{Fixes: len(found), Counts: severityCounts{}, Runtimes: []string{}}
	for _, f := range found {
		v.Counts[f.Severity]++
		if name := f.Package + " " + f.Installed; !slices.Contains(v.Runtimes, name) {
			v.Runtimes = append(v.Runtimes, name)
		}
	}
	open, err := q.OpenRebase(ctx, app.ID)
	if err == nil && open.Kind == buildKindRebuild {
		v.Update = openUpdate(open)
		return v, nil
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if len(found) == 0 {
		return v, nil
	}
	set, err := baseUpdateMode(ctx, q, app.ID)
	if err != nil {
		return nil, err
	}
	builder, err := q.GetBaseImage(ctx, s.builderSource())
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if rebuildsItself(set) {
		if builder.Digest != "" && set.SkippedBuilder == builder.Digest {
			v.Skipped = set.SkippedBuilderReason
		}
		if v.Paused, err = s.appStopped(ctx, q, app, builder); err != nil {
			return nil, err
		}
		v.Automatic = v.Skipped == "" && !v.Paused && app.StoppedAt == nil
	}
	last, err := q.LastRebase(ctx, store.LastRebaseParams{AppID: app.ID, Kind: buildKindRebuild, Running: img.Digest})
	if errors.Is(err, pgx.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	v.Failed = whyNotOut(last)
	return v, nil
}

// appStopped tells whether an app's automatic updates to a base image or builder are stopped,
// for everyone or for its project.
func (s *Server) appStopped(ctx context.Context, q *store.Queries, app store.App, to store.BaseImage) (bool, error) {
	if to.Digest == "" {
		return false, nil
	}
	env, err := q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		return false, err
	}
	return stoppedFor(ctx, q, to, env.ProjectID)
}

type rebuildSettings struct {
	Enabled bool `json:"enabled"`
}

// setAutomaticRebuild chooses whether the platform rebuilds an app by itself. On an app that
// runs, the choice waits for a deploy.
func (s *Server) setAutomaticRebuild(w http.ResponseWriter, r *http.Request) {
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
	var req rebuildSettings
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.rebuild.set", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		return saveDelivery(ctx, q, locked, by, ev, func(d *render.Delivery) error {
			ev.Changes = map[string]any{"app": app.Name, "from": d.BaseUpdates.Rebuild, "to": req.Enabled}
			d.BaseUpdates.Rebuild = req.Enabled
			return nil
		})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// updateNeverStarted is why an update no cluster picked up failed.
const updateNeverStarted = "The cluster wasn't connected, so the update didn't start."

// failBuild ends a build that the platform gives up on, on the record. It leaves alone one
// that ended meanwhile.
func (s *Server) failBuild(ctx context.Context, id uuid.UUID, message string, from ...string) error {
	ev := audit.Event{Action: "build.failed", TargetType: "build", TargetID: id.String()}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		b, err := q.GetBuildForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if !slices.Contains(from, b.Status) {
			return audit.ErrNoChange
		}
		envID, err := q.EnvironmentOfApp(ctx, b.AppID)
		if err != nil {
			return err
		}
		env, err := q.GetEnvironmentByID(ctx, envID)
		if err != nil {
			return err
		}
		ev.ProjectID = &env.ProjectID
		if ev.Changes, err = buildChanges(ctx, q, envID, b); err != nil {
			return err
		}
		note(ev, "reason", message)
		if err := q.FinishBuild(ctx, store.FinishBuildParams{ID: id, Status: buildFailed, Message: message}); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: envID})
	})
	if errors.Is(err, audit.ErrNoChange) {
		return nil
	}
	return err
}

// buildChanges is what the audit log says about a build, whoever started it.
func buildChanges(ctx context.Context, q *store.Queries, envID uuid.UUID, b store.Build) (map[string]any, error) {
	app, err := q.GetApp(ctx, store.GetAppParams{ID: b.AppID, EnvironmentID: envID})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"app": app.Name, "commit": b.CommitSha, "triggeredBy": b.TriggeredBy}
	switch b.Kind {
	case buildKindRebase:
		out["baseImageUpdate"] = true
	case buildKindRebuild:
		out["rebuild"] = true
	}
	if b.Automatic {
		out["automatic"] = true
	}
	return out, nil
}

// buildTimeout is how long a cluster may work on a build without finishing it.
const buildTimeout = 35 * time.Minute
