package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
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
