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

	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/store"
)

// The registries list is an allowlist. An app that runs an image may only deploy one that
// a listed registry covers; whether the registry has credentials doesn't matter. Apps built
// from a repo are left out, because aduana builds their image and keeps it in the cluster's
// own registry.
//
// The rule is checked when an image is typed (creating an app, or changing its image), so
// the answer comes early, and again at every deploy, rollbacks included, which is what
// enforces it. An app already running a registry that later leaves the list keeps running,
// and can still be restarted or stopped; it can't be deployed again until its image moves
// or the registry is listed again.

// imageAllowed checks one image against the listed registries.
func imageAllowed(sources []store.RegistrySource, app, image string) error {
	canonical, err := imagewatch.CanonicalImage(strings.TrimSpace(image))
	if err != nil {
		return badRequest(fmt.Sprintf("%s: %q isn't a valid image name", app, image))
	}
	if _, ok := pickSource(sources, canonical); ok {
		return nil
	}
	host := imagewatch.DisplayHost(imagewatch.AddressHost(canonical))
	return forbidden(fmt.Sprintf("%s can't run %s: %s isn't an allowed image registry. Ask whoever manages image registries to add it", app, image, host))
}

// checkImageAllowed is imageAllowed for one image someone just typed.
func (s *Server) checkImageAllowed(ctx context.Context, q *store.Queries, app, image string) error {
	sources, err := q.ListRegistrySources(ctx)
	if err != nil {
		return err
	}
	return imageAllowed(sources, app, image)
}

// allowDeploy refuses a deploy that would run any of the apps, at their latest revision,
// on an image from a registry that isn't listed.
func (s *Server) allowDeploy(ctx context.Context, q *store.Queries, apps []store.App) error {
	if len(apps) == 0 {
		return nil
	}
	sources, err := q.ListRegistrySources(ctx)
	if err != nil {
		return err
	}
	for _, a := range apps {
		if _, err := q.GetRepoLink(ctx, a.ID); err == nil {
			continue
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		spec, err := latestSpec(ctx, q, a.ID, a.LatestRevision)
		if err != nil {
			return err
		}
		if spec.Image == "" {
			continue
		}
		if err := imageAllowed(sources, a.Name, spec.Image); err != nil {
			return err
		}
	}
	return nil
}

// changedApps are the apps a deploy of the environment would move to a new revision.
func changedApps(apps []store.App) []store.App {
	var out []store.App
	for _, a := range apps {
		if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
			out = append(out, a)
		}
	}
	return out
}

// Image sizes are read from the registries in the background, a few at a time, so the
// analytics never wait on a registry.
const (
	imageSizeTick    = time.Minute
	imageSizeBatch   = 20             // Images measured per tick
	imageSizeTagTTL  = 24 * time.Hour // A tag can move, so its size is read again
	imageSizeRetryIn = time.Hour      // After a registry refused or couldn't be reached
)

