package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/scan"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	// minScanAgent is the first agent that runs scans the platform sends.
	minScanAgent = "0.5.0"
	// minScanResumeAgent is the first agent that can be sent a scan twice: it follows the
	// Job that is already there. An older one would fail the scan over the Job's name.
	minScanResumeAgent = "0.23.0"
	// minImageEnvAgent is the first agent whose scans say which environment variables an
	// image's configuration sets.
	minImageEnvAgent = "0.24.0"
	scanInterval     = 30 * time.Second
	matchTimeout     = 15 * time.Minute // The first match downloads the vulnerability database
)

// recordScanResult stores what a build's scan step found. The SBOM waits as a pending scan
// until the backend matches it against the vulnerability database.
func (s *Server) recordScanResult(ctx context.Context, cluster store.Cluster, r *agentv1.ScanResult) error {
	id, err := uuid.Parse(r.ScanId)
	if err != nil {
		return err
	}
	outcome := "failed"
	if r.Phase == "succeeded" {
		outcome = "succeeded"
	}
	s.own.scans.Add(ctx, 1, metric.WithAttributes(attribute.String("aduana.outcome", outcome)))
	// A scan the platform sent carries its own ID; a build's scan step carries the build's.
	if handled, err := s.recordImageScan(ctx, cluster, id, r); handled || err != nil {
		return err
	}
	buildID := id
	stored, digest := false, ""
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// The query matches the sender's cluster, so one cluster can't report another's scan.
		b, err := q.GetBuild(ctx, store.GetBuildParams{ID: buildID, ClusterID: cluster.ID})
		if err != nil {
			return err
		}
		digest = b.ImageDigest
		if b.Status != "succeeded" || !strings.HasPrefix(b.ImageDigest, "sha256:") {
			return fmt.Errorf("build %s has no image to scan", b.ID)
		}
		if done, err := q.BuildHasScan(ctx, &b.ID); err != nil || done {
			return err
		}
		scanID := uuid.New()
		params := store.CreateScanParams{ID: scanID, Kind: "image", Subject: b.ImageDigest, BuildID: &b.ID, ClusterID: &cluster.ID}
		if r.Phase != "succeeded" {
			params.Status, params.Message = "failed", truncate(orDefault(r.Message, "The scan failed."), 1000)
			return q.CreateScan(ctx, params)
		}
		raw, err := scan.Unzip(r.Report)
		if err == nil {
			var n int
			if n, err = scan.Packages(raw); err == nil {
				params.Status = "pending"
				if err := q.CreateScan(ctx, params); err != nil {
					return err
				}
				stored = true
				// What images hold is kept once for every cluster, by digest. A cluster says
				// itself which digest its build made, so it can't replace what another one
				// found: that could hide the other's vulnerabilities.
				if owner, err := q.SBOMCluster(ctx, b.ImageDigest); err == nil && owner != nil && *owner != cluster.ID {
					slog.WarnContext(ctx, "scans: keeping another cluster's package list", "digest", b.ImageDigest, "build", b.ID, "cluster", cluster.ID)
					return nil
				} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if err := q.UpsertSBOM(ctx, store.UpsertSBOMParams{Digest: b.ImageDigest, ScanID: &scanID, Sbom: r.Report, PackageCount: int32(n), EnvNames: imageEnv(r)}); err != nil {
					return err
				}
				return recordSecrets(ctx, q, b.ImageDigest, r.SecretsScanned, r.SecretsMessage, secretsOf(r))
			}
		}
		params.Status, params.Message = "failed", truncate("The scan's result couldn't be read: "+err.Error(), 1000)
		return q.CreateScan(ctx, params)
	})
	if stored {
		s.kickScans()
	}
	if err == nil && digest != "" {
		s.refreshCanvases(ctx, digest)
	}
	return err
}

// envName is what an environment variable may be called. An agent's word isn't taken for
// more than that: the names are kept and compared, never run.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// maxImageEnv bounds how many names one scan's result stores.
const maxImageEnv = 200

