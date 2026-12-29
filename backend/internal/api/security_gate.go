package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// The security gate is an app setting. With it on, an image that is new to an app must be
// scanned before it deploys, and is refused when the scan found open vulnerabilities at or
// above a severity, or secrets left in the image's files. Findings the app ignores for now
// (app_finding_ignores) don't count until their ignore ends or expires.
//
// A deploy is checked as it's asked for: an image not scanned yet is queued for a scan, and
// the deploy is held and goes out by itself when the scan passes (held_deploys.go). A repo
// build's deploy is held the same way, for the build's own scan. Rollbacks and restarts aren't checked: they're the way out of a
// bad deploy.

const (
	// minSecretScanAgent is the first agent whose secret search works. 0.6.0 looked for
	// secrets too, but its output template failed on every image.
	minSecretScanAgent = "0.6.1"
	// gateHoldLimit is how long a build's deploy waits for its scan before giving up.
	gateHoldLimit = 2 * time.Hour
	// patchHoldLimit is the same for an update of what already runs. Few may be under way at
	// once, so one must not hold up the others for long.
	patchHoldLimit = 45 * time.Minute
	// gateSamples is how many findings a refusal names.
	gateSamples = 3
)

var severityRank = map[string]int{"critical": 4, "high": 3, "medium": 2, "low": 1}

// gateSeverities are the lowest severities a gate may block from.
var gateSeverities = map[string]bool{"critical": true, "high": true, "medium": true, "low": true}

// securityGate is an app's gate. The zero value lets everything through; an app without
// settings gets defaultGate.
type securityGate struct {
	BlockVulnerabilities bool   `json:"blockVulnerabilities"`
	MinSeverity          string `json:"minSeverity"` // critical, high, medium or low
	BlockSecrets         bool   `json:"blockSecrets"`
	// IgnoreUnfixed leaves out vulnerabilities that have no fix yet, which nobody could act
	// on. Each counts once its fix exists.
	IgnoreUnfixed bool `json:"ignoreUnfixed"`
}

func defaultGate() securityGate {
	return securityGate{BlockVulnerabilities: true, MinSeverity: "critical", BlockSecrets: true, IgnoreUnfixed: true}
}

func (g securityGate) on() bool { return g.BlockVulnerabilities || g.BlockSecrets }

// blocks tells whether a vulnerability is severe enough for the gate to stop a deploy.
func (g securityGate) blocks(severity string) bool {
	return g.BlockVulnerabilities && severityRank[severity] >= severityRank[g.MinSeverity] && severityRank[severity] > 0
}

// Why the gate passes over a vulnerability it would otherwise block.
const (
	passedNoFix  = "no_fix" // Nothing fixes it yet
	passedHelper = "helper" // It's in a program buildpacks add, which only they can fix
	// It's in the language runtime buildpacks chose, and only newer ones bring the fix. Every
	// build uses the newest there are, so refusing it would stop an app's own fixes as well.
	passedRuntime = "runtime"
)

// passesOver says why the gate leaves out a vulnerability that is severe enough to block, or
// "" when it doesn't. Nobody deploying the app could fix those. They still show. fromBuild is
// helper or runtime for what buildpacks brought into the image.
func (g securityGate) passesOver(severity, fixed, fromBuild string) string {
	switch {
	case !g.blocks(severity):
		return ""
	case fromBuild == "helper":
		return passedHelper
	case fromBuild == "runtime":
		return passedRuntime
	case g.IgnoreUnfixed && fixed == "":
		return passedNoFix
	}
	return ""
}

func gateOf(ctx context.Context, q *store.Queries, appID uuid.UUID) (securityGate, error) {
	row, err := q.GetAppSecurityGate(ctx, appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultGate(), nil
	}
	if err != nil {
		return securityGate{}, err
	}
	return securityGate{BlockVulnerabilities: row.BlockVulnerabilities, MinSeverity: row.MinSeverity, BlockSecrets: row.BlockSecrets, IgnoreUnfixed: row.IgnoreUnfixed}, nil
}

// activeGate is the gate that applies to an app. Without scanning on the platform nothing
// can be checked, so no gate applies.
func (s *Server) activeGate(ctx context.Context, q *store.Queries, appID uuid.UUID) (securityGate, error) {
	if !s.cfg.Scan.Enabled {
		return securityGate{}, nil
	}
	return gateOf(ctx, q, appID)
}

