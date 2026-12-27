package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/tmpl"
)

type deployTemplateRequest struct {
	// Version to deploy; 0 is the latest.
	Version int32 `json:"version"`
	// Services holds what people filled in, by service key.
	Services map[string]tmpl.Inputs `json:"services"`
	// Position is where the canvas places the group, such as where people right-clicked.
	Position *struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	} `json:"position"`
}

// templateInputError lists what keeps a deploy from going ahead, field by field, so the
// form can mark each one.
type templateInputError struct {
	Missing []tmpl.Missing `json:"missing,omitempty"`
	Taken   []string       `json:"taken,omitempty"` // Service keys whose app name is in use
	Invalid []tmpl.Missing `json:"invalid,omitempty"`
}

// deployTemplate creates a template's apps in an environment, as new apps that go live
// with the next Apply. Generated secrets are made now. Nothing reaches the cluster yet.
func (s *Server) deployTemplate(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	t, _, err := s.templateFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req deployTemplateRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if t.LatestVersion == 0 {
		s.fail(w, r, conflict("this template hasn't been published yet"))
		return
	}
	version := req.Version
	if version == 0 {
		version = t.LatestVersion
	}
	v, err := s.q.GetTemplateVersion(ctx, store.GetTemplateVersionParams{TemplateID: t.ID, Version: version})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	doc, err := tmpl.Decode(v.Doc)
	if err != nil {
		s.internal(w, r, err)
		return
	}

	// Names people chose, then what each service resolves to.
	names := map[string]string{}
	var invalid []tmpl.Missing
	for _, svc := range doc.Services {
		in := req.Services[svc.Key]
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = svc.Name
		}
		if render.ValidName(name, 40) != nil {
			invalid = append(invalid, tmpl.Missing{Service: svc.Key, Name: "name"})
		}
		names[svc.Key] = name
	}
	doc = tmpl.Rename(doc, names)
	seen := map[string]bool{}
	for _, svc := range doc.Services {
		if seen[svc.Name] {
			invalid = append(invalid, tmpl.Missing{Service: svc.Key, Name: "name"})
		}
		seen[svc.Name] = true
	}
	resolved := map[string]tmpl.Resolved{}
	var missing []tmpl.Missing
	hasSecrets := false
	for _, svc := range doc.Services {
		res, miss := tmpl.Resolve(svc, req.Services[svc.Key])
		resolved[svc.Key] = res
		missing = append(missing, miss...)
		hasSecrets = hasSecrets || len(res.Secrets) > 0
	}
	if len(missing) > 0 || len(invalid) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid",
			"message": "fill in every required value, and give each app a valid name"}, "inputs": templateInputError{Missing: missing, Invalid: invalid}})
		return
	}
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if hasSecrets && !eff.CanIn(authz.SecretWrite, env.ProjectID, env.Name) {
		s.fail(w, r, forbidden("this template sets secrets, which you can't set in this environment"))
		return
	}

	by := sessionFrom(ctx).UserID
	var taken []string
	var instance store.TemplateInstance
	created := map[string]uuid.UUID{}
	ev := audit.Event{Action: "template.deploy", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		existing, err := q.ListApps(ctx, locked.ID)
		if err != nil {
			return err
		}
		inUse := map[string]bool{}
		for _, a := range existing {
			inUse[a.Name] = true
		}
		for _, svc := range doc.Services {
			if inUse[svc.Name] {
				taken = append(taken, svc.Key)
			}
		}
		if len(taken) > 0 {
			return audit.ErrNoChange
		}
		instance, err = q.CreateTemplateInstance(ctx, store.CreateTemplateInstanceParams{TemplateID: t.ID, Version: version,
			EnvironmentID: locked.ID, CreatedBy: &by})
		if err != nil {
			return err
		}
		apps := []string{}
		for _, svc := range doc.Services {
			app, err := s.createTemplateApp(ctx, q, locked, svc, resolved[svc.Key], by)
			if err != nil {
				var ae *apiError
				if errors.As(err, &ae) {
					return &apiError{ae.Status, ae.Code, svc.Name + ": " + ae.Message}
				}
				return err
			}
			if err := q.SetAppTemplate(ctx, store.SetAppTemplateParams{ID: app.ID, InstanceID: &instance.ID, Service: &svc.Key}); err != nil {
				return err
			}
			created[svc.Key] = app.ID
			apps = append(apps, svc.Name)
		}
		// References between the new apps can be checked once they all exist.
		for _, svc := range doc.Services {
			app, err := q.GetApp(ctx, store.GetAppParams{ID: created[svc.Key], EnvironmentID: locked.ID})
			if err != nil {
				return err
			}
			spec, err := latestSpec(ctx, q, app.ID, app.LatestRevision)
			if err != nil {
				return err
			}
			if err := checkReferences(ctx, q, locked, app, spec); err != nil {
				return err
			}
		}
		if err := placeTemplateApps(ctx, q, locked.ID, doc, created, req.Position); err != nil {
			return err
		}
		ev.Changes = map[string]any{"template": t.Name, "templateId": t.ID, "version": version, "apps": apps, "instance": instance.ID}
		return nil
	})
	if len(taken) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"code": "conflict",
			"message": "some app names are already used in this environment"}, "inputs": templateInputError{Taken: taken}})
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ids := map[string]uuid.UUID{}
	for k, id := range created {
		ids[k] = id
	}
	writeJSON(w, http.StatusCreated, map[string]any{"instance": instance.ID, "apps": ids})
}