// imageEnv is the names of the variables a scan says its image's configuration sets. It's
// nil when the scan didn't read them, which isn't the same as an image that sets none.
func imageEnv(r *agentv1.ScanResult) []string {
	if !r.ImageEnvRead {
		return nil
	}
	names, seen := []string{}, map[string]bool{}
	for _, n := range r.ImageEnvNames {
		if len(names) == maxImageEnv {
			break
		}
		if envName.MatchString(n) && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	return names
}

func secretsOf(r *agentv1.ScanResult) []secretFinding {
	out := make([]secretFinding, 0, len(r.Secrets))
	for _, f := range r.Secrets {
		out = append(out, secretFinding{RuleID: f.RuleId, Category: f.Category, Severity: f.Severity, Title: f.Title, File: f.File, Line: f.Line})
	}
	return out
}

// recordImageScan stores the result of a scan sent with StartScan. handled is false when
// the ID isn't such a scan.
func (s *Server) recordImageScan(ctx context.Context, cluster store.Cluster, id uuid.UUID, r *agentv1.ScanResult) (handled bool, err error) {
	subject := ""
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		// The query matches the sender's cluster, so one cluster can't report another's scan.
		sc, err := q.GetScanForCluster(ctx, store.GetScanForClusterParams{ID: id, ClusterID: &cluster.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		handled = true
		subject = sc.Subject
		if sc.Status != "scanning" {
			return nil // Already reported, or timed out.
		}
		fail := func(msg string) error {
			return q.FinishScan(ctx, store.FinishScanParams{ID: sc.ID, Status: "failed", Message: truncate(msg, 1000)})
		}
		if r.Phase != "succeeded" {
			return fail(orDefault(r.Message, "The scan failed."))
		}
		raw, err := scan.Unzip(r.Report)
		if err != nil {
			return fail("The scan's result couldn't be read: " + err.Error())
		}
		n, err := scan.Packages(raw)
		if err != nil {
			return fail("The scan's result couldn't be read: " + err.Error())
		}
		if err := q.UpsertSBOM(ctx, store.UpsertSBOMParams{Digest: sc.Subject, ScanID: &sc.ID, Sbom: r.Report, PackageCount: int32(n), EnvNames: imageEnv(r)}); err != nil {
			return err
		}
		if err := recordSecrets(ctx, q, sc.Subject, r.SecretsScanned, r.SecretsMessage, secretsOf(r)); err != nil {
			return err
		}
		return q.SetScanPending(ctx, sc.ID)
	})
	if handled && err == nil {
		// Either way the cluster has room for its next scan, and a stored one can be matched.
		s.kickScans()
		s.refreshCanvases(ctx, subject)
	}
	return handled, err
}

// queueImageScans queues a scan for each deployed digest that has none. It runs on the
// app's cluster, which can always reach the app's registry.
func (s *Server) queueImageScans(ctx context.Context) {
	if !s.cfg.Scan.Enabled {
		return
	}
	rows, err := s.q.UnscannedDeployedImages(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "scans: listing deployed images", "error", err)
		}
		return
	}
	for _, r := range rows {
		if r.Image == nil || !canScan(r.AgentVersion) {
			continue
		}
		cluster := r.ClusterID
		err := s.q.QueueImageScan(ctx, store.QueueImageScanParams{ID: uuid.New(), Subject: r.Digest, ClusterID: &cluster, Image: *r.Image})
		if err != nil {
			slog.ErrorContext(ctx, "scans: queueing", "digest", r.Digest, "error", err)
			continue
		}
		s.refreshCanvases(ctx, r.Digest)
	}
}

// dispatchScans sends queued scans to their clusters' agents, as many as each cluster may
// run at once. The rest stay queued until one of those reports or times out.
func (s *Server) dispatchScans(ctx context.Context) {
	for _, id := range s.hub.connected() {
		cluster := id
		for {
			sc, err := s.q.ClaimQueuedScan(ctx, store.ClaimQueuedScanParams{ClusterID: &cluster, MaxRunning: int32(max(s.cfg.Scan.Concurrency, 1))})
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if err != nil {
				slog.ErrorContext(ctx, "scans: claiming", "error", err)
				break
			}
			err = s.sendScan(ctx, id, sc)
			s.refreshCanvases(ctx, sc.Subject)
			if err != nil {
				slog.WarnContext(ctx, "scans: sending", "scan", sc.ID, "error", err)
				if err := s.q.FinishScan(ctx, store.FinishScanParams{ID: sc.ID, Status: "failed", Message: truncate("The scan couldn't be started: "+err.Error(), 1000)}); err != nil {
					slog.ErrorContext(ctx, "scans: failing", "error", err)
				}
			}
		}
	}
}

