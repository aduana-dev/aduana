package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

func latestSpec(ctx context.Context, q *store.Queries, appID uuid.UUID, number int32) (render.AppSpec, error) {
	var spec render.AppSpec
	raw, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: appID, Number: number})
	if err != nil {
		return spec, err
	}
	err = json.Unmarshal(raw, &spec)
	return spec, err
}

// updateAppSecurity replaces an app's workload security settings. It needs app:security.
func (s *Server) updateAppSecurity(w http.ResponseWriter, r *http.Request) {
	var req render.SecuritySpec
	env, app, ok := s.specPartRequest(w, r, &req)
	if !ok {
		return
	}
	ev := audit.Event{Action: "app.security_update", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err := s.audit.Mutate(r.Context(), ev, s.replaceSpecPart(r.Context(), env, app, req, func(spec *render.AppSpec) { spec.Security = req }, nil))
	s.finishSpecPart(w, r, err)
}

// updateAppNetwork replaces an app's network policy settings. It needs app:network_policies.
func (s *Server) updateAppNetwork(w http.ResponseWriter, r *http.Request) {
	var req render.NetworkSpec
	env, app, ok := s.specPartRequest(w, r, &req)
	if !ok {
		return
	}
	ev := audit.Event{Action: "app.network_update", TargetType: "app", TargetID: app.ID.String(), ProjectID: &env.ProjectID}
	err := s.audit.Mutate(r.Context(), ev, s.replaceSpecPart(r.Context(), env, app, req, func(spec *render.AppSpec) { spec.Network = req }, func(q *store.Queries) error {
		perms, err := authz.Load(r.Context(), q, sessionFrom(r.Context()).UserID)
		if err != nil {
			return err
		}
		canRead := func(project uuid.UUID) bool { return perms.Can(authz.ProjectRead, &project) }
		return checkNetworkRefs(r.Context(), q, env, app.Name, req, canRead)
	}))
	s.finishSpecPart(w, r, err)
}

func (s *Server) specPartRequest(w http.ResponseWriter, r *http.Request, req any) (store.Environment, store.App, bool) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return env, store.App{}, false
	}
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return env, app, false
	}
	if err := decode(r, req); err != nil {
		s.fail(w, r, err)
		return env, app, false
	}
	return env, app, true
}

func (s *Server) finishSpecPart(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// replaceSpecPart makes a new revision from the latest one with one part of the spec replaced.
func (s *Server) replaceSpecPart(ctx context.Context, env store.Environment, app store.App, part any, apply func(*render.AppSpec), check func(*store.Queries) error) func(*store.Queries, *audit.Event) error {
	by := sessionFrom(ctx).UserID
	return func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		spec, err := latestSpec(ctx, q, app.ID, locked.LatestRevision)
		if err != nil {
			return err
		}
		spec.Normalize()
		before, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		apply(&spec)
		if check != nil {
			if err := check(q); err != nil {
				return err
			}
		}
		if err := s.checkSpec(ctx, q, env, app.ID, &spec); err != nil {
			return err
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if bytes.Equal(raw, before) {
			ev.Changes = map[string]any{"unchanged": true}
			return nil // Saving the same settings again makes no revision and no pending change
		}
		ev.Changes = map[string]any{"revision": locked.LatestRevision + 1, "settings": part}
		return newRevision(ctx, q, app.ID, locked.LatestRevision+1, raw, by)
	}
}

// securityList shows security settings as text for the changes list. Defaults are left out.
func securityList(sec render.SecuritySpec) []string {
	out := []string{}
	flag := func(on bool, label string) {
		if on {
			out = append(out, label)
		}
	}
	flag(sec.RunAsRoot, "runs as root")
	flag(sec.Privileged, "privileged")
	flag(sec.AllowPrivilegeEscalation, "privilege escalation")
	flag(sec.ReadOnlyRootFilesystem, "read-only root filesystem")
	flag(sec.AutomountServiceAccountToken, "service account token mounted")
	if sec.SeccompProfile != "" && sec.SeccompProfile != render.SeccompRuntimeDefault {
		out = append(out, "seccomp "+sec.SeccompProfile)
	}
	for _, id := range []struct {
		label string
		v     *int64
	}{{"user", sec.RunAsUser}, {"group", sec.RunAsGroup}, {"fs group", sec.FSGroup}} {
		if id.v != nil {
			out = append(out, fmt.Sprintf("%s %d", id.label, *id.v))
		}
	}
	for _, c := range sec.AddCapabilities {
		out = append(out, "+"+c)
	}
	return out
}
