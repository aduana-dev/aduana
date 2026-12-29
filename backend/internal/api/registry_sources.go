package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/ecr"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Registry sources are the registries apps may run images from, and how to sign in to
// each. People with registry:manage list them; developers only type an image:
//   - An image no source covers can't be deployed (registry_allow.go).
//   - A source with credentials gives the app's namespace a pull secret, which the app's
//     pods use, and auto-deploy lists the image's tags with it.
//   - A source without credentials allows public images, which are pulled anonymously.
//
// ECR has no fixed password, so an ECR source holds an AWS access key and aduana gets
// tokens itself. Tokens last 12 hours, so pull secrets are re-issued every few hours.
const (
	registrySourcePrefix = "registry-source:" // Sealed value key for a source's pull secret
	pullSecretPrefix     = "aduana-pull-"
	maxRegistrySecret    = 16 << 10 // Google service account keys are a few KB of JSON
	ecrRefreshTick       = 15 * time.Minute
	ecrRefreshEvery      = 6 * time.Hour
	ecrSealLeft          = ecrRefreshEvery + 30*time.Minute // A sealed token outlives the next refresh
	ecrListLeft          = 5 * time.Minute
)

var registryProviders = map[string]bool{
	"dockerhub": true, "ghcr": true, "ecr": true, "gar": true, "gcr": true, "acr": true, "mcr": true,
	"gitlab": true, "quay": true, "nexus": true, "harbor": true, "artifactory": true, "generic": true,
}

type registrySourceRequest struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Address  string `json:"address"`
	Username string `json:"username"` // For ECR, the access key ID
	Secret   string `json:"secret"`   // Password or token; for ECR, the secret access key. Empty keeps the saved one on edits
	Insecure bool   `json:"insecure"`
	// Anonymous lists the registry without credentials: its public images are allowed and
	// pulled without signing in. Username and secret are then dropped.
	Anonymous bool `json:"anonymous"`
}

// anonymousSource tells whether a source only allows a registry, without signing in.
func anonymousSource(src store.RegistrySource) bool { return src.Username == "" }