type gateState int

const (
	gatePass  gateState = iota
	gateWait            // The image is being scanned
	gateBlock           // The image may not go out
	gateDropped         // The deploy isn't wanted anymore
)

type gateVerdict struct {
	state   gateState
	message string
}

func allow() gateVerdict            { return gateVerdict{state: gatePass} }
func hold(msg string) gateVerdict   { return gateVerdict{gateWait, msg} }
func refuse(msg string) gateVerdict { return gateVerdict{gateBlock, msg} }
func (v gateVerdict) passed() bool  { return v.state == gatePass }
// err is the error a deploy gets from the gate. It names the app, so the UI can show the
// verdict in that app's drawer rather than as a failed deploy.
func (v gateVerdict) err(appID uuid.UUID) error {
	reason := "blocked"
	if v.state == gateWait {
		reason = "scanning"
	}
	return &gateAppError{appID: appID, reason: reason, apiError: &apiError{http.StatusConflict, "security_gate", v.message}}
}

// scanMode is what the gate does about an image that still needs a scan.
type scanMode int

const (
	scanNever scanMode = iota // Leave it: a scan is on its way, or nobody asked for one yet
	scanOnce                  // Queue one if there never was, but don't repeat one that failed
	scanAsk                   // Queue one, also after an earlier one failed
)

// gateAppError is a deploy the gate held (reason scanning) or refused (blocked) because of
// one app's image. It unwraps to the gate's apiError, so callers that only tell refusals
// apart see one.
type gateAppError struct {
	appID    uuid.UUID
	names    []string // The apps whose images are being scanned, for reason scanning
	waiting  []store.App // What the held deploy would ship, set by shipPending
	reason   string
	apiError *apiError
}

func (e *gateAppError) Error() string { return e.apiError.Message }
func (e *gateAppError) Unwrap() error { return e.apiError }
func busyScan(status string) bool {
	return status == "queued" || status == "scanning" || status == "pending" || status == "matching"
}
func agentCanScan(v, min string) bool { return strings.TrimSpace(v) != "" && agentAtLeast(v, min) }
func shortDigest(digest string) string {
	return strings.TrimPrefix(digest, "sha256:")[:min(12, len(strings.TrimPrefix(digest, "sha256:")))]
}
func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// pinnedImage splits an image reference pinned by digest into repository and digest.
func pinnedImage(image string) (repo, digest string, ok bool) {
	at := strings.LastIndex(image, "@")
	if at < 0 || !strings.HasPrefix(image[at+1:], "sha256:") {
		return "", "", false
	}
	repo = image[:at]
	if slash, colon := strings.LastIndex(repo, "/"), strings.LastIndex(repo, ":"); colon > slash {
		repo = repo[:colon]
	}
	return repo, image[at+1:], true
}

// resolveImage finds the digest an image will run as. An image pinned by digest, as repo
// builds are, needs no lookup; a tag is looked up in its registry.
func (s *Server) resolveImage(ctx context.Context, q *store.Queries, clusterID uuid.UUID, image string) (repo, digest string, err error) {
	if repo, digest, ok := pinnedImage(image); ok {
		return repo, digest, nil
	}
	repo = image
	if slash, colon := strings.LastIndex(image, "/"), strings.LastIndex(image, ":"); colon > slash {
		repo = image[:colon]
	}
	auth, err := s.pullAuth(ctx, q, clusterID, repo)
	if err != nil {
		return "", "", err
	}
	digest, err = s.imageDigest(ctx, image, auth)
	return repo, digest, err
}

