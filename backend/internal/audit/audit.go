// Package audit records every action in the same transaction as the change it describes.
package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aduana/backend/internal/store"
)

const (
	OutcomeSuccess = "success"
	OutcomeDenied  = "denied"
	OutcomeFailed  = "failed"
)

// Actor is who performed an action.
type Actor struct {
	Type  string // user, agent, system, anonymous
	ID    *uuid.UUID
	Label string // Name and email at that moment, kept if the user is later deleted
}

var System = Actor{Type: "system", Label: "aduana"}

// Meta is the request context stored with a record.
type Meta struct {
	RequestID string
	IP        string
	UserAgent string
}

type ctxKey int

const (
	actorKey ctxKey = iota
	metaKey
)

func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey, a)
}

func WithMeta(ctx context.Context, m Meta) context.Context {
	return context.WithValue(ctx, metaKey, m)
}

func ActorFrom(ctx context.Context) Actor {
	if a, ok := ctx.Value(actorKey).(Actor); ok {
		return a
	}
	return Actor{Type: "anonymous", Label: "anonymous"}
}

// MetaFrom returns the request context set by WithMeta.
func MetaFrom(ctx context.Context) Meta { return metaFrom(ctx) }

func metaFrom(ctx context.Context) Meta {
	m, _ := ctx.Value(metaKey).(Meta)
	return m
}

// Event describes one action. Changes must never contain secret values.
type Event struct {
	Action     string
	TargetType string
	TargetID   string
	ProjectID  *uuid.UUID
	Outcome    string // Defaults to success
	Changes    any
}

type Recorder struct {
	pool *pgxpool.Pool
}

func NewRecorder(pool *pgxpool.Pool) *Recorder { return &Recorder{pool: pool} }

// ErrNoChange is what fn returns to Mutate when it finds nothing left to do, such as work
// another process already did. The transaction rolls back and nothing is recorded.
var ErrNoChange = errors.New("audit: nothing changed")

// Mutate runs fn and writes the audit record in one transaction, so a change cannot
// succeed without its record. If fn fails, the change is rolled back and a failed
// record is written on its own. fn may edit ev, such as to fill in a new target ID.
func (r *Recorder) Mutate(ctx context.Context, ev Event, fn func(q *store.Queries, ev *Event) error) error {
	events := []Event{ev}
	return r.MutateEach(ctx, events, func(q *store.Queries) error { return fn(q, &events[0]) })
}

// MutateEach is Mutate for one change to several targets: everything fn does and a record
// for each of the events are written in one transaction, or none of it. fn may edit them.
func (r *Recorder) MutateEach(ctx context.Context, events []Event, fn func(q *store.Queries) error) error {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := fn(q); err != nil {
			return err
		}
		for _, ev := range events {
			if err := insert(ctx, q, ev); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrNoChange) {
		for _, failed := range events {
			failed.Outcome = OutcomeFailed
			failed.Changes = map[string]any{"error": err.Error()}
			if recErr := r.Record(context.WithoutCancel(ctx), failed); recErr != nil {
				slog.Error("audit: recording failed action", "action", failed.Action, "error", recErr)
			}
		}
	}
	return err
}

// Record writes a record on its own, for events with no state change to pair with.
func (r *Recorder) Record(ctx context.Context, ev Event) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		return insert(ctx, store.New(tx), ev)
	})
}

// Deny records a rejected attempt in its own transaction, so it survives the rejection.
func (r *Recorder) Deny(ctx context.Context, ev Event) error {
	ev.Outcome = OutcomeDenied
	return r.Record(context.WithoutCancel(ctx), ev)
}

func insert(ctx context.Context, q *store.Queries, ev Event) error {
	if ev.Outcome == "" {
		ev.Outcome = OutcomeSuccess
	}
	changes := []byte("{}")
	if ev.Changes != nil {
		b, err := json.Marshal(ev.Changes)
		if err != nil {
			return fmt.Errorf("audit: encoding changes: %w", err)
		}
		changes = b
	}
	actor, meta := ActorFrom(ctx), metaFrom(ctx)
	_, err := q.InsertAuditEvent(ctx, store.InsertAuditEventParams{
		ActorType:  actor.Type,
		ActorID:    actor.ID,
		ActorLabel: actor.Label,
		Action:     ev.Action,
		TargetType: ev.TargetType,
		TargetID:   ev.TargetID,
		ProjectID:  ev.ProjectID,
		Outcome:    ev.Outcome,
		Changes:    changes,
		RequestID:  meta.RequestID,
		Ip:         meta.IP,
		UserAgent:  meta.UserAgent,
	})
	if err != nil {
		return fmt.Errorf("audit: writing record: %w", err)
	}
	return nil
}