// registrySourceView never holds the secret.
type registrySourceView struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Provider  string    `json:"provider"`
	Address   string    `json:"address"`
	Username  string    `json:"username"`
	Insecure  bool      `json:"insecure"`
	Anonymous bool      `json:"anonymous"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func viewRegistrySource(r store.RegistrySource) registrySourceView {
	return registrySourceView{ID: r.ID, Name: r.Name, Provider: r.Provider, Address: r.Address, Username: r.Username,
		Insecure: r.Insecure, Anonymous: anonymousSource(r), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func (r registrySourceRequest) audited() map[string]any {
	return map[string]any{"name": r.Name, "provider": r.Provider, "address": r.Address, "username": r.Username, "insecure": r.Insecure, "anonymous": r.Anonymous}
}

func sourceAAD(id uuid.UUID) []byte { return aad("registry-source", id) }

// validate checks what a create, an edit and a test share. The secret is checked by the
// caller, because an edit may keep the saved one.
func (r *registrySourceRequest) validate() error {
	name, err := cleanName(r.Name)
	if err != nil {
		return err
	}
	r.Name = name
	if !registryProviders[r.Provider] {
		return badRequest("choose a registry type")
	}
	if r.Address, err = imagewatch.NormalizeAddress(r.Address); err != nil {
		return badRequest(err.Error())
	}
	if r.Provider == "ecr" {
		if _, ok := ecr.Region(imagewatch.AddressHost(r.Address)); !ok {
			return badRequest("enter the ECR registry address, such as 123456789012.dkr.ecr.eu-west-1.amazonaws.com")
		}
	}
	if r.Anonymous {
		if r.Provider == "ecr" {
			return badRequest("Amazon ECR has no public images under a private registry address, so it needs an access key")
		}
		r.Username, r.Secret = "", ""
		return nil
	}
	r.Username = strings.TrimSpace(r.Username)
	if r.Username == "" || len(r.Username) > 256 {
		if r.Provider == "ecr" {
			return badRequest("enter the AWS access key ID")
		}
		return badRequest("enter the username")
	}
	if len(r.Secret) > maxRegistrySecret {
		return badRequest("the password or token is too long")
	}
	return nil
}

// checkAddressFree refuses an address another source already uses.
func checkAddressFree(ctx context.Context, q *store.Queries, address string, self uuid.UUID) error {
	sources, err := q.ListRegistrySources(ctx)
	if err != nil {
		return err
	}
	for _, src := range sources {
		if src.Address == address && src.ID != self {
			return conflict(fmt.Sprintf("%s already covers %s. Edit it instead", src.Name, address))
		}
	}
	return nil
}

func (s *Server) listRegistrySources(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListRegistrySources(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]registrySourceView, len(rows))
	for i, row := range rows {
		out[i] = viewRegistrySource(row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": out})
}

func (s *Server) createRegistrySource(w http.ResponseWriter, r *http.Request) {
	var req registrySourceRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.validate(); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Secret == "" && !req.Anonymous {
		s.fail(w, r, badRequest("enter the password or token"))
		return
	}
	id := uuid.New()
	cipher, dek := []byte{}, []byte{}
	if !req.Anonymous {
		var err error
		if cipher, dek, err = s.keys.EncryptSecret([]byte(req.Secret), sourceAAD(id)); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var created store.RegistrySource
	ev := audit.Event{Action: "registry_source.create", TargetType: "registry_source", TargetID: id.String(), Changes: req.audited()}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := checkAddressFree(ctx, q, req.Address, id); err != nil {
			return err
		}
		var err error
		created, err = q.CreateRegistrySource(ctx, store.CreateRegistrySourceParams{
			ID: id, Name: req.Name, Provider: req.Provider, Address: req.Address, Username: req.Username,
			SecretCipher: cipher, SecretDek: dek, Insecure: req.Insecure, CreatedBy: &by,
		})
		if err != nil {
			return err
		}
		// Running apps on these images get the pull secret now, not at their next deploy.
		_, err = s.rerenderCovered(ctx, q, req.Address)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewRegistrySource(created))
}

func (s *Server) updateRegistrySource(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "sourceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req registrySourceRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.validate(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "registry_source.update", TargetType: "registry_source", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		src, err := q.GetRegistrySourceForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if err := checkAddressFree(ctx, q, req.Address, id); err != nil {
			return err
		}
		cipher, dek := src.SecretCipher, src.SecretDek
		switch {
		case req.Anonymous:
			building, err := q.ClustersBuildingWithSource(ctx, &id)
			if err != nil {
				return err
			}
			if len(building) > 0 {
				return conflict(fmt.Sprintf("builds on %s push with this registry's login, so it needs one", strings.Join(building, ", ")))
			}
			cipher, dek = []byte{}, []byte{}
		case req.Secret == "" && anonymousSource(src):
			return badRequest("enter the password or token")
		}
		if req.Secret != "" {
			// Secrets are bound to the source's ID, so a rename keeps the saved one as it is.
			if cipher, dek, err = s.keys.EncryptSecret([]byte(req.Secret), sourceAAD(id)); err != nil {
				return err
			}
		}
		// Names, flags, and whether the secret changed. Never the secret itself.
		ev.Changes = map[string]any{
			"before": registrySourceRequest{Name: src.Name, Provider: src.Provider, Address: src.Address, Username: src.Username, Insecure: src.Insecure, Anonymous: anonymousSource(src)}.audited(),
			"after":  req.audited(), "secretReplaced": req.Secret != "",
		}
		if err := q.UpdateRegistrySource(ctx, store.UpdateRegistrySourceParams{
			ID: id, Name: req.Name, Provider: req.Provider, Address: req.Address, Username: req.Username,
			SecretCipher: cipher, SecretDek: dek, Insecure: req.Insecure,
		}); err != nil {
			return err
		}
		_, err = s.rerenderCovered(ctx, q, src.Address, req.Address)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteRegistrySource(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "sourceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "registry_source.delete", TargetType: "registry_source", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		src, err := q.GetRegistrySourceForUpdate(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": src.Name, "address": src.Address}
		building, err := q.ClustersBuildingWithSource(ctx, &id)
		if err != nil {
			return err
		}
		if len(building) > 0 {
			return conflict(fmt.Sprintf("builds on %s push to %s. Choose another registry for %s first", strings.Join(building, ", "), src.Name, plural(len(building), "that cluster", "those clusters")))
		}
		if err := q.DeleteRegistrySource(ctx, id); err != nil {
			return err
		}
		// Its pull secret leaves the namespaces, or moves to a broader source that remains.
		_, err = s.rerenderCovered(ctx, q, src.Address)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type testRegistrySourceRequest struct {
	registrySourceRequest
	SourceID *uuid.UUID `json:"sourceId,omitempty"` // Edits may test with the saved secret
	Image    string     `json:"image,omitempty"`    // Optional image whose tags to list
}

// testRegistrySource tries settings before they're saved. It changes nothing, but is
// audited, because it sends credentials to a registry the caller chose.
func (s *Server) testRegistrySource(w http.ResponseWriter, r *http.Request) {
	var req testRegistrySourceRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Name == "" {
		req.Name = "test"
	}
	if err := req.validate(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	src := store.RegistrySource{ID: uuid.New(), Provider: req.Provider, Address: req.Address, Username: req.Username, Insecure: req.Insecure}
	secret := req.Secret
	if secret == "" && req.SourceID != nil && !req.Anonymous {
		saved, err := s.q.GetRegistrySource(ctx, *req.SourceID)
		if err != nil {
			s.fail(w, r, errNotFound)
			return
		}
		raw, err := s.keys.DecryptSecret(saved.SecretCipher, saved.SecretDek, sourceAAD(saved.ID))
		if err != nil {
			s.internal(w, r, err)
			return
		}
		secret = string(raw)
	}
	if secret == "" && !req.Anonymous {
		s.fail(w, r, badRequest("enter the password or token"))
		return
	}
	res := testResult{}
	auth, err := s.authFor(ctx, src, []byte(secret), ecrListLeft)
	switch {
	case err != nil:
		res.Message = err.Error()
	case req.Image != "":
		repo, canonical, err := imageRepo(req.Image)
		if err != nil {
			res.Message = "that image name isn't valid"
			break
		}
		if !imagewatch.Covers(req.Address, canonical) {
			res.Message = fmt.Sprintf("%s isn't under %s, so this source wouldn't be used for it", canonical, req.Address)
			break
		}
		tags, err := s.listTags(ctx, repo, auth)
		if err != nil {
			res.Message = "signing in or listing tags failed: " + err.Error()
			break
		}
		res.OK, res.Message = true, fmt.Sprintf("Signed in, and found %d tags of %s.", len(tags), canonical)
		if req.Anonymous {
			res.Message = fmt.Sprintf("Found %d tags of %s without signing in.", len(tags), canonical)
		}
	case req.Provider == "ecr":
		res.OK, res.Message = true, "AWS accepted the access key and gave a registry token."
	default:
		if err := s.checkLogin(ctx, imagewatch.AddressHost(req.Address), auth); err != nil {
			res.Message = "signing in failed: " + err.Error()
			break
		}
		res.OK, res.Message = true, "Signed in. Add an image to check it can be read too."
		if req.Anonymous {
			res.Message = "The registry answers. Add an image to check it can be read without signing in."
		}
	}
	outcome := audit.OutcomeSuccess
	if !res.OK {
		outcome = audit.OutcomeFailed
	}
	ev := audit.Event{Action: "registry_source.test", TargetType: "registry_source", TargetID: req.Address, Outcome: outcome,
		Changes: map[string]any{"address": req.Address, "provider": req.Provider, "username": req.Username, "image": req.Image, "result": res.Message}}
	if err := s.audit.Record(ctx, ev); err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// registrySourceMatch tells anyone signed in which source, if any, an image would use, and
// so whether it may be deployed, so the New app dialog can say so. It names the source,
// never its credentials. An image name that can't be read yet gets no verdict.
func (s *Server) registrySourceMatch(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"source": nil, "allowed": true, "registry": ""}
	_, canonical, err := imageRepo(r.URL.Query().Get("image"))
	if err != nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["registry"] = imagewatch.DisplayHost(imagewatch.AddressHost(canonical))
	src, ok, err := s.sourceFor(r.Context(), s.q, canonical)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out["allowed"] = ok
	if ok {
		out["source"] = map[string]any{"name": src.Name, "provider": src.Provider, "address": src.Address, "anonymous": anonymousSource(src)}
	}
	writeJSON(w, http.StatusOK, out)
}

// imageRepo splits an image into its repository as written, for registry calls, and its
// canonical name, for matching.
func imageRepo(image string) (repo, canonical string, err error) {
	canonical, err = imagewatch.CanonicalImage(strings.TrimSpace(image))
	if err != nil {
		return "", "", err
	}
	repo = strings.TrimSpace(image)
	if i := strings.Index(repo, "@"); i >= 0 {
		repo = repo[:i]
	}
	if i, slash := strings.LastIndex(repo, ":"), strings.LastIndex(repo, "/"); i > slash {
		repo = repo[:i]
	}
	return repo, canonical, nil
}

func pickSource(sources []store.RegistrySource, canonical string) (store.RegistrySource, bool) {
	addresses := make([]string, len(sources))
	for i, src := range sources {
		addresses[i] = src.Address
	}
	if i := imagewatch.Best(addresses, canonical); i >= 0 {
		return sources[i], true
	}
	return store.RegistrySource{}, false
}

// sourceFor is the source that covers an image most narrowly.
func (s *Server) sourceFor(ctx context.Context, q *store.Queries, canonical string) (store.RegistrySource, bool, error) {
	sources, err := q.ListRegistrySources(ctx)
	if err != nil {
		return store.RegistrySource{}, false, err
	}
	src, ok := pickSource(sources, canonical)
	return src, ok, nil
}

// ecrTokens caches ECR tokens per source version, so checks and seals don't ask AWS each time.
type ecrTokens struct {
	mu sync.Mutex
	m  map[string]ecr.Token
}

// authFor signs in as a source. For ECR, it gets a token with at least minLeft to run.
func (s *Server) authFor(ctx context.Context, src store.RegistrySource, secret []byte, minLeft time.Duration) (imagewatch.Auth, error) {
	auth := imagewatch.Auth{Username: src.Username, Password: string(secret), Insecure: src.Insecure}
	if src.Provider != "ecr" {
		return auth, nil
	}
	key := src.ID.String() + "|" + src.UpdatedAt.String()
	s.ecr.mu.Lock()
	tok, ok := s.ecr.m[key]
	s.ecr.mu.Unlock()
	if !ok || time.Until(tok.ExpiresAt) < minLeft {
		var err error
		if tok, err = s.getECRToken(ctx, imagewatch.AddressHost(src.Address), src.Username, string(secret)); err != nil {
			return auth, err
		}
		s.ecr.mu.Lock()
		if s.ecr.m == nil {
			s.ecr.m = map[string]ecr.Token{}
		}
		s.ecr.m[key] = tok
		s.ecr.mu.Unlock()
	}
	return imagewatch.Auth{Username: ecr.Username, Password: tok.Password, Insecure: src.Insecure}, nil
}

func (s *Server) sourceAuth(ctx context.Context, src store.RegistrySource, minLeft time.Duration) (imagewatch.Auth, error) {
	if anonymousSource(src) {
		return imagewatch.Auth{Insecure: src.Insecure}, nil
	}
	secret, err := s.keys.DecryptSecret(src.SecretCipher, src.SecretDek, sourceAAD(src.ID))
	if err != nil {
		return imagewatch.Auth{}, err
	}
	return s.authFor(ctx, src, secret, minLeft)
}

// pullAuth is how aduana itself reaches an image's registry: a covering registry source,
// else the cluster's build registry when the image is on it, else anonymously.
func (s *Server) pullAuth(ctx context.Context, q *store.Queries, clusterID uuid.UUID, repo string) (imagewatch.Auth, error) {
	canonical, err := imagewatch.CanonicalImage(repo)
	if err != nil {
		return imagewatch.Auth{}, fmt.Errorf("the image name isn't valid: %w", err)
	}
	if src, ok, err := s.sourceFor(ctx, q, canonical); err != nil {
		return imagewatch.Auth{}, err
	} else if ok {
		auth, err := s.sourceAuth(ctx, src, ecrListLeft)
		if err != nil {
			return auth, fmt.Errorf("signing in with %s failed: %w", src.Name, err)
		}
		return auth, nil
	}
	reg, err := q.GetRegistry(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return imagewatch.Auth{}, nil
	}
	if err != nil {
		return imagewatch.Auth{}, err
	}
	// A source chosen for builds already signed in above, if the image is under it.
	if reg.SourceID != nil || !strings.EqualFold(reg.Host, imagewatch.AddressHost(canonical)) {
		return imagewatch.Auth{}, nil
	}
	password, err := s.keys.DecryptSecret(reg.PasswordCipher, reg.PasswordDek, aad("registry", reg.ClusterID))
	if err != nil {
		return imagewatch.Auth{}, err
	}
	return imagewatch.Auth{Username: reg.Username, Password: string(password), Insecure: reg.Insecure}, nil
}

// sourceDockerConfig is a source's pull secret, made when a bundle is sealed for an agent.
// ok is false when the source was deleted, or stopped signing in, since the bundle was rendered.
func (s *Server) sourceDockerConfig(ctx context.Context, id uuid.UUID) ([]byte, bool, error) {
	src, err := s.q.GetRegistrySource(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil || anonymousSource(src) {
		return nil, false, err
	}
	auth, err := s.sourceAuth(ctx, src, ecrSealLeft)
	if err != nil {
		return nil, false, fmt.Errorf("signing in with registry source %s: %w", src.Name, err)
	}
	entry := map[string]string{
		"username": auth.Username, "password": auth.Password,
		"auth": base64.StdEncoding.EncodeToString([]byte(auth.Username + ":" + auth.Password)),
	}
	auths := map[string]any{}
	for _, k := range imagewatch.DockerConfigKeys(src.Address) {
		auths[k] = entry
	}
	raw, err := json.Marshal(map[string]any{"auths": auths})
	return raw, true, err
}

// pullSecrets decides which registry source each app pulls with. Apps built by aduana
// already pull with the cluster's registry, so they're left out. A source without
// credentials has no pull secret.
func pullSecrets(sources []store.RegistrySource, apps []render.App) []render.PullSecret {
	used := map[uuid.UUID]bool{}
	for i := range apps {
		if apps[i].Built {
			continue
		}
		canonical, err := imagewatch.CanonicalImage(apps[i].Image)
		if err != nil {
			continue
		}
		src, ok := pickSource(sources, canonical)
		if !ok || anonymousSource(src) {
			continue
		}
		apps[i].PullSecrets = append(apps[i].PullSecrets, pullSecretPrefix+src.ID.String())
		used[src.ID] = true
	}
	var out []render.PullSecret
	for _, src := range sources {
		if used[src.ID] {
			out = append(out, render.PullSecret{Name: pullSecretPrefix + src.ID.String(), Key: registrySourcePrefix + src.ID.String()})
		}
	}
	slices.SortFunc(out, func(a, b render.PullSecret) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// rerenderCovered issues new bundles for environments running an image under any of the
// addresses, so a source's change reaches them without a deploy. It returns how many.
func (s *Server) rerenderCovered(ctx context.Context, q *store.Queries, addresses ...string) (int, error) {
	envs, err := q.EnvironmentsWithDeployedApps(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, env := range envs {
		rows, err := q.DeployedRevisions(ctx, env.ID)
		if err != nil {
			return n, err
		}
		covered := false
		for _, row := range rows {
			w, err := workloadFrom(row.Spec, row.Secrets, row.ResolvedImage)
			if err != nil {
				return n, err
			}
			canonical, err := imagewatch.CanonicalImage(w.Image)
			if err != nil {
				continue
			}
			if imagewatch.Best(addresses, canonical) >= 0 {
				covered = true
				break
			}
		}
		if !covered {
			continue
		}
		project, err := q.GetProject(ctx, env.ProjectID)
		if err != nil {
			return n, err
		}
		if _, err := s.buildEnvironmentBundle(ctx, q, env, project); err != nil {
			return n, fmt.Errorf("%s/%s: %w", project.Slug, env.Name, err)
		}
		n++
	}
	return n, nil
}

// RunRegistryRefresh re-issues pull secrets for ECR sources before their tokens expire.
func (s *Server) RunRegistryRefresh(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	t := time.NewTicker(ecrRefreshTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "registry_refresh", s.refreshECR)
		}
	}
}

func (s *Server) refreshECR(ctx context.Context) {
	sources, err := s.q.ListRegistrySources(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "registry: listing sources", "error", err)
		}
		return
	}
	for _, src := range sources {
		if src.Provider != "ecr" || (src.RefreshedAt != nil && time.Since(*src.RefreshedAt) < ecrRefreshEvery) {
			continue
		}
		ev := audit.Event{Action: "registry_source.refresh", TargetType: "registry_source", TargetID: src.ID.String()}
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
			n, err := s.rerenderCovered(ctx, q, src.Address)
			if err != nil {
				return err
			}
			ev.Changes = map[string]any{"name": src.Name, "environments": n}
			return q.MarkRegistrySourceRefreshed(ctx, src.ID)
		})
		if err != nil {
			slog.ErrorContext(ctx, "registry: refreshing ECR pull secrets", "source", src.Name, "error", err)
		}
	}
}