// checkImage decides whether an app may run an image under a gate. mode says what happens
// when the image needs a scan.
func (s *Server) checkImage(ctx context.Context, q *store.Queries, env store.Environment, g securityGate, appID uuid.UUID, app, image string, mode scanMode) gateVerdict {
	if !g.on() {
		return allow()
	}
	repo, digest, err := s.resolveImage(ctx, q, env.ClusterID, image)
	if err != nil {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate couldn't look up %s to check it (%v).", app, image, err))
	}
	cluster, err := q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate couldn't read its cluster (%v).", app, err))
	}
	need := minScanAgent
	if g.BlockSecrets {
		need = minSecretScanAgent
	}
	latest, err := q.LatestImageScan(ctx, digest)
	scanned := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate couldn't read the image's scans (%v).", app, err))
	}
	secrets, err := q.GetSecretScan(ctx, digest)
	searched := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate couldn't read the image's scans (%v).", app, err))
	}
	checking := fmt.Sprintf("%s's image (%s) is being scanned before it can deploy. It deploys by itself once the scan passes, usually within a few minutes.", app, shortDigest(digest))
	if scanned && busyScan(latest.Status) {
		return hold(checking)
	}
	if !scanned || latest.Status == "failed" {
		// Building the same commit again can make the very same image, whose earlier scan failed.
		if expected, err := q.BuildScanExpected(ctx, digest); err == nil && expected {
			return hold(checking) // Its build's own scan is on its way.
		}
	}
	// What the image still needs, if anything.
	var redo string
	switch {
	case !scanned:
	case latest.Status == "failed":
		redo = fmt.Sprintf("The last scan of %s's image failed: %s", app, latest.Message)
	case g.BlockSecrets && !searched:
		// Scanned before secrets were looked for.
	case g.BlockSecrets && !secrets.Scanned:
		redo = fmt.Sprintf("The search for secrets in %s's image failed: %s", app, secrets.Message)
	default:
		return s.judgeFindings(ctx, q, g, appID, app, digest)
	}
	if redo != "" && mode != scanAsk {
		return refuse(redo)
	}
	if mode == scanNever {
		return hold(checking)
	}
	if !agentCanScan(cluster.AgentVersion, need) {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate needs the agent at %s or later on %s to scan its image. Ask an admin to update it.", app, need, cluster.Name))
	}
	if err := s.queueGateScan(ctx, env.ClusterID, repo+"@"+digest, digest); err != nil {
		return refuse(fmt.Sprintf("%s can't deploy: its image couldn't be queued for a scan (%v).", app, err))
	}
	if redo != "" {
		return hold(redo + ". It's being scanned again, and deploys by itself if that scan passes.")
	}
	return hold(checking)
}

// queueGateScan asks the app's cluster to scan an image, unless a scan is under way. It
// commits on its own, so the scan stays queued when the deploy that asked is refused.
func (s *Server) queueGateScan(ctx context.Context, clusterID uuid.UUID, image, digest string) error {
	busy, err := s.q.SubjectBusy(ctx, digest)
	if err != nil || busy {
		return err
	}
	if err := s.q.CreateImageScan(ctx, store.CreateImageScanParams{ID: uuid.New(), Subject: digest, ClusterID: &clusterID, Status: "queued", Image: image}); err != nil {
		return err
	}
	s.kickScans()
	return nil
}

// judgeFindings refuses an image whose open findings the gate blocks. Findings the app
// ignores for now don't count.
func (s *Server) judgeFindings(ctx context.Context, q *store.Queries, g securityGate, appID uuid.UUID, app, digest string) gateVerdict {
	rows, err := q.OpenFindings(ctx, store.OpenFindingsParams{Subject: digest, AppID: appID})
	if err != nil {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate couldn't read the image's findings (%v).", app, err))
	}
	known, err := inherited(ctx, q, appID, digest)
	if err != nil {
		return refuse(fmt.Sprintf("%s can't deploy: the security gate couldn't read the image's findings (%v).", app, err))
	}
	var vulns, secrets, remain []string
	for _, f := range rows {
		switch {
		case known != nil && known(f):
			if f.Kind == "secret" && g.BlockSecrets || f.Kind == "vulnerability" && g.blocks(f.Severity) && g.passesOver(f.Severity, f.Fixed, f.FromBuild) == "" {
				remain = append(remain, fmt.Sprintf("%s in %s", f.RuleID, f.Package))
			}
		case f.Kind == "secret" && g.BlockSecrets:
			secrets = append(secrets, fmt.Sprintf("%s in %s:%s", f.RuleID, f.Package, f.Installed))
		case f.Kind == "vulnerability" && g.blocks(f.Severity) && g.passesOver(f.Severity, f.Fixed, f.FromBuild) == "":
			vulns = append(vulns, fmt.Sprintf("%s in %s", f.RuleID, f.Package))
		}
	}
	var reasons []string
	if len(secrets) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d %s in its files (%s)", len(secrets), plural(len(secrets), "secret", "secrets"), sample(secrets)))
	}
	if len(vulns) > 0 {
		level := g.MinSeverity + " or worse"
		if g.MinSeverity == "critical" {
			level = g.MinSeverity
		}
		reasons = append(reasons, fmt.Sprintf("%d %s %s (%s)", len(vulns), level, plural(len(vulns), "vulnerability", "vulnerabilities"), sample(vulns)))
	}
	if len(reasons) == 0 {
		if len(remain) > 0 {
			return gateVerdict{gatePass, fmt.Sprintf("%d %s this gate blocks: %s. The image it replaces has %s too, so the update can go out.", len(remain),
				plural(len(remain), "finding remains that", "findings remain that"), sample(remain), plural(len(remain), "it", "them"))}
		}
		return allow()
	}
	return refuse(fmt.Sprintf("%s can't deploy: the security gate blocks its image, which has %s. Fix the image, or ask your security team to ignore the findings that don't affect it.",
		app, strings.Join(reasons, " and ")))
}

