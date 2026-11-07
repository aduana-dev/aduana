package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"ek8s/backend/internal/audit"
	"ek8s/backend/internal/store"
)

type connectionRequest struct {
	From uuid.UUID `json:"from"`
	To   uuid.UUID `json:"to"`
}

// createConnection records a pending change. Traffic opens when the Environment deploys.
func (s *Server) createConnection(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req connectionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.From == req.To {
		s.fail(w, r, badRequest("an app can't connect to itself"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var c store.Connection
	ev := audit.Event{Action: "connection.create", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		// Both apps must belong to this Environment.
		from, err := q.GetApp(ctx, store.GetAppParams{ID: req.From, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		to, err := q.GetApp(ctx, store.GetAppParams{ID: req.To, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"from": from.Name, "to": to.Name}
		c, err = q.CreateConnection(ctx, store.CreateConnectionParams{EnvironmentID: env.ID, FromAppID: req.From, ToAppID: req.To, CreatedBy: &by})
		if err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "connectionID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "connection.delete", TargetType: "connection", TargetID: id.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		c, err := q.GetConnection(ctx, store.GetConnectionParams{ID: id, EnvironmentID: env.ID})
		if err != nil {
			return err
		}
		// A connection that never went live can simply go. A live one stays open until deploy.
		if c.State == "added" {
			err = q.DeleteConnection(ctx, id)
		} else {
			err = q.MarkConnectionRemoving(ctx, id)
		}
		if err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deployEnvironment applies every pending change as one bundle.
func (s *Server) deployEnvironment(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "environment.deploy", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		apps, err := q.EnvironmentAppsForUpdate(ctx, env.ID)
		if err != nil {
			return err
		}
		connections, err := q.ListConnections(ctx, env.ID)
		if err != nil {
			return err
		}
		// A repo app deploys itself after its first build; until then it has no image.
		linked, err := q.EnvironmentRepoApps(ctx, env.ID)
		if err != nil {
			return err
		}
		waiting := map[uuid.UUID]bool{}
		for _, id := range linked {
			waiting[id] = true
		}
		ready := apps[:0:0]
		for _, a := range apps {
			if a.DeployedRevision != nil || !waiting[a.ID] {
				ready = append(ready, a)
			}
		}
		apps = ready
		// Apps whose running configuration changes, by revision or by a connection.
		changed := map[uuid.UUID]bool{}
		for _, a := range apps {
			if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
				changed[a.ID] = true
			}
		}
		described := []string{}
		for _, c := range connections {
			if c.State != "live" {
				changed[c.FromAppID] = true
				described = append(described, fmt.Sprintf("%s %s -> %s", c.State, c.FromName, c.ToName))
			}
		}
		if len(changed) == 0 {
			return conflict("there's nothing to deploy")
		}
		if err := q.DropRemovedConnections(ctx, env.ID); err != nil {
			return err
		}
		if err := q.ActivateConnections(ctx, env.ID); err != nil {
			return err
		}
		names := []string{}
		for _, a := range apps {
			if a.DeployedRevision == nil || *a.DeployedRevision != a.LatestRevision {
				if err := q.SetDeployedRevision(ctx, store.SetDeployedRevisionParams{ID: a.ID, DeployedRevision: &a.LatestRevision}); err != nil {
					return err
				}
			}
			if changed[a.ID] {
				names = append(names, a.Name)
			}
		}
		project, err := q.GetProject(ctx, env.ProjectID)
		if err != nil {
			return err
		}
		bundle, err := s.buildEnvironmentBundle(ctx, q, locked, project)
		if err != nil {
			return err
		}
		for _, a := range apps {
			if changed[a.ID] {
				if _, err := q.CreateDeployment(ctx, store.CreateDeploymentParams{
					AppID: a.ID, AppRevision: a.LatestRevision, BundleID: bundle.ID, TriggeredBy: &by,
				}); err != nil {
					return err
				}
			}
		}
		ev.Changes = map[string]any{"apps": names, "connections": described, "bundleRevision": bundle.Revision}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// environmentEvents tells a canvas when to refresh. It carries no data, so what a viewer
// sees still goes through the normal permission-checked reads.
func (s *Server) environmentEvents(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if errors.Is(err, pgx.ErrNoRows) {
		s.fail(w, r, errNotFound)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.internal(w, r, errors.New("streaming is not supported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	events, cancel := s.hub.subscribe(env.ID)
	defer cancel()
	keepAlive := time.NewTicker(25 * time.Second)
	defer keepAlive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-events:
			fmt.Fprint(w, "data: changed\n\n")
		case <-keepAlive.C:
			fmt.Fprint(w, ": keep-alive\n\n")
		}
		flusher.Flush()
	}
}
