package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/internal/tmpl"
	agentv1 "aduana/proto/agent/v1"
)

type manifestsView struct {
	// Revision and DeployedAt describe the deploy the objects come from; both are empty
	// when the app was never deployed.
	Revision   *int32           `json:"revision"`
	DeployedAt *time.Time       `json:"deployedAt"`
	Objects    []map[string]any `json:"objects"`
}

// appManifests returns the Kubernetes objects aduana sent the cluster for an app in its
// latest deploy. Secrets appear as references to sealed values, never their values.
func (s *Server) appManifests(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := manifestsView{Objects: []map[string]any{}}
	row, err := s.q.LatestAppBundle(r.Context(), app.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var payload agentv1.BundlePayload
	if err := proto.Unmarshal(row.Payload, &payload); err != nil {
		s.internal(w, r, err)
		return
	}
	out.Revision, out.DeployedAt = &row.AppRevision, &row.CreatedAt
	for _, raw := range payload.Manifests {
		var o struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		}
		if json.Unmarshal(raw, &o) != nil || o.Metadata.Labels["aduana.io/app"] != app.Name {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			s.internal(w, r, err)
			return
		}
		out.Objects = append(out.Objects, obj)
	}
	writeJSON(w, http.StatusOK, out)
}

// templateManifests renders the Kubernetes objects a template's services would become, in
// a stand-in environment: the latest published version, or with ?draft=1 the draft for
// its managers. Names that depend on where it's deployed are placeholders, routes are left
// out since they depend on the cluster, and secrets are references.
func (s *Server) templateManifests(w http.ResponseWriter, r *http.Request) {
	t, access, err := s.templateFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	raw, source := t.Draft, "draft"
	if r.URL.Query().Get("draft") == "" || !access.manages(t) {
		if t.LatestVersion == 0 {
			s.fail(w, r, badRequest("this template has no published version yet"))
			return
		}
		v, err := s.q.GetTemplateVersion(r.Context(), store.GetTemplateVersionParams{TemplateID: t.ID, Version: t.LatestVersion})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		raw, source = v.Doc, fmt.Sprintf("version %d", t.LatestVersion)
	}
	doc, err := tmpl.Decode(raw)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	env := render.Environment{ID: "template", Project: "project", ProjectID: "project", ProjectName: "project", Name: "environment",
		Namespace: "project-environment", GatewayFrom: "aduana-gateway"}
	apps := make([]render.App, 0, len(doc.Services))
	for _, svc := range doc.Services {
		spec := svc.Spec
		spec.Routes = nil
		spec.Image = svc.Image
		if svc.Source == tmpl.SourceRepo && svc.Repo != nil {
			spec.Image = "built-from-repo/" + svc.Name // Built when deployed
		}
		spec.Variables = map[string]string{}
		var secrets []render.Secret
		for _, v := range svc.Variables {
			if v.Secret {
				secrets = append(secrets, render.Secret{ID: "generated", Name: v.Name, Version: 1})
				continue
			}
			spec.Variables[v.Name] = v.Value
		}
		apps = append(apps, render.App{ID: svc.Key, Name: svc.Name, Spec: spec, Image: spec.Image, Secrets: secrets})
	}
	payload, err := render.EnvironmentBundle(env, apps, "cluster", 1)
	if err != nil {
		s.fail(w, r, badRequest(fmt.Sprintf("the template can't be rendered: %v", err)))
		return
	}
	out := struct {
		Source  string           `json:"source"`
		Objects []map[string]any `json:"objects"`
	}{source, []map[string]any{}}
	for _, m := range payload.Manifests {
		var obj map[string]any
		if err := json.Unmarshal(m, &obj); err != nil {
			s.internal(w, r, err)
			return
		}
		if md, _ := obj["metadata"].(map[string]any); md != nil {
			if labels, _ := md["labels"].(map[string]any); labels["aduana.io/app"] != nil {
				out.Objects = append(out.Objects, obj)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}