// resendScans sends a cluster's agent the scans it was sent and hasn't answered. An agent
// that connects may be a new one: the one that started them stopped, and their Jobs run
// on with nobody to read the results. One that only lost its connection ignores scans
// it's still following, and runs again those whose result it couldn't deliver.
func (s *Server) resendScans(ctx context.Context, cluster uuid.UUID) {
	scans, err := s.q.ScansInFlight(ctx, &cluster)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "scans: listing a cluster's scans in flight", "cluster", cluster, "error", err)
		}
		return
	}
	for _, sc := range scans {
		// One that can't be sent is left to time out, as it would have without this.
		if err := s.sendScan(ctx, cluster, sc); err != nil {
			slog.WarnContext(ctx, "scans: sending again", "scan", sc.ID, "cluster", cluster, "error", err)
		}
	}
}

// sendScan signs a scan for one cluster and seals the image's pull credentials to its agent.
func (s *Server) sendScan(ctx context.Context, clusterID uuid.UUID, sc store.Scan) (err error) {
	ctx, span := s.work(ctx, "scan dispatch", attribute.String("aduana.scan.id", sc.ID.String()), attribute.String("aduana.cluster.id", clusterID.String()))
	defer func() { finish(span, err) }()
	cluster, err := s.q.GetCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	repo, _, err := imageRepo(sc.Image)
	if err != nil {
		return err
	}
	auth, err := s.pullAuth(ctx, s.q, clusterID, repo)
	if err != nil {
		return err
	}
	config, err := dockerConfigFor(repo, auth)
	if err != nil {
		return err
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(&agentv1.ScanPayload{
		ScanId: sc.ID.String(), ClusterId: clusterID.String(), Image: sc.Image, InsecureRegistry: auth.Insecure,
		TrivyImage: s.cfg.Scan.TrivyImage, StorageRequest: s.cfg.Scan.StorageRequest, StorageLimit: s.cfg.Scan.StorageLimit,
		ScanSecrets: true,
	})
	if err != nil {
		return err
	}
	digest, sig := s.keys.SignScan(raw)
	values, err := proto.Marshal(&agentv1.SecretValues{Values: map[string][]byte{"registry_config": config}})
	if err != nil {
		return err
	}
	sealed, sealSig, err := s.keys.SealFor(cluster.AgentSealingKey, digest, values)
	if err != nil {
		return err
	}
	return s.hub.send(ctx, clusterID, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StartScan{StartScan: &agentv1.StartScan{
		Payload: raw, Signature: sig, Secrets: &agentv1.SealedSecrets{Sealed: sealed, Signature: sealSig},
	}}})
}

// dockerConfigFor is a Docker config that signs in to an image's registry, or one with no
// sign-ins for a public image.
func dockerConfigFor(repo string, auth imagewatch.Auth) ([]byte, error) {
	auths := map[string]any{}
	if auth.Username != "" || auth.Password != "" {
		canonical, err := imagewatch.CanonicalImage(repo)
		if err != nil {
			return nil, err
		}
		entry := map[string]string{
			"username": auth.Username, "password": auth.Password,
			"auth": base64.StdEncoding.EncodeToString([]byte(auth.Username + ":" + auth.Password)),
		}
		for _, k := range imagewatch.DockerConfigKeys(imagewatch.AddressHost(canonical)) {
			auths[k] = entry
		}
	}
	return json.Marshal(map[string]any{"auths": auths})
}

