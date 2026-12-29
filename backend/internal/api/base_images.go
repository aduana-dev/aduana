package api

import (
	"context"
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
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/scan"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// Base image updates. An app built with buildpacks sits on a base image that holds its OS
// packages, and nothing else in the image depends on their versions. When a newer base image
// is published, it can replace the one under the app without building the app again: a
// rebase. The platform watches for new base images, works out which of an app's
// vulnerabilities one fixes, and runs the rebase as a build of its own kind, so scans, the
// security gate, approvals, deploy steps and rollbacks all apply to it.

const (
	buildKindRebase = "rebase"

	// minRebaseAgent is the first agent that can put a newer base image under an app.
	minRebaseAgent = "0.18.0"

	baseCheckEvery = time.Hour
	// baseCheckRetry is how soon a check that failed is tried again.
	baseCheckRetry = 10 * time.Minute
	baseCheckTick  = time.Minute
)

// --- Watching for new base images ---

// baseSource names the row in base_images that this installation's configuration means.
func (s *Server) baseSource() string {
	if b := s.cfg.Buildpacks.BaseImage; b != "" {
		return b
	}
	return s.cfg.Buildpacks.Builder
}

// RunBaseImages looks for new base images, and moves apps to them, until ctx ends.
func (s *Server) RunBaseImages(ctx context.Context) {
	t := time.NewTicker(baseCheckTick)
	defer t.Stop()
	for {
		s.tick(ctx, "base_images", func(ctx context.Context) {
			if err := s.checkBaseImage(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "base images: checking for a new one", "source", s.baseSource(), "error", err)
			}
			if err := s.checkBuilder(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "rebuilds: checking for a new builder", "builder", s.cfg.Buildpacks.Builder, "error", err)
			}
			if err := s.runBaseUpdates(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "base images: updating apps", "error", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// checkBaseImage reads which base image is current, once an hour, and has a new one scanned.
// Nothing is asked of any registry until an app was built with buildpacks.
func (s *Server) checkBaseImage(ctx context.Context) error {
	source := s.baseSource()
	if source == "" {
		return nil
	}
	if err := s.everyHour(ctx, source, func() error { return s.lookUpBaseImage(ctx, source) }); err != nil {
		return err
	}
	return s.scanBaseImage(ctx, source)
}

// everyHour runs a check of an image in base_images, on one replica at a time and only once
// an app was built with buildpacks. One that fails is tried again sooner.
func (s *Server) everyHour(ctx context.Context, source string, check func() error) error {
	if used, err := s.q.BuildpacksInUse(ctx); err != nil || !used {
		return err
	}
	_, err := s.q.ClaimBaseCheck(ctx, store.ClaimBaseCheckParams{Source: source, EverySeconds: int32(baseCheckEvery / time.Second)})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := check(); err != nil {
		retry := store.RetryBaseCheckParams{Source: source, ElapsedSeconds: int32((baseCheckEvery - baseCheckRetry) / time.Second)}
		return errors.Join(err, s.q.RetryBaseCheck(ctx, retry))
	}
	return nil
}

func (s *Server) lookUpBaseImage(ctx context.Context, source string) error {
	image := s.cfg.Buildpacks.BaseImage
	if image == "" {
		var err error
		if image, err = s.builderBaseImage(ctx); err != nil {
			return fmt.Errorf("reading which base image the builder uses: %w", err)
		}
	}
	auth, err := s.imageAuth(ctx, image)
	if err != nil {
		return err
	}
	p, err := s.imagePlatforms(ctx, image, auth)
	if err != nil {
		return err
	}
	row := store.SetBaseImageParams{Source: source, Image: image, Digest: p.Digest, Digests: []string{p.Digest}, ScanDigest: p.Digest, Arch: p.Arch}
	// One platform is scanned for all: they hold the same packages at the same versions.
	for _, arch := range []string{"amd64", "arm64"} {
		if d, ok := p.Images[arch]; ok {
			row.ScanDigest = d
			break
		}
	}
	for _, d := range p.Images {
		row.Digests = append(row.Digests, d)
		if row.ScanDigest == p.Digest {
			row.ScanDigest = d
		}
	}
	slices.Sort(row.Digests)
	return errors.Join(s.q.SetBaseImage(ctx, row), s.q.DropOldBaseImages(ctx, []string{source, s.builderSource()}))
}

// builderBaseImage is the base image the configured builder names.
func (s *Server) builderBaseImage(ctx context.Context) (string, error) {
	builder := s.cfg.Buildpacks.Builder
	auth, err := s.imageAuth(ctx, builder)
	if err != nil {
		return "", err
	}
	labels, err := s.imageLabels(ctx, builder, auth)
	if err != nil {
		return "", err
	}
	var meta struct {
		Images []struct {
			Image string `json:"image"`
		} `json:"images"`
		Stack struct {
			RunImage struct {
				Image string `json:"image"`
			} `json:"runImage"`
		} `json:"stack"`
	}
	if err := json.Unmarshal([]byte(labels["io.buildpacks.builder.metadata"]), &meta); err != nil {
		return "", fmt.Errorf("%s isn't a builder: %w", builder, err)
	}
	if len(meta.Images) > 0 && meta.Images[0].Image != "" {
		return meta.Images[0].Image, nil
	}
	if meta.Stack.RunImage.Image == "" {
		return "", fmt.Errorf("%s names no base image", builder)
	}
	return meta.Stack.RunImage.Image, nil
}

// scanBaseImage has the current base image scanned, unless that's done or under way.
func (s *Server) scanBaseImage(ctx context.Context, source string) error {
	if !s.cfg.Scan.Enabled {
		return nil
	}
	base, err := s.q.GetBaseImage(ctx, source)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if needs, err := s.q.NeedsBaseScan(ctx, base.ScanDigest); err != nil || !needs {
		return err
	}
	c, err := s.q.BaseScanCluster(ctx)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !canScan(c.AgentVersion) {
		return nil // Tried again once such a cluster is connected
	}
	if err != nil {
		return err
	}
	repo, _, err := imageRepo(base.Image)
	if err != nil {
		return err
	}
	if err := s.q.QueueImageScan(ctx, store.QueueImageScanParams{ID: uuid.New(), Subject: base.ScanDigest, ClusterID: &c.ID, Image: repo + "@" + base.ScanDigest}); err != nil {
		return err
	}
	s.kickScans()
	return nil
}

// --- Comparing an app with the current base image ---

// What an app's base image is, next to the current one.
const (
	baseCurrent   = "current"
	baseChecking  = "checking"  // The new base image is still being scanned
	baseAvailable = "available" // An update can go under the app as it is
	baseRebuild   = "rebuild"   // The new one is another OS version, so the app must be built again
)

type severityCounts map[string]int64

// baseUpdateView is what the app's panel shows about its base image.
type baseUpdateView struct {
	Status string `json:"status"` // current, checking, available or rebuild
	// Compared is false when what the update fixes isn't known, such as without scanning.
	Compared bool           `json:"compared"`
	Fixes    int            `json:"fixes"`  // Vulnerabilities the update takes away
	Adds     int32          `json:"adds"`   // Vulnerabilities the newer packages have and the old ones didn't
	Target   string         `json:"target"` // The base image to move to, shortened: a new one is a new update
	Counts   severityCounts `json:"counts"`
	// Update is the one under way.
	Update *baseUpdateRun `json:"update,omitempty"`
	// Automatic says the update comes by itself. When the app's settings ask for that but it
	// won't, Skipped says why this one is left out, or Paused that it is for every app.
	Automatic bool   `json:"automatic"`
	Skipped   string `json:"skipped,omitempty"`
	Paused    bool   `json:"paused,omitempty"`
	// Failed says why the last try to update this same image didn't go out.
	Failed string `json:"failed,omitempty"`
	// RebuildID is the build to run again when a rebuild is needed; unset when the app
	// isn't built from a repo.
	RebuildID *uuid.UUID `json:"rebuildId,omitempty"`
}

type baseUpdateRun struct {
	BuildID uuid.UUID `json:"buildId"`
	Kind    string    `json:"kind"`  // rebase, or rebuild, which brings the current base image too
	State   string    `json:"state"` // updating, scanning or approval
}

// appBase is an app's running image compared with the current base image.
type appBase struct {
	status   string
	compared bool
	fixes    []store.BaseUpdateFixesRow
	adds     int32
	running  string // The running image, as repo@sha256:...
	digest   string
	build    store.Build     // The build that made it
	base     store.BaseImage // The base image to move to
}

// compareBase compares the image an app runs with the current base image. It returns nil when
// there's nothing to compare: the app isn't running, buildpacks didn't make its image, it's
// a copy for a pull request, or no base image is known yet.
func (s *Server) compareBase(ctx context.Context, q *store.Queries, app store.App) (*appBase, error) {
	if app.DeployedRevision == nil {
		return nil, nil
	}
	img, err := q.AppDeployedImage(ctx, app.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	repo, digest, ok := pinnedImage(img.Image)
	if !ok {
		return nil, nil
	}
	b, err := q.BuildOfImage(ctx, store.BuildOfImageParams{Digest: digest, AppID: app.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_, used, ok := pinnedImage(b.BaseImage)
	if b.Builder != builderBuildpacks || !ok {
		return nil, nil
	}
	// A pull request's environment is short-lived, and its next build brings a new base.
	if _, err := q.GetPREnvironmentOf(ctx, &app.EnvironmentID); err == nil {
		return nil, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	base, err := q.GetBaseImage(ctx, s.baseSource())
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := &appBase{status: baseAvailable, running: repo + "@" + digest, digest: digest, build: b, base: base}
	if slices.Contains(base.Digests, used) {
		out.status, out.compared = baseCurrent, true
		return out, nil
	}
	if !s.cfg.Scan.Enabled {
		return out, nil // The tool that makes the update checks the OS by itself
	}
	mine, err := imageFacts(ctx, q, digest)
	if err != nil {
		return nil, err
	}
	theirs, err := imageFacts(ctx, q, base.ScanDigest)
	if err != nil {
		return nil, err
	}
	if theirs.Os == "" {
		scan, err := q.LatestImageScan(ctx, base.ScanDigest)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && busyScan(scan.Status) {
			out.status = baseChecking
		} else if err != nil {
			return nil, err
		}
		return out, nil
	}
	if mine.Os == "" {
		return out, nil
	}
	out.compared = true
	// Another OS version can't go under what was compiled for this one, and an image made
	// for one architecture can't go under another's.
	if mine.Os != theirs.Os || base.Arch != "" && mine.Arch != "" && base.Arch != mine.Arch {
		out.status = baseRebuild
		return out, nil
	}
	if out.fixes, err = q.BaseUpdateFixes(ctx, store.BaseUpdateFixesParams{Subject: digest, Base: base.ScanDigest}); err != nil {
		return nil, err
	}
	out.adds, err = q.BaseUpdateAdds(ctx, store.BaseUpdateAddsParams{Subject: digest, Base: base.ScanDigest})
	return out, err
}

func imageFacts(ctx context.Context, q *store.Queries, digest string) (store.ImageFactsRow, error) {
	f, err := q.ImageFacts(ctx, digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ImageFactsRow{}, nil
	}
	return f, err
}

// getBaseUpdate shows how an app's base image stands. The answer is null for an app that has
// no base image aduana can update.
func (s *Server) getBaseUpdate(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view, err := s.viewBaseUpdate(r.Context(), s.q, app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	saved, err := savedDelivery(r.Context(), s.q, app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	set := saved.BaseUpdates
	runtime, err := s.viewRuntime(r.Context(), s.q, app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"baseImage": view, "mode": set.Mode, "runtime": runtime, "rebuild": set.Rebuild})
}

func (s *Server) viewBaseUpdate(ctx context.Context, q *store.Queries, app store.App) (*baseUpdateView, error) {
	b, err := s.compareBase(ctx, q, app)
	if err != nil || b == nil {
		return nil, err
	}
	v := &baseUpdateView{Status: b.status, Compared: b.compared, Fixes: len(b.fixes), Adds: b.adds, Target: shortDigest(b.base.Digest), Counts: severityCounts{}}
	for _, f := range b.fixes {
		v.Counts[f.Severity]++
	}
	open, err := q.OpenRebase(ctx, app.ID)
	if err == nil {
		v.Update = openUpdate(open)
		return v, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	set, err := baseUpdateMode(ctx, q, app.ID)
	if err != nil {
		return nil, err
	}
	if b.wantedBy(set.Mode) {
		if set.SkippedDigest == b.base.Digest {
			v.Skipped = set.SkippedReason
		}
		if v.Paused, err = s.appStopped(ctx, q, app, b.base); err != nil {
			return nil, err
		}
		v.Automatic = v.Skipped == "" && !v.Paused && app.StoppedAt == nil
	}
	switch b.status {
	case baseRebuild:
		id, err := q.BuildOfCommit(ctx, store.BuildOfCommitParams{AppID: app.ID, CommitSha: b.build.CommitSha})
		if err == nil {
			v.RebuildID = &id
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	case baseAvailable:
		last, err := q.LastRebase(ctx, store.LastRebaseParams{AppID: app.ID, Kind: buildKindRebase, Running: b.digest})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && last.MovedTo != b.base.Digest {
			break
		}
		if err != nil {
			return nil, err
		}
		v.Failed = whyNotOut(last)
	}
	return v, nil
}

func openUpdate(open store.OpenRebaseRow) *baseUpdateRun {
	out := &baseUpdateRun{BuildID: open.ID, Kind: open.Kind, State: "updating"}
	if open.Gate == "waiting" {
		out.State = "scanning"
	} else if open.Requested {
		out.State = "approval"
	}
	return out
}

// whyNotOut says why an update's image wasn't deployed, or "" when it was.
func whyNotOut(last store.LastRebaseRow) string {
	switch {
	case last.Status == buildFailed:
		return last.Message
	case last.Gate == "blocked" || last.Outcome == outcomeNoGain:
		return last.GateMessage
	}
	return ""
}

// target is the base image to move to, by digest.
func (b *appBase) target() string {
	repo, _, err := imageRepo(b.base.Image)
	if err != nil {
		return ""
	}
	return repo + "@" + b.base.Digest
}

// --- Running an update ---

// startBaseUpdate puts the current base image under the image an app runs.
func (s *Server) startBaseUpdate(w http.ResponseWriter, r *http.Request) {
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
	var b store.Build
	ev := audit.Event{Action: "build.rebase", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		b, err = s.queueRebase(ctx, q, env, id, &by, false, ev)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"buildId": b.ID})
}

// queueRebase queues an update of an app's base image. Only what the app runs is patched:
// changes saved but not deployed stay as they are.
func (s *Server) queueRebase(ctx context.Context, q *store.Queries, env store.Environment, appID uuid.UUID, by *uuid.UUID, automatic bool, ev *audit.Event) (store.Build, error) {
	var none store.Build
	if _, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID}); err != nil {
		return none, err
	}
	app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: appID, EnvironmentID: env.ID})
	if err != nil {
		return none, err
	}
	b, err := s.compareBase(ctx, q, app)
	if err != nil {
		return none, err
	}
	switch {
	case b == nil:
		return none, conflict(app.Name + " has no base image that can be updated")
	case b.status == baseCurrent:
		return none, conflict(app.Name + " already runs on the latest base image")
	case b.status == baseChecking:
		return none, conflict("the new base image is still being checked. Try again in a few minutes")
	case b.status == baseRebuild:
		return none, conflict(fmt.Sprintf("the new base image is another OS version, so %s must be built again to move to it", app.Name))
	case app.StoppedAt != nil:
		return none, conflict(fmt.Sprintf("%s is shut down. Start it first", app.Name))
	}
	if open, err := q.OpenRebase(ctx, app.ID); err == nil {
		// One waiting for approval gives way to a newer base image.
		if !open.Requested || open.MovedTo == b.base.Digest || automatic && open.Kind == buildKindRebuild {
			return none, conflict(app.Name + "'s base image is already being updated")
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}
	cluster, err := q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return none, err
	}
	reg, err := q.GetRegistry(ctx, cluster.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, conflict("this cluster has no registry yet")
	}
	if err != nil {
		return none, err
	}
	repo, _, _ := pinnedImage(b.running)
	if !strings.HasPrefix(repo, reg.Host+"/") {
		return none, conflict(fmt.Sprintf("%s's image is in another registry than the one its cluster uses now. Build it again to update its base image", app.Name))
	}
	builds, err := q.GetCluster(ctx, buildCluster(cluster))
	if err != nil {
		return none, err
	}
	if !agentAtLeast(builds.AgentVersion, minRebaseAgent) {
		return none, conflict(rebaseNeedsAgent(builds.Name))
	}
	// Each update gets a tag of its own. Were one reused, the image a rollback needs would
	// lose its tag, and the registry would remove it.
	image := fmt.Sprintf("%s:%s-r%s-%s", repo, b.build.CommitSha[:min(12, len(b.build.CommitSha))], shortDigest(b.base.Digest), uuid.NewString()[:8])
	changes := map[string]any{"app": app.Name, "commit": b.build.CommitSha, "baseImage": b.target()}
	if b.compared {
		changes["fixes"] = len(b.fixes)
	}
	if automatic {
		changes["automatic"] = true
	}
	ev.Changes = changes
	out, err := q.CreateRebase(ctx, store.CreateRebaseParams{AppID: app.ID, ClusterID: builds.ID, CommitSha: b.build.CommitSha, CommitMessage: b.build.CommitMessage,
		Image: image, TriggeredBy: by, RebasedFrom: b.running, BuilderImage: b.build.BuilderImage, BaseImage: b.target(), Automatic: automatic, Runtimes: b.build.Runtimes, SettingsHash: b.build.SettingsHash})
	if err != nil {
		return none, err
	}
	if err := keepBuildTrace(ctx, q, &out); err != nil {
		return none, err
	}
	return out, notifyAgent(ctx, q, agentEvent{Env: env.ID})
}

func rebaseNeedsAgent(cluster string) string {
	return fmt.Sprintf("updating a base image needs the build cluster's agent at version %s or later. Ask an admin to upgrade %s", minRebaseAgent, cluster)
}

// sendRebase signs a rebase for the cluster that runs it, and seals the logins to its agent.
func (s *Server) sendRebase(ctx context.Context, clusterID uuid.UUID, b store.Build) error {
	envID, err := s.q.EnvironmentOfApp(ctx, b.AppID)
	if err != nil {
		return err
	}
	env, err := s.q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return err
	}
	reg, err := s.q.GetRegistry(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	config, err := s.registryConfig(ctx, reg)
	if err != nil {
		return err
	}
	cluster, err := s.q.GetCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	if !agentAtLeast(cluster.AgentVersion, minRebaseAgent) {
		return buildRefused(rebaseNeedsAgent(cluster.Name))
	}
	// Only a base image whose OS was compared may come from an address the app's image
	// doesn't name. Otherwise the tool decides.
	checked := false
	if app, err := s.q.GetApp(ctx, store.GetAppParams{ID: b.AppID, EnvironmentID: env.ID}); err != nil {
		return err
	} else if c, err := s.compareBase(ctx, s.q, app); err != nil {
		return err
	} else if c != nil {
		checked = c.compared && c.status == baseAvailable && c.running == b.RebasedFrom && c.target() == b.BaseImage
	}
	tool := s.pinImage(ctx, s.cfg.Buildpacks.Rebaser)
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(&agentv1.RebasePayload{
		BuildId: b.ID.String(), ClusterId: clusterID.String(), FromImage: b.RebasedFrom, Image: b.Image, BaseImage: b.BaseImage,
		ToolImage: tool, InsecureRegistry: reg.Insecure, BaseChecked: checked,
	})
	if err != nil {
		return err
	}
	digest, sig := s.keys.SignRebase(raw)

	values := map[string][]byte{}
	logins, err := s.imageLogins(ctx, b.BaseImage)
	if err != nil {
		return err
	}
	if values["registry_config"], err = withLogins(config, logins); err != nil {
		return err
	}
	pull, err := s.imageLogins(ctx, s.cfg.Buildpacks.Rebaser)
	if err != nil {
		return err
	}
	if len(pull) > 0 {
		if values["pull_config"], err = withLogins(nil, pull); err != nil {
			return err
		}
	}
	files, _, err := s.packageFiles(ctx)
	if err != nil {
		return err
	}
	if ca, ok := files["ca.pem"]; ok {
		values["ca.pem"] = ca // The registry's authority. Package logins stay behind.
	}
	toSeal, err := proto.Marshal(&agentv1.SecretValues{Values: values})
	if err != nil {
		return err
	}
	sealed, sealSig, err := s.keys.SealFor(cluster.AgentSealingKey, digest, toSeal)
	if err != nil {
		return err
	}
	return s.hub.send(ctx, clusterID, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StartRebase{StartRebase: &agentv1.StartRebase{
		Payload: raw, Signature: sig, Secrets: &agentv1.SealedSecrets{Sealed: sealed, Signature: sealSig},
	}}})
}

// scanRebase queues the scan of a rebase's image, on the app's cluster. Its Job doesn't scan
// it as a build's does. The same update of the same image makes the same digest, which may
// have been scanned before.
func (s *Server) scanRebase(ctx context.Context, q *store.Queries, env store.Environment, b store.Build, digest string) error {
	if !s.cfg.Scan.Enabled {
		return nil
	}
	if last, err := q.LatestImageScan(ctx, digest); err == nil && last.Status != "failed" {
		return nil
	} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	repo, _, err := imageRepo(b.Image)
	if err != nil {
		return err
	}
	return q.CreateBuildScan(ctx, store.CreateBuildScanParams{ID: uuid.New(), Subject: digest, BuildID: &b.ID, ClusterID: &env.ClusterID, Image: repo + "@" + digest})
}

// rebasedImage is the image a rebase made, by digest.
func rebasedImage(b store.Build, digest string) string {
	repo, _, err := imageRepo(b.Image)
	if err != nil {
		return ""
	}
	return repo + "@" + digest
}

// errMoved is why a rebase is dropped: it would undo the newer deploy.
const errMoved = "Another image was deployed in the meantime, so this update was dropped."

// deployRebaseGated deploys the image of a rebase or a rebuild once the app's security gate
// lets it through. It is dropped when the app no longer runs the image it was made from, and
// a rebuild also when it fixed nothing. ev records what became of it.
func (s *Server) deployRebaseGated(ctx context.Context, q *store.Queries, envID uuid.UUID, b store.Build, digest string, ev *audit.Event) (gateVerdict, error) {
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return gateVerdict{}, err
	}
	locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
	if err != nil {
		return gateVerdict{}, err
	}
	app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: b.AppID, EnvironmentID: envID})
	if err != nil {
		return gateVerdict{}, err
	}
	if still, err := stillRuns(ctx, q, app, b.RebasedFrom); err != nil {
		return gateVerdict{}, err
	} else if !still {
		return dropUpdate(ctx, q, b, errMoved, ev)
	}
	// Whoever turned them off while this one was under way expects no restart.
	if b.Automatic {
		set, err := baseUpdateMode(ctx, q, app.ID)
		if err != nil {
			return gateVerdict{}, err
		}
		if set.Mode == modeManual || b.Kind == buildKindRebuild && !rebuildsItself(set) {
			return dropUpdate(ctx, q, b, errOptedOut, ev)
		}
	}
	v, err := s.gateBuild(ctx, q, locked, app, b, rebasedImage(b, digest))
	if err != nil {
		return v, err
	}
	if v.passed() && b.Kind == buildKindRebuild {
		gain, fixed, err := s.rebuildGain(ctx, q, b, digest)
		if err != nil {
			return gain, err
		}
		switch gain.state {
		case gateDropped:
			if _, err := q.SetRebaseOutcome(ctx, store.SetRebaseOutcomeParams{ID: b.ID, Outcome: outcomeNoGain}); err != nil {
				return gain, err
			}
			return dropUpdate(ctx, q, b, gain.message, ev)
		case gateWait:
			return gain, q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: "waiting", Message: gain.message})
		case gateBlock:
			if err := q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: "blocked", Message: truncate(gain.message, 1000)}); err != nil {
				return gain, err
			}
			if run, err := q.BuildRun(ctx, &b.ID); err == nil {
				if err := finishRun(ctx, q, run.ID, runFailed, gain.message); err != nil {
					return gain, err
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return gain, err
			}
			v = gain
		default:
			if err := q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: "passed", Message: v.message}); err != nil {
				return v, err
			}
			note(ev, "vulnerabilitiesFixed", len(fixed))
			note(ev, "fixed", nameFindings(fixed))
		}
	}
	if v.state == gateBlock {
		note(ev, "outcome", "blocked")
		note(ev, "reason", v.message)
		return v, skipUpdate(ctx, q, b, skipBlocked)
	}
	if !v.passed() {
		return v, nil
	}
	if needsUpdateApproval(locked, b.Kind) {
		note(ev, "approval", "requested")
		return v, requestRebase(ctx, q, locked, app, b, ev)
	}
	note(ev, "deployed", true)
	_, err = s.shipRebase(ctx, q, locked, app, b, digest, b.TriggeredBy)
	return v, err
}

