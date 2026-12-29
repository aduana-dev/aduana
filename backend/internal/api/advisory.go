package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/advisory"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/scan"
	"aduana/backend/internal/store"
	"aduana/backend/internal/telemetry"
)

// logShapeWindow is how far back the log check looks.
const logShapeWindow = 24 * time.Hour

// appAdvice is the advisory for one app.
type appAdvice struct {
	AppID   uuid.UUID         `json:"appId"`
	AppName string            `json:"appName"`
	Advice  []advisory.Advice `json:"advice"`
}

// environmentAdvisory checks an environment's deployed apps against the practices in the
// advisory package, or one of them with ?app=. Apps that were never deployed have nothing
// to check and are left out. Everything is worked out on request; nothing is stored.
func (s *Server) environmentAdvisory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var only *uuid.UUID
	if v := r.URL.Query().Get("app"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			s.fail(w, r, badRequest("app must be an app's ID"))
			return
		}
		if _, err := s.q.GetApp(ctx, store.GetAppParams{ID: id, EnvironmentID: env.ID}); err != nil {
			s.fail(w, r, err)
			return
		}
		only = &id
	}
	deployed, err := s.q.DeployedRevisions(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	apps := deployed[:0]
	for _, d := range deployed {
		if only == nil || d.ID == *only {
			apps = append(apps, d)
		}
	}
	out, err := s.adviseApps(ctx, env, apps)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"apps": out, "checkedAt": time.Now().UTC()})
}

// adviseApps checks deployed apps of one environment against the advisory's practices.
func (s *Server) adviseApps(ctx context.Context, env store.Environment, apps []store.DeployedRevisionsRow) ([]appAdvice, error) {
	images, err := s.advisoryImages(ctx, env.ID, apps)
	if err != nil {
		return nil, err
	}
	logs, err := s.advisoryLogs(ctx, env, apps)
	if err != nil {
		return nil, err
	}
	out := make([]appAdvice, 0, len(apps))
	for _, a := range apps {
		var spec render.AppSpec
		if err := json.Unmarshal(a.Spec, &spec); err != nil {
			return nil, err
		}
		out = append(out, appAdvice{AppID: a.ID, AppName: a.Name,
			Advice: advisory.Check(images[a.ID], spec.AppSecurity.Effective(), logs[a.ID])})
	}
	return out, nil
}

// advisoryImages gathers what's known about each app's deployed image: its packages from
// the latest scan, and its size from the registry.
func (s *Server) advisoryImages(ctx context.Context, envID uuid.UUID, apps []store.DeployedRevisionsRow) (map[uuid.UUID]advisory.Image, error) {
	out := map[uuid.UUID]advisory.Image{}
	if len(apps) == 0 {
		return out, nil
	}
	sizes, err := s.q.ListImageSizes(ctx)
	if err != nil {
		return nil, err
	}
	sizeOf := map[string]store.ImageSize{}
	for _, sz := range sizes {
		sizeOf[sz.Image] = sz
	}
	scans := map[string]*scanSummary{}
	if s.cfg.Scan.Enabled {
		if scans, err = s.environmentSecurity(ctx, envID); err != nil {
			return nil, err
		}
	}
	for _, a := range apps {
		var spec struct {
			Image        string `json:"image"`
			ImageBuilder string `json:"imageBuilder"`
		}
		if err := json.Unmarshal(a.Spec, &spec); err != nil {
			return nil, err
		}
		img := advisory.Image{Buildpacks: spec.ImageBuilder == render.BuilderBuildpacks}
		if sz, ok := sizeOf[sizeRef(spec.Image, a.ResolvedImage)]; ok {
			img.SizeBytes, img.SizeFailed, img.Layers, img.Platform = sz.SizeBytes, sz.Error != "", int(sz.Layers), sz.Platform
			if sz.Error != "" {
				slog.WarnContext(ctx, "advisory: image size unavailable", "app", a.ID, "image", sz.Image, "error", sz.Error)
			}
		}
		image := spec.Image
		if a.ResolvedImage != nil && *a.ResolvedImage != "" {
			image = *a.ResolvedImage
		}
		_, digest, _ := strings.Cut(image, "@")
		if err := s.readImageFacts(ctx, &img, a.ID, digest, scans[a.ID.String()]); err != nil {
			return nil, err
		}
		out[a.ID] = img
	}
	return out, nil
}