func orDefault(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// refreshCanvases tells the canvases of every environment running an image that its scan
// changed, so a card's Scanning label and findings update at once.
func (s *Server) refreshCanvases(ctx context.Context, digest string) {
	envs, err := s.q.EnvironmentsRunningDigest(ctx, digest)
	if err != nil {
		slog.WarnContext(ctx, "scans: listing environments to refresh", "error", err)
		return
	}
	for _, env := range envs {
		if err := notifyAgent(ctx, s.q, agentEvent{Env: env}); err != nil {
			slog.WarnContext(ctx, "scans: refreshing canvases", "error", err)
		}
	}
}

// canScan says whether a cluster's agent runs scans the platform sends. A cluster whose
// agent never connected has no version and can't.
func canScan(agentVersion string) bool {
	return strings.TrimSpace(agentVersion) != "" && agentAtLeast(agentVersion, minScanAgent)
}

func (s *Server) kickScans() {
	select {
	case s.scanKick <- struct{}{}:
	default:
	}
}

// RunScans matches stored SBOMs against the vulnerability database as they arrive.
func (s *Server) RunScans(ctx context.Context) {
	s.warnOnVersionMismatch(ctx)
	t := time.NewTicker(scanInterval)
	defer t.Stop()
	for {
		s.tick(ctx, "scans", s.scanTick)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.scanKick:
		}
	}
}

// scanTick does one round of scanning work: queue, expire, send, re-check, match. Expiring
// comes before sending, so a scan that timed out gives its place to the next one at once.
func (s *Server) scanTick(ctx context.Context) {
	s.queueImageScans(ctx)
	if err := s.q.ExpireScans(ctx); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "scans: expiring", "error", err)
	}
	s.dispatchScans(ctx)
	if err := s.q.RematchDeployedScans(ctx); err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "scans: re-checking", "error", err)
	}
	s.matchScans(ctx)
	s.releaseHeldBuilds(ctx)
	s.releaseHeldDeploys(ctx)
}

// matchScans matches every pending scan, one at a time.
func (s *Server) matchScans(ctx context.Context) {
	for ctx.Err() == nil {
		sc, err := s.q.ClaimScan(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "scans: claiming", "error", err)
			return
		}
		status, message := "succeeded", ""
		version, err := s.matchScan(ctx, sc)
		if err != nil {
			if ctx.Err() != nil {
				return // Claimed again after a restart.
			}
			slog.WarnContext(ctx, "scans: matching", "scan", sc.ID, "error", err)
			status, message = "failed", truncate(err.Error(), 1000)
			if strings.HasPrefix(message, matchingFailed) {
				message = errMatching // The scanner's own words are in the log
			}
		}
		if err := s.q.FinishScan(ctx, store.FinishScanParams{ID: sc.ID, Status: status, Message: message, TrivyVersion: version}); err != nil {
			slog.ErrorContext(ctx, "scans: finishing", "scan", sc.ID, "error", err)
		}
		s.refreshCanvases(ctx, sc.Subject)
	}
}

const (
	matchingFailed = "Matching against the vulnerability database failed: "
	// errMatching is what people who see an app read about that.
	errMatching = "The image couldn't be checked against the vulnerability database. It's tried again by itself. If it keeps failing, ask your Platform team."
)