// RunImageSizes keeps image_sizes filled in for the images apps name.
func (s *Server) RunImageSizes(ctx context.Context) {
	t := time.NewTicker(imageSizeTick)
	defer t.Stop()
	for {
		s.tick(ctx, "image_sizes", func(ctx context.Context) {
			if _, err := s.measureImages(ctx, imageSizeBatch); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "registry: measuring image sizes", "error", err)
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sizeRef is the reference an app's image is measured by: the digest the agent pinned,
// or the image as typed until then.
func sizeRef(image string, resolved *string) string {
	if resolved != nil && *resolved != "" {
		return *resolved
	}
	return strings.TrimSpace(image)
}

// measureImages reads the size of up to limit images that have none yet, or whose size is
// due to be read again. It returns how many it tried.
func (s *Server) measureImages(ctx context.Context, limit int) (int, error) {
	uses, err := s.q.ImageUses(ctx)
	if err != nil {
		return 0, err
	}
	known, err := s.q.ListImageSizes(ctx)
	if err != nil {
		return 0, err
	}
	at := map[string]store.ImageSize{}
	for _, k := range known {
		at[k.Image] = k
	}
	cluster := map[string]uuid.UUID{} // A cluster that runs the image, for its build registry's sign-in
	var due, inUse []string
	for _, u := range uses {
		ref := sizeRef(u.Image, u.ResolvedImage)
		if ref == "" {
			continue
		}
		if _, seen := cluster[ref]; seen {
			continue
		}
		cluster[ref] = u.ClusterID
		inUse = append(inUse, ref)
		k, ok := at[ref]
		switch {
		case !ok:
		case k.Error != "":
			if time.Since(k.CheckedAt) < imageSizeRetryIn {
				continue
			}
		case strings.Contains(ref, "@sha256:") || time.Since(k.CheckedAt) < imageSizeTagTTL:
			continue
		}
		due = append(due, ref)
	}
	if len(due) > limit {
		due = due[:limit]
	}
	for _, ref := range due {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		row := store.UpsertImageSizeParams{Image: ref}
		size, err := s.sizeOf(ctx, cluster[ref], ref)
		if err != nil {
			row.Error = truncate(err.Error(), 300)
		} else {
			row.SizeBytes, row.Layers, row.Platform = &size.Bytes, int32(size.Layers), size.Platform
		}
		if err := s.q.UpsertImageSize(ctx, row); err != nil {
			return 0, err
		}
	}
	if inUse == nil {
		inUse = []string{}
	}
	return len(due), s.q.PruneImageSizes(ctx, inUse)
}

func (s *Server) sizeOf(ctx context.Context, clusterID uuid.UUID, ref string) (imagewatch.Size, error) {
	repo, _, err := imageRepo(ref)
	if err != nil {
		return imagewatch.Size{}, errors.New("the image name isn't valid")
	}
	auth, err := s.pullAuth(ctx, s.q, clusterID, repo)
	if err != nil {
		return imagewatch.Size{}, err
	}
	return s.imageSize(ctx, ref, auth)
}

// imageUse is one app's use of an image: what it runs, or what it would run after its
// next deploy when that names another image.
type imageUse struct {
	Image      string `json:"image"`      // As typed in the app's settings
	Ref        string `json:"ref"`        // What was measured: the pinned digest, or the image as typed
	Registry   string `json:"registry"`   // Host, with Docker Hub as docker.io
	Repository string `json:"repository"` // Without the host
	Tag        string `json:"tag"`
	Digest     string `json:"digest"` // The digest it runs by, once the agent pinned it
	// State is running, stopped, or not_deployed for an image that waits for a deploy.
	State   string `json:"state"`
	Allowed bool   `json:"allowed"` // A listed registry covers it, or aduana built it
	Built   bool   `json:"built"`   // Built by aduana from a repo
	// The registry on the list that covers it. Empty for built images and ones not allowed.
	SourceID   string `json:"sourceId"`
	SourceName string `json:"sourceName"`

	SizeBytes *int64 `json:"sizeBytes"` // Compressed. Null until measured, or when it can't be
	Layers    int32  `json:"layers"`
	Platform  string `json:"platform"`
	SizeError string `json:"sizeError"`

	AppID           uuid.UUID `json:"appId"`
	AppName         string    `json:"appName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	ClusterName     string    `json:"clusterName"`
}

// registryAnalytics reports which images apps run and from where: each app's running image
// and the one waiting to deploy, with its registry, whether that registry is allowed, and
// its size. The page sums it up as it likes.
func (s *Server) registryAnalytics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sources, err := s.q.ListRegistrySources(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	rows, err := s.q.ImageUses(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	known, err := s.q.ListImageSizes(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	sizes := map[string]store.ImageSize{}
	for _, k := range known {
		sizes[k.Image] = k
	}
	// Rows come grouped by app. The running revision counts; the latest one adds a second
	// use only when it names another image.
	running := map[uuid.UUID]string{}
	for _, row := range rows {
		if row.Deployed {
			running[row.AppID] = row.Image
		}
	}
	uses := []imageUse{}
	for _, row := range rows {
		if row.Image == "" {
			continue
		}
		state := "running"
		switch {
		case !row.Deployed:
			// A repo app's image before its first build is a placeholder, not an image.
			if img, ok := running[row.AppID]; ok && img == row.Image || row.Built {
				continue
			}
			state = "not_deployed"
		case row.Stopped:
			state = "stopped"
		}
		u := imageUse{Image: row.Image, Ref: sizeRef(row.Image, row.ResolvedImage), State: state, Built: row.Built, Allowed: row.Built,
			AppID: row.AppID, AppName: row.AppName, EnvironmentID: row.EnvironmentID, EnvironmentName: row.EnvironmentName,
			ProjectID: row.ProjectID, ProjectName: row.ProjectName, ClusterName: row.ClusterName}
		if p, err := imagewatch.Split(row.Image); err == nil {
			u.Registry, u.Repository, u.Tag, u.Digest = p.Host, p.Repository, p.Tag, p.Digest
		}
		if _, digest, ok := strings.Cut(u.Ref, "@"); ok {
			u.Digest = digest
		}
		if canonical, err := imagewatch.CanonicalImage(row.Image); err == nil && !row.Built {
			if src, ok := pickSource(sources, canonical); ok {
				u.Allowed, u.SourceID, u.SourceName = true, src.ID.String(), src.Name
			}
		}
		if k, ok := sizes[u.Ref]; ok {
			u.SizeBytes, u.Layers, u.Platform, u.SizeError = k.SizeBytes, k.Layers, k.Platform, k.Error
		}
		uses = append(uses, u)
	}
	views := make([]registrySourceView, len(sources))
	for i, src := range sources {
		views[i] = viewRegistrySource(src)
	}
	writeJSON(w, http.StatusOK, map[string]any{"registries": views, "images": uses})
}