// note adds to what an audit event says changed.
func note(ev *audit.Event, key string, value any) {
	changes, _ := ev.Changes.(map[string]any)
	if changes == nil {
		changes = map[string]any{}
	}
	changes[key] = value
	ev.Changes = changes
}

// dropUpdate ends a rebase or rebuild whose image won't be deployed.
func dropUpdate(ctx context.Context, q *store.Queries, b store.Build, why string, ev *audit.Event) (gateVerdict, error) {
	v := gateVerdict{gateDropped, why}
	note(ev, "outcome", "dropped")
	note(ev, "reason", why)
	if err := q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: "dropped", Message: why}); err != nil {
		return v, err
	}
	run, err := q.BuildRun(ctx, &b.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	return v, finishRun(ctx, q, run.ID, runSuperseded, why)
}

// needsUpdateApproval tells whether an update of a kind waits for approval in an environment.
// Going without it is only for base images: a rebuild runs the app's build again, which can
// bring in newer libraries.
func needsUpdateApproval(env store.Environment, kind string) bool {
	return env.RequireApproval && (env.ApproveBaseUpdates || kind == buildKindRebuild)
}

// stillRuns tells whether an app runs an image, given by digest.
func stillRuns(ctx context.Context, q *store.Queries, app store.App, image string) (bool, error) {
	if app.DeployedRevision == nil {
		return false, nil
	}
	img, err := q.AppDeployedImage(ctx, app.ID)
	if err != nil {
		return false, err
	}
	_, want, ok := pinnedImage(image)
	return ok && img.Digest == want, nil
}

