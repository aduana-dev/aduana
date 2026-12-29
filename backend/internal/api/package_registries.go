package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/packages"
	"aduana/backend/internal/store"
)

// Package registries are the private registries that buildpack builds install packages
// from, such as npm or Maven ones on Nexus or Artifactory. People with registry:manage list
// them once and every buildpack build uses them; developers never see a login. The app's own
// code runs during a build and could read them, so they should only be able to read.

const maxCertificates = 64 << 10

type packageRegistryRequest struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Address  string `json:"address"`
	Scope    string `json:"scope"`    // An npm scope, or a Cargo registry's name
	Username string `json:"username"` // Empty signs in with the secret alone, for npm and Cargo
	Secret   string `json:"secret"`   // Empty keeps the saved one on edits
	// Certificate is an internal authority in PEM, for the certificate kind.
	Certificate string `json:"certificate"`
}

// packageRegistryView never holds the secret. A certificate isn't one.
type packageRegistryView struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	Address     string    `json:"address"`
	Scope       string    `json:"scope"`
	Username    string    `json:"username"`
	Certificate string    `json:"certificate"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func viewPackageRegistry(r store.PackageRegistry) packageRegistryView {
	return packageRegistryView{ID: r.ID, Name: r.Name, Kind: r.Kind, Address: r.Address, Scope: r.Scope, Username: r.Username,
		Certificate: r.Certificate, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func packageAAD(id uuid.UUID) []byte { return aad("package-registry", id) }

func (r *packageRegistryRequest) validate() (packages.Registry, error) {
	name, err := cleanName(r.Name)
	if err != nil {
		return packages.Registry{}, err
	}
	r.Name = name
	if len(r.Certificate) > maxCertificates {
		return packages.Registry{}, badRequest("that's too many certificates for one entry")
	}
	p := packages.Registry{Kind: r.Kind, Address: r.Address, Scope: r.Scope, Username: r.Username, Secret: r.Secret, Certificate: r.Certificate}
	if err := p.Validate(); err != nil {
		return p, badRequest(err.Error())
	}
	r.Address, r.Scope, r.Username, r.Secret, r.Certificate = p.Address, p.Scope, p.Username, p.Secret, p.Certificate
	return p, nil
}

func auditedPackageRegistry(name, kind, address, scope, username string) map[string]any {
	return map[string]any{"name": name, "kind": kind, "address": address, "scope": scope, "username": username}
}

// openPackageRegistry is a stored entry with its login in the clear.
func (s *Server) openPackageRegistry(row store.PackageRegistry) (packages.Registry, error) {
	r := packages.Registry{Kind: row.Kind, Address: row.Address, Scope: row.Scope, Username: row.Username, Certificate: row.Certificate}
	if len(row.SecretCipher) == 0 {
		return r, nil
	}
	raw, err := s.keys.DecryptSecret(row.SecretCipher, row.SecretDek, packageAAD(row.ID))
	if err != nil {
		return r, fmt.Errorf("opening the login of package registry %s: %w", row.ID, err)
	}
	r.Secret = string(raw)
	return r, nil
}

// checkPackageRegistry refuses an entry that can't live beside the others.
func (s *Server) checkPackageRegistry(ctx context.Context, q *store.Queries, self uuid.UUID, r packages.Registry) error {
	rows, err := q.ListPackageRegistries(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.ID == self {
			continue
		}
		if row.Kind == r.Kind && row.Scope == r.Scope && r.Kind != packages.Certificate {
			return conflict(fmt.Sprintf("%s already does this. Edit it instead", row.Name))
		}
		other, err := s.openPackageRegistry(row)
		if err != nil {
			return err
		}
		if why := packages.Conflict(r, other); why != "" {
			return conflict(why)
		}
	}
	return nil
}

func (s *Server) listPackageRegistries(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListPackageRegistries(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]packageRegistryView, len(rows))
	for i, row := range rows {
		out[i] = viewPackageRegistry(row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"registries": out})
}

func (s *Server) createPackageRegistry(w http.ResponseWriter, r *http.Request) {
	var req packageRegistryRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	p, err := req.validate()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id := uuid.New()
	cipher, dek := []byte{}, []byte{}
	if p.Kind != packages.Certificate {
		if p.Secret == "" {
			s.fail(w, r, badRequest("enter the password or token"))
			return
		}
		if cipher, dek, err = s.keys.EncryptSecret([]byte(p.Secret), packageAAD(id)); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var created store.PackageRegistry
	ev := audit.Event{Action: "package_registry.create", TargetType: "package_registry", TargetID: id.String(),
		Changes: auditedPackageRegistry(req.Name, p.Kind, p.Address, p.Scope, p.Username)}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := s.checkPackageRegistry(ctx, q, id, p); err != nil {
			return err
		}
		created, err = q.CreatePackageRegistry(ctx, store.CreatePackageRegistryParams{ID: id, Name: req.Name, Kind: p.Kind, Address: p.Address,
			Scope: p.Scope, Username: p.Username, SecretCipher: cipher, SecretDek: dek, Certificate: p.Certificate, CreatedBy: &by})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, viewPackageRegistry(created))
}

func (s *Server) updatePackageRegistry(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "registryID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req packageRegistryRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "package_registry.update", TargetType: "package_registry", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		row, err := q.GetPackageRegistryForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		req.Kind = row.Kind // What it holds doesn't change: that would be another registry
		replaced := req.Secret != ""
		p, err := req.validate()
		if err != nil {
			return err
		}
		cipher, dek := row.SecretCipher, row.SecretDek
		if p.Kind != packages.Certificate {
			if replaced {
				if cipher, dek, err = s.keys.EncryptSecret([]byte(p.Secret), packageAAD(id)); err != nil {
					return err
				}
			} else {
				// A saved login must not follow the entry to another server, which the person
				// editing it could choose to learn the login.
				if packageHost(p.Address) != packageHost(row.Address) {
					return badRequest("enter the password or token again to use another server")
				}
				saved, err := s.openPackageRegistry(row)
				if err != nil {
					return err
				}
				p.Secret = saved.Secret
			}
		}
		if err := s.checkPackageRegistry(ctx, q, id, p); err != nil {
			return err
		}
		ev.Changes = map[string]any{"before": auditedPackageRegistry(row.Name, row.Kind, row.Address, row.Scope, row.Username),
			"after": auditedPackageRegistry(req.Name, p.Kind, p.Address, p.Scope, p.Username), "secretReplaced": replaced}
		return q.UpdatePackageRegistry(ctx, store.UpdatePackageRegistryParams{ID: id, Name: req.Name, Address: p.Address, Scope: p.Scope,
			Username: p.Username, SecretCipher: cipher, SecretDek: dek, Certificate: p.Certificate})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func packageHost(address string) string {
	_, rest, _ := strings.Cut(address, "://")
	host, _, _ := strings.Cut(rest, "/")
	return strings.ToLower(host)
}

func (s *Server) deletePackageRegistry(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "registryID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "package_registry.delete", TargetType: "package_registry", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		row, err := q.GetPackageRegistryForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		ev.Changes = auditedPackageRegistry(row.Name, row.Kind, row.Address, row.Scope, row.Username)
		return q.DeletePackageRegistry(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// packageFiles is what a buildpack build gets to install private packages.
func (s *Server) packageFiles(ctx context.Context) (map[string][]byte, map[string]string, error) {
	rows, err := s.q.ListPackageRegistries(ctx)
	if err != nil {
		return nil, nil, err
	}
	regs := make([]packages.Registry, 0, len(rows))
	for _, row := range rows {
		r, err := s.openPackageRegistry(row)
		if err != nil {
			return nil, nil, err
		}
		regs = append(regs, r)
	}
	return packages.Files(regs)
}

// digestCache remembers which digest a tag pointed at, so a burst of builds doesn't ask the
// registry each time.
type digestCache struct {
	mu sync.Mutex
	m  map[string]cachedDigest
}

type cachedDigest struct {
	digest string
	at     time.Time
}

const digestCacheFor = 30 * time.Minute

// pinImage names an image by the digest its tag points at now, so a node that kept an older
// copy downloads the new one, and the build's record says exactly what it used. When the
// registry can't be reached from here the tag is used as it is: the cluster may reach it.
func (s *Server) pinImage(ctx context.Context, image string) string {
	if image == "" || strings.Contains(image, "@") {
		return image
	}
	s.pins.mu.Lock()
	c, ok := s.pins.m[image]
	s.pins.mu.Unlock()
	if !ok || time.Since(c.at) > digestCacheFor {
		auth, err := s.imageAuth(ctx, image)
		if err == nil {
			c.digest, err = s.imageDigest(ctx, image, auth)
		}
		if err != nil {
			slog.WarnContext(ctx, "builds: finding the digest of a build image; using its tag", "image", image, "error", err)
			if !ok {
				return image
			}
		} else {
			c.at = time.Now()
			s.pins.mu.Lock()
			if s.pins.m == nil {
				s.pins.m = map[string]cachedDigest{}
			}
			s.pins.m[image] = c
			s.pins.mu.Unlock()
		}
	}
	repo, _, err := imageRepo(image)
	if err != nil {
		return image
	}
	return repo + "@" + c.digest
}

// imageAuth is the login Image Registries has for an image, if any.
func (s *Server) imageAuth(ctx context.Context, image string) (imagewatch.Auth, error) {
	_, canonical, err := imageRepo(image)
	if err != nil {
		return imagewatch.Auth{}, err
	}
	src, ok, err := s.sourceFor(ctx, s.q, canonical)
	if err != nil || !ok {
		return imagewatch.Auth{}, err
	}
	return s.sourceAuth(ctx, src, ecrSealLeft)
}

// imageLogins is a Docker config with the logins Image Registries has for the images, or nil
// when it has none.
func (s *Server) imageLogins(ctx context.Context, images ...string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	for _, image := range images {
		if image == "" {
			continue
		}
		_, canonical, err := imageRepo(image)
		if err != nil {
			return nil, err
		}
		src, ok, err := s.sourceFor(ctx, s.q, canonical)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		raw, ok, err := s.sourceDockerConfig(ctx, src.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var config struct {
			Auths map[string]json.RawMessage `json:"auths"`
		}
		if err := json.Unmarshal(raw, &config); err != nil {
			return nil, err
		}
		for k, v := range config.Auths {
			out[k] = v
		}
	}
	return out, nil
}

// withLogins adds logins to a Docker config, leaving the ones it has. A login for part of a
// registry, such as nexus.corp/team-a, is also listed under its host, because the buildpack
// tools look it up by host alone.
func withLogins(config []byte, logins map[string]json.RawMessage) ([]byte, error) {
	var c struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}
	if len(config) > 0 {
		if err := json.Unmarshal(config, &c); err != nil {
			return nil, err
		}
	}
	if c.Auths == nil {
		c.Auths = map[string]json.RawMessage{}
	}
	byHost := func(from map[string]json.RawMessage) {
		for _, k := range slices.Sorted(maps.Keys(from)) {
			host := imagewatch.AddressHost(strings.TrimPrefix(k, "https://"))
			if _, ok := c.Auths[host]; !ok {
				c.Auths[host] = from[k]
			}
		}
	}
	byHost(maps.Clone(c.Auths)) // First, so the registry a build pushes to keeps its host
	for k, v := range logins {
		if _, ok := c.Auths[k]; !ok {
			c.Auths[k] = v
		}
	}
	byHost(logins)
	return json.Marshal(c)
}