// matchScan runs `trivy sbom` on a scan's SBOM and replaces the image's open findings.
func (s *Server) matchScan(ctx context.Context, sc store.Scan) (string, error) {
	gz, err := s.q.GetSBOM(ctx, sc.Subject)
	if err != nil {
		return "", fmt.Errorf("The image's package list is missing: %w", err)
	}
	raw, err := scan.Unzip(gz)
	if err != nil {
		return "", err
	}
	// The tech only picks an icon, so not finding one out never fails the scan.
	if tech, err := s.imageTech(ctx, sc.Subject, raw); err != nil {
		slog.WarnContext(ctx, "scans: reading what the image runs", "digest", sc.Subject, "error", err)
	} else if err := s.q.SetImageTech(ctx, store.SetImageTechParams{Digest: sc.Subject, Tech: tech}); err != nil {
		slog.WarnContext(ctx, "scans: storing what the image runs", "digest", sc.Subject, "error", err)
	}
	// Its OS and packages are what a base image is compared by.
	facts, err := scan.ReadFacts(raw)
	if err != nil {
		return "", err
	}
	versions, err := json.Marshal(facts.OSVersions)
	if err != nil {
		return "", err
	}
	if err := s.q.SetImageOS(ctx, store.SetImageOSParams{Digest: sc.Subject, Os: facts.OS, Arch: facts.Arch, OsPackages: versions}); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "aduana-sbom-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	// Trivy lists no package for the runtimes that buildpacks install, so they're added here.
	reported, err := s.q.ImageRuntimes(ctx, sc.Subject)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	brought, err := scan.ReadBrought(raw, reported)
	if err != nil {
		return "", err
	}
	if raw, err = brought.AddTo(raw); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "sbom.cdx.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return "", err
	}
	// The server keeps the database and does the matching; the token goes in the
	// environment, not the arguments. The client's cache holds only scratch files.
	args := []string{"sbom", "--quiet", "--format", "json", "--scanners", "vuln",
		"--cache-dir", filepath.Join(os.TempDir(), "aduana-trivy"), "--server", s.cfg.Scan.ServerURL}
	ctx, cancel := context.WithTimeout(ctx, matchTimeout)
	defer cancel()
	out, err := s.runTrivy(ctx, append(args, path)...)
	if err != nil {
		if strings.Contains(err.Error(), "invalid specification version") {
			return "", s.versionMismatch(ctx)
		}
		return "", err
	}
	found, err := scan.ParseReport(out, path, brought)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.ResolveFindings(ctx, sc.Subject); err != nil {
			return err
		}
		for _, f := range found {
			err := q.UpsertFinding(ctx, store.UpsertFindingParams{Subject: sc.Subject, Kind: "vulnerability", RuleID: f.RuleID, Package: f.Package,
				Installed: f.Installed, Fixed: f.Fixed, Severity: f.Severity, Title: f.Title, Location: f.Location, Url: f.URL, Origin: f.Origin})
			if err != nil {
				return err
			}
		}
		return nil
	})
	return s.trivyVersion(ctx), err
}

// imageTech is what an image runs: what its packages tell and, when they tell nothing,
// what the variables its configuration sets do.
func (s *Server) imageTech(ctx context.Context, digest string, sbom []byte) (string, error) {
	tech, err := scan.Tech(sbom)
	if err != nil || tech != "" {
		return tech, err
	}
	names, err := s.q.ImageEnvNames(ctx, digest)
	if err != nil {
		return "", err
	}
	return scan.EnvTech(names), nil
}

// versionMismatch explains an SBOM the platform's Trivy is too old to read: clusters
// scan with ADUANA_TRIVY_IMAGE, and the backend must run the same version or newer.
func (s *Server) versionMismatch(ctx context.Context) error {
	return fmt.Errorf("The platform's Trivy (%s) can't read the package list the cluster's scanner (%s) wrote. Run the same Trivy version in both: rebuild the backend image, or change ADUANA_TRIVY_IMAGE.",
		orDefault(s.trivyVersion(ctx), "unknown version"), s.cfg.Scan.TrivyImage)
}

// warnOnVersionMismatch logs when the backend's Trivy isn't the version clusters scan with.
func (s *Server) warnOnVersionMismatch(ctx context.Context) {
	if !s.cfg.Scan.Enabled {
		return
	}
	v := s.trivyVersion(ctx)
	if _, tag, ok := strings.Cut(s.cfg.Scan.TrivyImage[strings.LastIndex(s.cfg.Scan.TrivyImage, "/")+1:], ":"); ok && v != "" && strings.TrimPrefix(tag, "v") != v {
		slog.WarnContext(ctx, "scans: the backend's Trivy differs from the scanner image; SBOMs may not match", "backend", v, "scanner", s.cfg.Scan.TrivyImage)
	}
}

// trivyVersion is read once per server.
func (s *Server) trivyVersion(ctx context.Context) string {
	s.trivy.Lock()
	defer s.trivy.Unlock()
	if s.trivy.version == "" {
		var v struct{ Version string }
		if out, err := s.runTrivy(ctx, "version", "--format", "json"); err == nil && json.Unmarshal(out, &v) == nil {
			s.trivy.version = v.Version
		}
	}
	return s.trivy.version
}