// requestRebase asks for approval to deploy a rebase, in place of an earlier one.
func requestRebase(ctx context.Context, q *store.Queries, env store.Environment, app store.App, b store.Build, ev *audit.Event) error {
	withdrawn, err := q.StaleRebaseRequests(ctx, &app.ID)
	if err != nil {
		return err
	}
	if len(withdrawn) > 0 {
		note(ev, "withdrawnRequests", withdrawn)
	}
	summary := "Update the base image of " + app.Name
	if b.Kind == buildKindRebuild {
		summary = "Rebuild " + app.Name + " to fix vulnerabilities in its language runtime"
	}
	id := app.ID
	if _, err := q.CreateDeployRequest(ctx, store.CreateDeployRequestParams{EnvironmentID: env.ID, AppID: &id, BuildID: &b.ID,
		Fingerprint: "rebase:" + b.ID.String(), Summary: summary, RequestedBy: b.TriggeredBy}); err != nil {
		return err
	}
	if err := awaitApproval(ctx, q, app.ID, b.ID, true); err != nil {
		return err
	}
	return notifyAgent(ctx, q, agentEvent{Env: env.ID})
}

// shipRebase deploys the settings an app runs now, on the image a rebase made.
func (s *Server) shipRebase(ctx context.Context, q *store.Queries, env store.Environment, app store.App, b store.Build, digest string, by *uuid.UUID) (store.Bundle, error) {
	message := "Base image update"
	if b.Kind == buildKindRebuild {
		message = "Automatic rebuild"
	}
	return s.shipOnImage(ctx, q, env, app, rebasedImage(b, digest), by, message, runOpts{kind: kindDeploy, buildID: &b.ID})
}

