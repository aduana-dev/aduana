package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aduana/backend/internal/store"
)

const (
	sealLockID = 0x656b3873 // Advisory lock: one sealer across replicas
	sealBatch  = 500
	// Records this fresh may still be in an open transaction's neighbourhood; the
	// anti-join in UnsealedEvents picks up any that commit late.
	sealDelay = 5 * time.Second
	// How far behind the newest seal to look for records that committed late.
	sealLookback = time.Hour
)

// canonical is the exact content covered by a record's hash.
type canonical struct {
	ID         uuid.UUID  `json:"id"`
	Seq        int64      `json:"seq"`
	OccurredAt int64      `json:"occurredAt"` // Microseconds, as stored
	ActorType  string     `json:"actorType"`
	ActorID    *uuid.UUID `json:"actorId"`
	ActorLabel string     `json:"actorLabel"`
	Action     string     `json:"action"`
	TargetType string     `json:"targetType"`
	TargetID   string     `json:"targetId"`
	ProjectID  *uuid.UUID `json:"projectId"`
	Outcome    string     `json:"outcome"`
	Changes    string     `json:"changes"`
	RequestID  string     `json:"requestId"`
	IP         string     `json:"ip"`
	UserAgent  string     `json:"userAgent"`
}

func chainHash(prev []byte, c canonical) ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write(prev)
	h.Write(b)
	return h.Sum(nil), nil
}

// Seal chains committed records so that later edits can be detected. It runs apart
// from request handling, so writes never wait on a shared lock.
func (r *Recorder) Seal(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := r.sealBatch(ctx)
		total += n
		if err != nil || n < sealBatch {
			return total, err
		}
	}
}

func (r *Recorder) sealBatch(ctx context.Context) (int, error) {
	sealed := 0
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var locked bool
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", sealLockID).Scan(&locked); err != nil {
			return err
		}
		if !locked {
			return nil
		}
		q := store.New(tx)
		prev := make([]byte, sha256.Size)
		since := time.Time{}
		last, err := q.LastSeal(ctx)
		switch {
		case err == nil:
			prev = last.Hash
			since = last.EventOccurredAt.Add(-sealLookback)
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		events, err := q.UnsealedEvents(ctx, store.UnsealedEventsParams{
			Before: time.Now().Add(-sealDelay), Since: since, PageSize: sealBatch,
		})
		if err != nil {
			return err
		}
		for _, e := range events {
			hash, err := chainHash(prev, canonical{
				ID: e.ID, Seq: e.Seq, OccurredAt: e.OccurredAt.UnixMicro(), ActorType: e.ActorType,
				ActorID: e.ActorID, ActorLabel: e.ActorLabel, Action: e.Action, TargetType: e.TargetType,
				TargetID: e.TargetID, ProjectID: e.ProjectID, Outcome: e.Outcome, Changes: string(e.Changes),
				RequestID: e.RequestID, IP: e.Ip, UserAgent: e.UserAgent,
			})
			if err != nil {
				return err
			}
			if err := q.InsertSeal(ctx, store.InsertSealParams{
				EventID: e.ID, EventOccurredAt: e.OccurredAt, PrevHash: prev, Hash: hash,
			}); err != nil {
				return err
			}
			prev = hash
			sealed++
		}
		return nil
	})
	return sealed, err
}