func sample(items []string) string {
	if len(items) <= gateSamples {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:gateSamples], ", ") + fmt.Sprintf(" and %d more", len(items)-gateSamples)
}

// shippedImage is the image an app's latest revision runs, and whether a deploy would
// change it. A repo app's image counts only once a build pinned it: before its first
// build there's nothing to check, and builds are checked as they finish.
func shippedImage(ctx context.Context, q *store.Queries, app store.App) (string, bool, error) {
	if app.DeployedRevision != nil && *app.DeployedRevision == app.LatestRevision {
		return "", false, nil
	}
	spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
	if err != nil || spec.Image == "" {
		return "", false, err
	}
	if _, _, pinned := pinnedImage(spec.Image); !pinned {
		if _, err := q.GetRepoLink(ctx, app.ID); err == nil {
			return "", false, nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return "", false, err
		}
	}
	if app.DeployedRevision == nil {
		return spec.Image, true, nil
	}
	deployed, err := latestSpec(ctx, q, app.ID, *app.DeployedRevision)
	if err != nil {
		return "", false, err
	}
	return spec.Image, deployed.Image != spec.Image, nil
}

// What gateDeploy did with each app's deploy, kept on its deployment (deployments.gate).
const (
	deployGateOff       = "off"       // The app has no gate
	deployGateUnchanged = "unchanged" // The image didn't change: nothing to check
	deployGatePassed    = "passed"    // The new image was checked and let through
)

// gateDeploy refuses a deploy that would bring any app a new image its gate doesn't let
// through. It checks every app before refusing, so all the images that still need a scan
// are queued at once instead of one per deploy. A blocked image is reported before one
// being scanned, since waiting won't fix it. When it lets the deploy through it says, by
// app ID, what it checked.
func (s *Server) gateDeploy(ctx context.Context, q *store.Queries, env store.Environment, apps []store.App) (map[uuid.UUID]string, error) {
	return s.gateApps(ctx, q, env, apps, scanAsk)
}

func (s *Server) gateApps(ctx context.Context, q *store.Queries, env store.Environment, apps []store.App, mode scanMode) (map[uuid.UUID]string, error) {
	out := make(map[uuid.UUID]string, len(apps))
	var held *gateAppError
	var blocked error
	for _, a := range apps {
		g, err := s.activeGate(ctx, q, a.ID)
		if err != nil {
			return nil, err
		}
		if !g.on() {
			out[a.ID] = deployGateOff
			continue
		}
		image, changed, err := shippedImage(ctx, q, a)
		if err != nil {
			return nil, err
		}
		if !changed {
			out[a.ID] = deployGateUnchanged
			continue
		}
		if v := s.checkImage(ctx, q, env, g, a.ID, a.Name, image, mode); !v.passed() {
			if v.state == gateBlock && blocked == nil {
				blocked = v.err(a.ID)
			} else if v.state == gateWait {
				if held == nil {
					errors.As(v.err(a.ID), &held)
				}
				held.names = append(held.names, a.Name)
			}
			continue
		}
		out[a.ID] = deployGatePassed
	}
	if blocked != nil {
		return nil, blocked
	}
	if held != nil {
		return nil, held
	}
	return out, nil
}