// shipOnImage deploys the settings an app runs now on another image of the same code. Changes
// saved but not deployed stay pending: they are put on top again, on that image. Callers hold
// the Environment lock and have checked what the app runs.
func (s *Server) shipOnImage(ctx context.Context, q *store.Queries, env store.Environment, app store.App, image string, by *uuid.UUID, message string, opts runOpts) (store.Bundle, error) {
	return s.shipBuilt(ctx, q, env, app, image, builderBuildpacks, true, by, message, opts)
}

// shipBuilt is shipOnImage for an image any builder made. With keepOther, saved changes that
// name another image than the running one keep it; otherwise they move to this one too.
func (s *Server) shipBuilt(ctx context.Context, q *store.Queries, env store.Environment, app store.App, image, builder string, keepOther bool, by *uuid.UUID, message string, opts runOpts) (store.Bundle, error) {
	var none store.Bundle
	running, err := q.GetRevision(ctx, store.GetRevisionParams{AppID: app.ID, Number: *app.DeployedRevision})
	if err != nil {
		return none, err
	}
	next, was, err := onImage(running.Spec, "", image, builder)
	if err != nil {
		return none, err
	}
	var edits *store.AppRevision
	if app.LatestRevision != *app.DeployedRevision {
		r, err := q.GetRevision(ctx, store.GetRevisionParams{AppID: app.ID, Number: app.LatestRevision})
		if err != nil {
			return none, err
		}
		edits = &r
	}
	// The running revision's secrets come along as they are: a new value someone saved but
	// didn't deploy is one of those pending changes.
	app.LatestRevision++
	if err := q.CreateRevision(ctx, store.CreateRevisionParams{AppID: app.ID, Number: app.LatestRevision, Spec: next, Secrets: running.Secrets, CreatedBy: by}); err != nil {
		return none, err
	}
	if err := q.SetLatestRevision(ctx, store.SetLatestRevisionParams{ID: app.ID, LatestRevision: app.LatestRevision}); err != nil {
		return none, err
	}
	bundle, err := s.shipAppAs(ctx, q, env, app, by, message, opts)
	if err != nil {
		return none, err
	}
	if edits == nil {
		return bundle, reconcileApp(ctx, q, app.ID, by)
	}
	if !keepOther {
		was = ""
	}
	raw, _, err := onImage(edits.Spec, was, image, builder) // Unless the edit is another image, which stays
	if err != nil {
		return none, err
	}
	return bundle, newRevisionBy(ctx, q, app.ID, app.LatestRevision+1, raw, edits.CreatedBy)
}

