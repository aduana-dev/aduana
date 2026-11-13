package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

type duplicateRequest struct {
	Name string `json:"name"`
}

// duplicateApp creates a new app in the same Environment from another app's latest
// settings. The copy is never deployed on its own, and some things don't carry over:
//   - routes, since a host and path belong to one app on the cluster;
//   - secrets, whose values stay with the app they were set on;
//   - security and network settings, unless the person may set them, as on create.
//
// An app built from a repo stays linked to the same repo and branch, and builds itself.
func (s *Server) duplicateApp(w http.ResponseWriter, r *http.Request) {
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
	var req duplicateRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := render.ValidName(req.Name, 40); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	eff, err := authz.Load(ctx, s.q, by)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var created store.App
	ev := audit.Event{Action: "app.duplicate", TargetType: "app", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		src, err := q.GetApp(ctx, store.GetAppParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		spec, err := latestSpec(ctx, q, id, src.LatestRevision)
		if err != nil {
			return err
		}
		spec.Routes = nil
		if !eff.Can(authz.AppSecurity, &env.ProjectID) {
			spec.Security = render.SecuritySpec{}
		}
		if !eff.Can(authz.AppNetworkPolicies, &env.ProjectID) {
			if spec.Network, err = defaultNetwork(ctx, q); err != nil {
				return err
			}
		}
		link, err := q.GetRepoLink(ctx, id)
		fromRepo := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if fromRepo {
			reg, err := q.GetRegistry(ctx, env.ClusterID)
			if err != nil {
				return badRequest("this cluster needs a registry before it can build apps. Ask your Platform team")
			}
			spec.Image = reg.Host + "/building/" + req.Name + ":first-build"
		}
		if err := s.checkSpec(ctx, q, env, uuid.Nil, &spec); err != nil {
			return err
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		created, err = q.CreateApp(ctx, store.CreateAppParams{EnvironmentID: env.ID, Name: req.Name, CreatedBy: &by})
		if err != nil {
			return err
		}
		ev.TargetID = created.ID.String()
		ev.Changes = map[string]any{"name": req.Name, "app": req.Name, "from": src.Name}
		if err := newRevision(ctx, q, created.ID, 1, raw, by); err != nil {
			return err
		}
		if fromRepo {
			return q.CreateRepoLink(ctx, store.CreateRepoLinkParams{
				AppID: created.ID, GitConnectionID: link.GitConnectionID, Repo: link.Repo, Branch: link.Branch, DockerfilePath: link.DockerfilePath,
			})
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}