// gateBuild decides whether a build's image may deploy, and records the decision on the
// build. A build waiting for its scan is picked up again by releaseHeldBuilds.
func (s *Server) gateBuild(ctx context.Context, q *store.Queries, env store.Environment, app store.App, b store.Build, image string) (gateVerdict, error) {
	g, err := s.activeGate(ctx, q, app.ID)
	if err != nil {
		return gateVerdict{}, err
	}
	if !g.on() {
		return allow(), nil
	}
	v := s.checkImage(ctx, q, env, g, app.ID, app.Name, image, scanNever)
	status := map[gateState]string{gatePass: "passed", gateWait: "waiting", gateBlock: "blocked"}[v.state]
	if err := q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: status, Message: truncate(v.message, 1000)}); err != nil {
		return v, err
	}
	if v.state == gateBlock {
		if run, err := q.BuildingRun(ctx, &b.ID); err == nil {
			if err := finishRun(ctx, q, run.ID, runFailed, v.message); err != nil {
				return v, err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return v, err
		}
	}
	return v, nil
}

// releaseHeldBuilds deploys the held builds whose scans are done, refuses the ones the
// gate blocks, and gives up on ones that waited too long.
func (s *Server) releaseHeldBuilds(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	rows, err := s.q.WaitingBuildGates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "security gate: listing held builds", "error", err)
		}
		return
	}
	for _, r := range rows {
		if err := s.releaseHeldBuild(ctx, r.BuildID); err != nil && !errors.Is(err, audit.ErrNoChange) && ctx.Err() == nil {
			slog.WarnContext(ctx, "security gate: releasing a build", "build", r.BuildID, "error", err)
		}
	}
}

func (s *Server) releaseHeldBuild(ctx context.Context, id uuid.UUID) error {
	ev := audit.Event{Action: "build.gate", TargetType: "build", TargetID: id.String()}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		gate, err := q.GetBuildGateForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if gate.Status != "waiting" {
			return audit.ErrNoChange
		}
		b, err := q.GetBuildByID(ctx, id)
		if err != nil {
			return err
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
		if newer, err := q.NewerSucceededBuild(ctx, store.NewerSucceededBuildParams{AppID: b.AppID, BuildID: b.ID}); err != nil {
			return err
		} else if newer && !patchesRunning(b) {
			ev.Changes = map[string]any{"commit": b.CommitSha, "outcome": "dropped", "reason": "a newer build replaced it"}
			return q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: "dropped", Message: "A newer build replaced it."})
		}
		var v gateVerdict
		if patchesRunning(b) {
			v, err = s.deployRebaseGated(ctx, q, envID, b, b.ImageDigest, ev)
		} else {
			v, err = s.deployBuildGated(ctx, q, envID, b, b.ImageDigest)
		}
		if err != nil {
			return err
		}
		about, err := buildChanges(ctx, q, envID, b)
		if err != nil {
			return err
		}
		for k, val := range about {
			note(ev, k, val)
		}
		switch v.state {
		case gateWait:
			limit := gateHoldLimit
			if patchesRunning(b) {
				limit = patchHoldLimit
			}
			if time.Since(gate.UpdatedAt) < limit {
				return audit.ErrNoChange
			}
			msg := fmt.Sprintf("The deploy gave up after waiting %d minutes for the image's scan. Build again to retry.", int(limit.Minutes()))
			note(ev, "outcome", "blocked")
			note(ev, "reason", msg)
			if run, err := q.BuildingRun(ctx, &b.ID); err == nil {
				if err := finishRun(ctx, q, run.ID, runFailed, msg); err != nil {
					return err
				}
			}
			if patchesRunning(b) {
				if err := skipUpdate(ctx, q, b, skipBlocked); err != nil {
					return err
				}
			}
			return q.SetBuildGate(ctx, store.SetBuildGateParams{BuildID: b.ID, Status: "blocked", Message: msg})
		case gateDropped:
			note(ev, "outcome", "dropped")
			note(ev, "reason", v.message)
		case gateBlock:
			note(ev, "outcome", "blocked")
			note(ev, "reason", v.message)
		default:
			note(ev, "outcome", "passed")
		}
		return notifyAgent(ctx, q, agentEvent{Env: envID})
	})
}