// Integrity is the result of the latest chain check.
type Integrity struct {
	OK        bool      `json:"ok"`
	Checked   int       `json:"checked"`
	BrokenAt  *int64    `json:"brokenAt,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// Verify walks the chain from the oldest kept seal, which retention may have moved.
func (r *Recorder) Verify(ctx context.Context) (Integrity, error) {
	q := store.New(r.pool)
	res := Integrity{OK: true, CheckedAt: time.Now()}
	var prev []byte
	after := int64(0)
	for {
		rows, err := q.SealsAfter(ctx, store.SealsAfterParams{After: after, PageSize: 1000})
		if err != nil {
			return res, err
		}
		for _, s := range rows {
			fail := func(reason string) (Integrity, error) {
				res.OK, res.Reason = false, reason
				no := s.SealNo
				res.BrokenAt = &no
				return res, nil
			}
			if prev != nil && !bytes.Equal(s.PrevHash, prev) {
				return fail("seal does not follow the previous seal")
			}
			if !s.EventFound {
				return fail("sealed record is missing")
			}
			hash, err := chainHash(s.PrevHash, canonical{
				ID: s.EventID, Seq: *s.Seq, OccurredAt: s.OccurredAt.UnixMicro(), ActorType: *s.ActorType,
				ActorID: s.ActorID, ActorLabel: *s.ActorLabel, Action: *s.Action, TargetType: *s.TargetType,
				TargetID: *s.TargetID, ProjectID: s.ProjectID, Outcome: *s.Outcome, Changes: string(s.Changes),
				RequestID: *s.RequestID, IP: *s.Ip, UserAgent: *s.UserAgent,
			})
			if err != nil {
				return res, err
			}
			if !bytes.Equal(hash, s.Hash) {
				return fail("record content does not match its seal")
			}
			prev, after = s.Hash, s.SealNo
			res.Checked++
		}
		if len(rows) < 1000 {
			return res, nil
		}
	}
}

// Jobs runs sealing, chain checks, and partition upkeep until ctx ends.
type Jobs struct {
	Recorder        *Recorder
	Owner           *pgxpool.Pool // Partition changes need the owner role
	RetentionMonths int

	mu   sync.RWMutex
	last *Integrity
}

// Last returns the latest chain check, if one has finished.
func (j *Jobs) Last() *Integrity {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.last
}

// CheckNow verifies the chain and stores the result.
func (j *Jobs) CheckNow(ctx context.Context) error {
	res, err := j.Recorder.Verify(ctx)
	if err != nil {
		return err
	}
	if !res.OK {
		slog.ErrorContext(ctx, "audit: chain is broken", "seal", res.BrokenAt, "reason", res.Reason)
	}
	j.mu.Lock()
	j.last = &res
	j.mu.Unlock()
	return nil
}

func (j *Jobs) Maintain(ctx context.Context) error {
	if _, err := j.Owner.Exec(ctx, "SELECT audit_ensure_partitions(2)"); err != nil {
		return fmt.Errorf("creating partitions: %w", err)
	}
	var dropped int
	if err := j.Owner.QueryRow(ctx, "SELECT audit_drop_expired($1)", j.RetentionMonths).Scan(&dropped); err != nil {
		return fmt.Errorf("dropping expired partitions: %w", err)
	}
	if dropped > 0 {
		return j.Recorder.Record(ctx, Event{
			Action: "audit.retention", TargetType: "audit", TargetID: "partitions",
			Changes: map[string]any{"droppedMonths": dropped},
		})
	}
	return nil
}

func (j *Jobs) Run(ctx context.Context) {
	ctx = WithActor(ctx, System)
	seal := time.NewTicker(time.Minute)
	check := time.NewTicker(time.Hour)
	upkeep := time.NewTicker(24 * time.Hour)
	defer seal.Stop()
	defer check.Stop()
	defer upkeep.Stop()
	run := func(name string, fn func(context.Context) error) {
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "audit: job failed", "job", name, "error", err)
		}
	}
	sealOnce := func(ctx context.Context) error { _, err := j.Recorder.Seal(ctx); return err }
	run("maintain", j.Maintain)
	run("seal", sealOnce)
	run("check", j.CheckNow)
	for {
		select {
		case <-ctx.Done():
			return
		case <-seal.C:
			run("seal", sealOnce)
		case <-check.C:
			run("check", j.CheckNow)
		case <-upkeep.C:
			run("maintain", j.Maintain)
		}
	}
}