// onImage puts saved settings on an image that aduana built, and says which one they had.
// With only, settings on any other image are left as they are.
func onImage(raw []byte, only, image, builder string) (out []byte, was string, err error) {
	var spec render.AppSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, "", err
	}
	was = spec.Image
	if only != "" && was != only {
		return raw, was, nil
	}
	spec.Image, spec.ImageBuilder = image, imageBuilder(builder)
	out, err = json.Marshal(spec)
	return out, was, err
}

// imageBuilder is what a spec keeps about how its image was built: only buildpacks change how
// it starts.
func imageBuilder(builder string) string {
	if builder == builderBuildpacks {
		return builderBuildpacks
	}
	return ""
}

// approveRebase ships a rebase someone approved. It reports false when the app moved to
// another image since, which makes the request stale.
func (s *Server) approveRebase(ctx context.Context, q *store.Queries, env store.Environment, req store.DeployRequest, bundle *store.Bundle) (bool, error) {
	b, err := q.GetBuildByID(ctx, *req.BuildID)
	if err != nil {
		return false, err
	}
	app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: b.AppID, EnvironmentID: env.ID})
	if err != nil {
		return false, err
	}
	if still, err := stillRuns(ctx, q, app, b.RebasedFrom); err != nil || !still {
		return false, err
	}
	*bundle, err = s.shipRebase(ctx, q, env, app, b, b.ImageDigest, req.RequestedBy)
	return true, err
}