func templateBuilder(r tmpl.Repo) builderOptions {
	o := builderOptions{Builder: r.Builder}
	if r.StaticSite != nil {
		o.StaticSite = &staticSite{Script: r.StaticSite.Script, Output: r.StaticSite.Output}
	}
	return o
}

// createTemplateApp creates one app of a template, as createApp does for a new app, with
// its secrets and variables in its first revision.
func (s *Server) createTemplateApp(ctx context.Context, q *store.Queries, env store.Environment, svc tmpl.Service, res tmpl.Resolved, by uuid.UUID) (store.App, error) {
	spec := svc.Spec
	spec.Image = res.Image
	spec.Variables = res.Variables
	spec.Routes = nil
	spec.Security = render.SecuritySpec{}
	if spec.Volume != nil {
		v := *spec.Volume
		v.Name = ""
		spec.Volume = &v
	}
	var repo *repoRequest
	if svc.Source == tmpl.SourceRepo {
		reg, err := q.GetRegistry(ctx, env.ClusterID)
		if err != nil {
			return store.App{}, badRequest("this cluster needs a registry before it can build apps. Ask your Platform team")
		}
		spec.Image = reg.Host + "/building/" + svc.Name + ":first-build"
		repo = &repoRequest{Repo: svc.Repo.URL, Branch: res.Branch, Dockerfile: svc.Repo.Dockerfile,
			builderOptions: templateBuilder(*svc.Repo),
			buildOptions:   buildOptions{Context: svc.Repo.Context, Target: svc.Repo.Target, BuildArgs: svc.Repo.BuildArgs}}
	}
	spec.Network.EgressRestricted = true
	if err := s.checkSpec(ctx, q, env, uuid.Nil, &spec); err != nil {
		return store.App{}, err
	}
	app, err := q.CreateApp(ctx, store.CreateAppParams{EnvironmentID: env.ID, Name: svc.Name, CreatedBy: &by})
	if err != nil {
		return app, err
	}
	names := make([]string, 0, len(res.Secrets))
	for name := range res.Secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := s.storeSecret(ctx, q, app.ID, name, res.Secrets[name], by); err != nil {
			return app, err
		}
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return app, err
	}
	if err := newRevision(ctx, q, app.ID, 1, raw, by); err != nil {
		return app, err
	}
	if repo != nil {
		if err := s.linkRepo(ctx, q, env, app, repo); err != nil {
			return app, err
		}
	}
	return app, nil
}

// storeSecret writes a new version of an app's secret, as putSecret does, without making
// a revision: the caller makes one.
func (s *Server) storeSecret(ctx context.Context, q *store.Queries, appID uuid.UUID, name, value string, by uuid.UUID) error {
	if err := render.ValidSecretName(name); err != nil {
		return badRequest(fmt.Sprintf("%s: %v", name, err))
	}
	if value == "" || len(value) > maxSecretBytes {
		return badRequest(name + ": enter a value of up to 64 KB")
	}
	sec, err := q.UpsertSecret(ctx, store.UpsertSecretParams{AppID: appID, Name: name, UpdatedBy: &by})
	if err != nil {
		return err
	}
	ref, err := s.secrets.Put(ctx, sec.ID, sec.CurrentVersion, []byte(value))
	if err != nil {
		return err
	}
	return q.InsertSecretVersion(ctx, store.InsertSecretVersionParams{
		SecretID: sec.ID, Version: sec.CurrentVersion, Ciphertext: ref.Ciphertext, WrappedDek: ref.WrappedDEK, KekID: ref.KEKID,
	})
}

// placeTemplateApps puts the new apps on the canvas as the template lays them out, with its
// top-left corner where people asked, or below what's already there.
func placeTemplateApps(ctx context.Context, q *store.Queries, envID uuid.UUID, doc tmpl.Doc, created map[string]uuid.UUID, at *struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}) error {
	positions := map[string]json.RawMessage{}
	raw, err := q.GetCanvasLayout(ctx, envID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		_ = json.Unmarshal(raw, &positions)
	}
	type point struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	minX, minY := math.Inf(1), math.Inf(1)
	for _, svc := range doc.Services {
		minX, minY = math.Min(minX, svc.Position.X), math.Min(minY, svc.Position.Y)
	}
	origin := point{}
	if at != nil {
		origin = point{at.X, at.Y}
	} else {
		bottom := math.Inf(-1)
		for _, p := range positions {
			var pt point
			if json.Unmarshal(p, &pt) == nil {
				bottom = math.Max(bottom, pt.Y)
			}
		}
		if !math.IsInf(bottom, -1) {
			origin.Y = bottom + 240
		}
	}
	for _, svc := range doc.Services {
		p, err := json.Marshal(point{origin.X + svc.Position.X - minX, origin.Y + svc.Position.Y - minY})
		if err != nil {
			return err
		}
		positions[created[svc.Key].String()] = p
	}
	out, err := json.Marshal(positions)
	if err != nil {
		return err
	}
	return q.SaveCanvasLayout(ctx, store.SaveCanvasLayoutParams{EnvironmentID: envID, Positions: out})
}

// ungroupTemplateInstance forgets which template some apps came from. The apps stay.
func (s *Server) ungroupTemplateInstance(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "instanceID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "template.ungroup", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"instance": id}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.UngroupTemplateInstance(ctx, store.UngroupTemplateInstanceParams{InstanceID: &id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errNotFound
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