// execTrivy runs the backend's Trivy client and returns what it printed.
func (s *Server) execTrivy(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, s.cfg.Scan.TrivyPath, args...)
	if tok := s.cfg.Scan.ServerToken; tok != "" {
		cmd.Env = append(os.Environ(), "TRIVY_TOKEN="+tok)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, errors.New("Trivy isn't installed where the platform runs, so findings can't be worked out. Set ADUANA_TRIVY_PATH.")
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 600 {
			msg = msg[len(msg)-600:]
		}
		return nil, errors.New(matchingFailed + orDefault(msg, err.Error()))
	}
	return out, nil
}

// scanSummary is how a build's scan went, with its open findings counted by severity.
type scanSummary struct {
	Status     string           `json:"status"` // pending, matching, succeeded, failed
	Message    string           `json:"message,omitempty"`
	FinishedAt *time.Time       `json:"finishedAt,omitempty"`
	Counts     map[string]int64 `json:"counts"`
	Fixable    int64            `json:"fixable"`
	Secrets    int64            `json:"secrets"`          // Secrets found in the image's files
	Ignored    int64            `json:"ignored"`          // Findings the app ignores for now, left out of the counts above
	Digest     string           `json:"digest,omitempty"` // Set for an app's deployed image
}

// environmentSecurity is how the scan of each app's deployed image went, by app ID.
func (s *Server) environmentSecurity(ctx context.Context, envID uuid.UUID) (map[string]*scanSummary, error) {
	rows, err := s.q.EnvironmentSecurity(ctx, envID)
	if err != nil {
		return nil, err
	}
	out := map[string]*scanSummary{}
	for _, r := range rows {
		if r.Status == "" {
			// Not scanned yet. Say it's waiting when the platform will queue it within a
			// tick; otherwise there's nothing to show.
			if !s.cfg.Scan.Enabled || !strings.HasPrefix(r.Subject, "sha256:") || !canScan(r.AgentVersion) {
				continue
			}
			r.Status = "queued"
		}
		out[r.AppID.String()] = &scanSummary{Status: r.Status, Message: r.Message, FinishedAt: r.FinishedAt, Fixable: r.Fixable, Secrets: r.Secrets, Ignored: r.Ignored, Digest: r.Subject,
			Counts: map[string]int64{"critical": r.Critical, "high": r.High, "medium": r.Medium, "low": r.Low, "unknown": r.Unknown}}
	}
	return out, nil
}