// recordSecrets stores what a scan found when it looked for secrets in an image.
func recordSecrets(ctx context.Context, q *store.Queries, digest string, scanned bool, message string, found []secretFinding) error {
	if !scanned {
		if message == "" {
			return nil // The scan didn't look; an older agent.
		}
		return q.RecordSecretScan(ctx, store.RecordSecretScanParams{Digest: digest, Scanned: false, Message: truncate(message, 1000)})
	}
	if err := q.ResolveSecretFindings(ctx, digest); err != nil {
		return err
	}
	for _, f := range found {
		title := f.Title
		if f.Category != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(f.Category)) {
			title = f.Category + ": " + title
		}
		err := q.UpsertFinding(ctx, store.UpsertFindingParams{Subject: digest, Kind: "secret", RuleID: f.RuleID, Package: f.File,
			Installed: fmt.Sprint(f.Line), Severity: f.Severity, Title: truncate(title, 500), Location: fmt.Sprintf("%s:%d", f.File, f.Line)})
		if err != nil {
			return err
		}
	}
	return q.RecordSecretScan(ctx, store.RecordSecretScanParams{Digest: digest, Scanned: true})
}

type secretFinding struct {
	RuleID, Category, Severity, Title, File string
	Line                                    int32
}

// --- Settings ---

type securityGateView struct {
	securityGate
	// Available is false when scanning is off on the platform, so no gate can apply.
	Available bool `json:"available"`
}

func (s *Server) getSecurityGate(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	g, err := gateOf(r.Context(), s.q, app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, securityGateView{g, s.cfg.Scan.Enabled})
}

// appGateCheck says where the security gate stands on the image an app's next deploy would
// ship, so the canvas can follow a scan that holds the deploy. It queues nothing: scan is
// set only while one is under way or on its way, so an image nobody asked to deploy yet is
// waiting without one.
func (s *Server) appGateCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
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
	out := map[string]any{"state": deployGateOff}
	g, err := s.activeGate(ctx, s.q, app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !g.on() {
		writeJSON(w, http.StatusOK, out)
		return
	}
	image, changed, err := shippedImage(ctx, s.q, app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !changed {
		out["state"] = deployGateUnchanged
		writeJSON(w, http.StatusOK, out)
		return
	}
	v := s.checkImage(ctx, s.q, env, g, app.ID, app.Name, image, scanNever)
	out["state"] = map[gateState]string{gatePass: "passed", gateWait: "waiting", gateBlock: "blocked"}[v.state]
	out["message"] = v.message
	if v.state == gateWait {
		if _, digest, err := s.resolveImage(ctx, s.q, env.ClusterID, image); err == nil {
			if sc, err := s.q.LatestImageScan(ctx, digest); err == nil && busyScan(sc.Status) {
				out["scan"] = sc.Status
			} else if errors.Is(err, pgx.ErrNoRows) {
				if expected, err := s.q.BuildScanExpected(ctx, digest); err == nil && expected {
					out["scan"] = "queued"
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) setSecurityGate(w http.ResponseWriter, r *http.Request) {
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
	req := securityGate{IgnoreUnfixed: true} // For a client that doesn't know the setting
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if !gateSeverities[req.MinSeverity] {
		s.fail(w, r, badRequest("the lowest severity to block must be critical, high, medium or low"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.security_gate.set", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"app": app.Name, "environment": env.Name, "blockVulnerabilities": req.BlockVulnerabilities, "minSeverity": req.MinSeverity, "blockSecrets": req.BlockSecrets, "ignoreUnfixed": req.IgnoreUnfixed}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.SetAppSecurityGate(ctx, store.SetAppSecurityGateParams{AppID: app.ID, BlockVulnerabilities: req.BlockVulnerabilities,
			MinSeverity: req.MinSeverity, BlockSecrets: req.BlockSecrets, IgnoreUnfixed: req.IgnoreUnfixed, UpdatedBy: &by}); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, securityGateView{req, s.cfg.Scan.Enabled})
}
