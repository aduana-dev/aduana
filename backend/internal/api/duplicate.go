package api

import (
	"context"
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
//   - network settings, unless the person may set them, as on create. Security overrides are copied.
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
		created, err = s.copyApp(ctx, q, eff, env, env, src, req.Name, by)
		if err != nil {
			return err
		}
		ev.TargetID = created.ID.String()
		ev.Changes = map[string]any{"name": req.Name, "app": req.Name, "from": src.Name}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// copyApp creates an app called name in to from src's latest settings in from, following
// the rules duplicateApp describes. When the environments differ, network rules that name
// from move to to, and rules naming any other environment are dropped.
func (s *Server) copyApp(ctx context.Context, q *store.Queries, eff *authz.Effective, from, to store.Environment, src store.App, name string, by uuid.UUID) (store.App, error) {
	spec, err := latestSpec(ctx, q, src.ID, src.LatestRevision)
	if err != nil {
		return store.App{}, err
	}
	spec.Routes = nil
	spec.Security = render.SecuritySpec{} // Filled in at deploy
	if from.ID != to.ID {
		spec.Network = retargetNetwork(spec.Network, from.ID.String(), to.ID.String())
	}
	link, err := q.GetRepoLink(ctx, src.ID)
	fromRepo := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return store.App{}, err
	}
	if fromRepo {
		reg, err := q.GetRegistry(ctx, to.ClusterID)
		if err != nil {
			return store.App{}, badRequest("this cluster needs a registry before it can build apps. Ask your Platform team")
		}
		spec.Image, spec.ImageBuilder = reg.Host+"/building/"+name+":first-build", ""
	}
	if err := s.checkSpec(ctx, q, to, uuid.Nil, &spec); err != nil {
		return store.App{}, err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return store.App{}, err
	}
	created, err := q.CreateApp(ctx, store.CreateAppParams{EnvironmentID: to.ID, Name: name, CreatedBy: &by})
	if err != nil {
		return store.App{}, err
	}
	if err := newRevision(ctx, q, created.ID, 1, raw, by); err != nil {
		return store.App{}, err
	}
	if err := copyAppSecurity(ctx, q, src.ID, created.ID, &by); err != nil {
		return store.App{}, err
	}
	if err := q.CopyBaseUpdateMode(ctx, store.CopyBaseUpdateModeParams{ToAppID: created.ID, FromAppID: src.ID, UpdatedBy: &by}); err != nil {
		return store.App{}, err
	}
	if fromRepo {
		err = q.CreateRepoLink(ctx, store.CreateRepoLinkParams{
			AppID: created.ID, GitConnectionID: link.GitConnectionID, Repo: link.Repo, Branch: link.Branch, DockerfilePath: link.DockerfilePath, WaitForCi: link.WaitForCi,
			BuildContext: link.BuildContext, BuildTarget: link.BuildTarget, BuildArgs: link.BuildArgs,
			Builder: link.Builder, StaticSite: link.StaticSite, StaticScript: link.StaticScript, StaticOutput: link.StaticOutput,
		})
		return created, err
	}
	// The copy follows the same tags. It deploys them right away only if the person copying
	// may deploy there.
	err = q.CopyAutoDeploy(ctx, store.CopyAutoDeployParams{
		ToAppID: created.ID, FromAppID: src.ID, AllowDeployNow: eff.CanIn(authz.AppDeploy, to.ProjectID, to.Name), UpdatedBy: &by,
	})
	return created, err
}

// retargetNetwork points workload peers that name environment from at to instead, and drops
// peers naming any other environment, which rules can't reach. A rule that loses all its
// peers is dropped too, since a rule without peers would allow everything.
func retargetNetwork(n render.NetworkSpec, from, to string) render.NetworkSpec {
	fix := func(rules []render.PolicyRule) []render.PolicyRule {
		out := make([]render.PolicyRule, 0, len(rules))
		for _, r := range rules {
			peers := make([]render.Peer, 0, len(r.Peers))
			for _, p := range r.Peers {
				if p.Kind == render.PeerWorkload {
					if p.Environment == from {
						p.Environment = to
					}
					if p.Environment != to {
						continue
					}
				}
				peers = append(peers, p)
			}
			if len(peers) > 0 || len(r.Peers) == 0 {
				r.Peers = peers
				out = append(out, r)
			}
		}
		return out
	}
	n.Ingress = fix(n.Ingress)
	n.Egress = fix(n.Egress)
	return n
}