// appSecurity shows what the scan of an app's deployed image found. The scan is null when
// that image hasn't been scanned.
func (s *Server) appSecurity(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all, err := s.environmentSecurity(r.Context(), app.EnvironmentID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	sc := all[app.ID.String()]
	findings := []findingView{}
	if sc != nil {
		rows, err := s.q.SubjectFindings(r.Context(), store.SubjectFindingsParams{Subject: sc.Digest, AppID: app.ID})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		findings = findingViews(rows)
		if err := s.explainFindings(r.Context(), app, sc.Digest, findings); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	out := map[string]any{"scan": sc, "findings": findings}
	if next, err := s.nextImageSecurity(r.Context(), app); err != nil {
		s.internal(w, r, err)
		return
	} else if next != nil {
		out["next"] = next
	}
	writeJSON(w, http.StatusOK, out)
}

// nextImageSecurity is what the scans found in the image an app's next deploy would ship,
// when that differs from the one it runs and it has been scanned. That's the image the
// security gate checks, so its findings explain a held or refused deploy.
func (s *Server) nextImageSecurity(ctx context.Context, app store.App) (map[string]any, error) {
	if !s.cfg.Scan.Enabled {
		return nil, nil
	}
	image, changed, err := shippedImage(ctx, s.q, app)
	if err != nil || !changed {
		return nil, err
	}
	env, err := s.q.GetEnvironmentByID(ctx, app.EnvironmentID)
	if err != nil {
		return nil, err
	}
	_, digest, err := s.resolveImage(ctx, s.q, env.ClusterID, image)
	if err != nil {
		return nil, nil // The registry can't be reached: nothing to show
	}
	row, err := s.q.ImageScanSummary(ctx, store.ImageScanSummaryParams{Subject: digest, AppID: app.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	findings, err := s.q.SubjectFindings(ctx, store.SubjectFindingsParams{Subject: digest, AppID: app.ID})
	if err != nil {
		return nil, err
	}
	sc := &scanSummary{Status: row.Status, Message: row.Message, FinishedAt: row.FinishedAt, Fixable: row.Fixable, Secrets: row.Secrets, Ignored: row.Ignored, Digest: digest,
		Counts: map[string]int64{"critical": row.Critical, "high": row.High, "medium": row.Medium, "low": row.Low, "unknown": row.Unknown}}
	views := findingViews(findings)
	if err := s.explainFindings(ctx, app, digest, views); err != nil {
		return nil, err
	}
	return map[string]any{"image": image, "scan": sc, "findings": views}, nil
}

func (s *Server) buildScans(ctx context.Context, appID uuid.UUID) (map[uuid.UUID]*scanSummary, error) {
	rows, err := s.q.BuildScans(ctx, appID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]*scanSummary{}
	for _, r := range rows {
		if r.BuildID == nil {
			continue
		}
		out[*r.BuildID] = &scanSummary{Status: r.Status, Message: r.Message, FinishedAt: r.FinishedAt, Fixable: r.Fixable, Secrets: r.Secrets, Ignored: r.Ignored,
			Counts: map[string]int64{"critical": r.Critical, "high": r.High, "medium": r.Medium, "low": r.Low, "unknown": r.Unknown}}
	}
	return out, nil
}

// listBuildFindings lists the open findings of a build's image.
func (s *Server) listBuildFindings(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "buildID"))
	if err != nil {
		s.fail(w, r, badRequest("invalid build id"))
		return
	}
	rows, err := s.q.BuildFindings(r.Context(), store.BuildFindingsParams{BuildID: &id, AppID: app.ID})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	views := buildFindingViews(rows)
	if b, err := s.q.GetAppBuild(r.Context(), store.GetAppBuildParams{ID: id, AppID: app.ID}); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.internal(w, r, err)
			return
		}
	} else if err := s.explainFindings(r.Context(), app, b.ImageDigest, views); err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"findings": views})
}

// scanAppNow checks an app's deployed image again on request. An image whose packages are
// already listed is matched against today's vulnerability database, which is all a new
// scan could find: a digest's packages never change. Otherwise its cluster scans it.
//
// One listed image is scanned again all the same: one that no scan could tell what it runs,
// by a scan that didn't read its configuration. An agent that reads it may tell, and the
// app gets its icon.
func (s *Server) scanAppNow(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !s.cfg.Scan.Enabled {
		s.fail(w, r, conflict("Security scanning is turned off on this platform."))
		return
	}
	ctx := r.Context()
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ev := audit.Event{Action: "app.security.scan", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		img, err := q.AppDeployedImage(ctx, app.ID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !strings.HasPrefix(img.Digest, "sha256:")) {
			return conflict("This app has no deployed image to scan yet. Deploy it first.")
		}
		if err != nil {
			return err
		}
		if busy, err := q.SubjectBusy(ctx, img.Digest); err != nil {
			return err
		} else if busy {
			return conflict("This image is already being checked.")
		}
		listed, err := q.HasSBOM(ctx, img.Digest)
		if err != nil {
			return err
		}
		if listed && agentCanScan(img.AgentVersion, minImageEnvAgent) {
			untold, err := q.ImageSaysNothing(ctx, img.Digest)
			if err != nil {
				return err
			}
			listed = !untold
		}
		status := "pending"
		if !listed {
			if !canScan(img.AgentVersion) {
				return conflict(fmt.Sprintf("Scanning needs the cluster's agent at %s or later. Ask an admin to update it.", minScanAgent))
			}
			status = "queued"
		}
		ev.Changes = map[string]any{"digest": img.Digest, "rescan": !listed}
		cluster := img.ClusterID
		return q.CreateImageScan(ctx, store.CreateImageScanParams{ID: uuid.New(), Subject: img.Digest, ClusterID: &cluster, Status: status, Image: img.Image})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.kickScans()
	if img, err := s.q.AppDeployedImage(ctx, app.ID); err == nil {
		s.refreshCanvases(ctx, img.Digest)
	}
	w.WriteHeader(http.StatusAccepted)
}