// --- The gate and the findings ---

// inherited are the open findings that the image of a rebase or a rebuild has in common with
// the image it replaces. They're no reason to refuse it: that would keep the worse image
// running. It is nil for any other image. A rebase replaces the OS packages only, so what it
// didn't touch is inherited even when it was published after the running image was last
// checked. A rebuild can bring in newer libraries, so there each finding has to be the same.
func inherited(ctx context.Context, q *store.Queries, appID uuid.UUID, digest string) (func(store.OpenFindingsRow) bool, error) {
	running, err := q.RebasedFromRunning(ctx, store.RebasedFromRunningParams{AppID: appID, Digest: digest})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.SameInImage(ctx, store.SameInImageParams{Subject: digest, Other: running.Running})
	if err != nil {
		return nil, err
	}
	same := map[store.SameInImageRow]bool{}
	for _, r := range rows {
		same[r] = true
	}
	return func(f store.OpenFindingsRow) bool {
		return running.Kind == buildKindRebase && f.Kind == "vulnerability" && f.Origin != "" && f.Origin != "os" ||
			same[store.SameInImageRow{Kind: f.Kind, RuleID: f.RuleID, Package: f.Package, Installed: f.Installed}]
	}, nil
}

// What fixes a finding of an image that buildpacks made.
const (
	fixedByBaseUpdate = "base_update" // The base image update on offer
	fixedByBase       = "base"        // A later base image
	fixedByRebuild    = "rebuild"     // Building again, with newer buildpacks
	fixedByApp        = "app"         // A change to the app's own dependencies
	fixedByVersion    = "version"     // Another version of the runtime, which the app's repo chooses
)