// readImageFacts fills in an image's packages from its SBOM, or says why they aren't known.
func (s *Server) readImageFacts(ctx context.Context, img *advisory.Image, appID uuid.UUID, digest string, sc *scanSummary) error {
	switch {
	case !s.cfg.Scan.Enabled:
		img.NotScanned = "Image checks are turned off, so what's installed in the image isn't known."
		return nil
	case !strings.HasPrefix(digest, "sha256:"):
		img.NotScanned = "The image hasn't been checked yet. It will be after the app's next deploy."
		return nil
	}
	if f, ok := s.advisoryFacts.get(digest); ok {
		img.Scanned, img.OS, img.OSPackages = true, f.OS, f.OSPackages
		return nil
	}
	gz, err := s.q.GetSBOM(ctx, digest)
	if errors.Is(err, pgx.ErrNoRows) {
		switch {
		case sc != nil && sc.Status == "failed":
			slog.WarnContext(ctx, "advisory: the image's scan failed", "app", appID, "digest", digest, "message", sc.Message)
			img.NotScanned = "The image couldn't be checked right now. It's tried again later."
		case sc != nil:
			img.NotScanned = "The image is being checked. This shows once that's done."
		default:
			img.NotScanned = "The image hasn't been checked yet."
		}
		return nil
	} else if err != nil {
		return err
	}
	raw, err := scan.Unzip(gz)
	if err == nil {
		var f scan.Facts
		if f, err = scan.ReadFacts(raw); err == nil {
			s.advisoryFacts.put(digest, f)
			img.Scanned, img.OS, img.OSPackages = true, f.OS, f.OSPackages
			return nil
		}
	}
	slog.ErrorContext(ctx, "advisory: reading the image's SBOM", "app", appID, "digest", digest, "error", err)
	img.NotScanned = "What's installed in the image can't be shown right now."
	return nil
}

// advisoryLogs reads the shape of each app's recent logs, or says for every app why it
// can't. It only fails on the platform's own errors: a cluster that can't answer is
// reported in the advice instead.
func (s *Server) advisoryLogs(ctx context.Context, env store.Environment, apps []store.DeployedRevisionsRow) (map[uuid.UUID]advisory.LogStats, error) {
	out := map[uuid.UUID]advisory.LogStats{}
	if len(apps) == 0 {
		return out, nil
	}
	all := func(why string) map[uuid.UUID]advisory.LogStats {
		for _, a := range apps {
			out[a.ID] = advisory.LogStats{Unavailable: why}
		}
		return out
	}
	eff, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		return nil, err
	}
	if !eff.CanIn(authz.AppObservability, env.ProjectID, env.Name) {
		return all("Checking how the app logs needs permission to view observability in this environment."), nil
	}
	cluster, err := s.q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return nil, err
	}
	if t := render.ParseTelemetry(cluster.Telemetry); !t.Enabled || !t.Logs.On {
		return all("Log collection is off for this environment. Ask your platform team to turn it on to check how the app logs."), nil
	}
	scope := telemetry.Scope{}
	for _, a := range apps {
		scope.Apps = append(scope.Apps, a.ID)
	}
	shapes, err := telemetry.LogShapes(ctx, s.clusterRunner(cluster), scope, time.Now().Add(-logShapeWindow))
	if err != nil {
		var se storeError
		if errors.Is(err, errAgentOffline) || errors.As(err, &se) {
			slog.WarnContext(ctx, "advisory: reading log shapes", "environment", env.ID, "cluster", env.ClusterID, "error", err)
			return all("The app's logs can't be checked right now."), nil
		}
		return nil, err
	}
	for _, a := range apps {
		sh := shapes[a.ID.String()]
		out[a.ID] = advisory.LogStats{Lines: sh.Lines, JSON: sh.JSON, JSONLevel: sh.JSONLevel}
	}
	return out, nil
}

// factsCache keeps what images' SBOMs say, by digest. A digest's SBOM never changes, so
// entries never go stale; the cache is only emptied when it fills.
type factsCache struct {
	mu sync.Mutex
	m  map[string]scan.Facts
}

const maxCachedFacts = 500

func (c *factsCache) get(digest string) (scan.Facts, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, ok := c.m[digest]
	return f, ok
}

func (c *factsCache) put(digest string, f scan.Facts) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxCachedFacts {
		c.m = map[string]scan.Facts{}
	}
	c.m[digest] = f
}