// explainFindings adds what fixes each finding, for an image that buildpacks made, and which
// ones the app's gate passes over although they're severe enough.
func (s *Server) explainFindings(ctx context.Context, app store.App, digest string, views []findingView) error {
	g, err := s.activeGate(ctx, s.q, app.ID)
	if err != nil {
		return err
	}
	b, err := s.q.BuildOfImage(ctx, store.BuildOfImageParams{Digest: digest, AppID: app.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	buildpacks := err == nil && b.Builder == builderBuildpacks
	type key struct{ rule, pkg, installed string }
	offered := map[key]bool{}
	if buildpacks {
		base, err := s.compareBase(ctx, s.q, app)
		if err != nil {
			return err
		}
		if base != nil && base.digest == digest {
			for _, f := range base.fixes {
				offered[key{f.RuleID, f.Package, f.Installed}] = true
			}
		}
	}
	for i := range views {
		f := &views[i]
		if f.Kind != "vulnerability" {
			continue
		}
		fromBuild := ""
		if buildpacks && (f.origin == "helper" || f.origin == "runtime") {
			fromBuild = f.origin
		}
		f.NotBlocking = g.passesOver(f.Severity, f.Fixed, fromBuild)
		if !buildpacks {
			continue
		}
		f.FixedBy = whatFixes(*f, offered[key{f.RuleID, f.Package, f.Installed}])
	}
	return nil
}

func whatFixes(f findingView, offered bool) string {
	switch {
	case offered:
		return fixedByBaseUpdate
	case f.Fixed == "" || f.origin == "":
		return "" // Nothing does yet, or the next check tells
	case f.origin == "os":
		return fixedByBase
	case f.origin == "helper" || f.origin == "runtime":
		return fixedByRebuild
	case scan.IsRuntime(f.Package, f.Installed, f.Location):
		return fixedByVersion
	}
	return fixedByApp
}
