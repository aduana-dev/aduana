package api

import (
	"context"
	"errors"
	"testing"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/store"
)

// Every change in aduana goes through Mutate, so a change and its record must always
// succeed or fail together.
func TestMutateKeepsTheChangeAndItsRecordTogether(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	var team store.Team
	admin.must(201, "POST", "/teams", createTeamRequest{Name: "Before"}).json(t, &team)
	name := func() string {
		t.Helper()
		var n string
		if err := e.app.QueryRow(context.Background(), "SELECT name FROM teams WHERE id = $1", team.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	records := func(action, outcome string) int {
		return e.count("SELECT count(*) FROM audit_events WHERE action = $1 AND outcome = $2", action, outcome)
	}
	rename := func(ctx context.Context, q *store.Queries, to string) error {
		return q.RenameTeam(ctx, store.RenameTeamParams{ID: team.ID, Name: to})
	}
	boom := errors.New("boom")

	t.Run("success", func(t *testing.T) {
		err := e.rec.Mutate(context.Background(), audit.Event{Action: "test.ok"}, func(q *store.Queries, _ *audit.Event) error {
			return rename(context.Background(), q, "Changed")
		})
		if err != nil || name() != "Changed" || records("test.ok", "success") != 1 {
			t.Fatalf("err %v, name %q, records %d", err, name(), records("test.ok", "success"))
		}
	})
	t.Run("the change fails", func(t *testing.T) {
		err := e.rec.Mutate(context.Background(), audit.Event{Action: "test.fail"}, func(q *store.Queries, _ *audit.Event) error {
			if err := rename(context.Background(), q, "Half done"); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) || name() != "Changed" {
			t.Fatalf("err %v, name %q", err, name())
		}
		if records("test.fail", "failed") != 1 || records("test.fail", "success") != 0 {
			t.Fatal("want exactly one failed record")
		}
	})
	t.Run("the record fails", func(t *testing.T) {
		err := e.rec.Mutate(context.Background(), audit.Event{Action: "test.record"}, func(q *store.Queries, ev *audit.Event) error {
			ev.Changes = make(chan int) // Can't be encoded, so the record can't be written
			return rename(context.Background(), q, "Unrecorded")
		})
		if err == nil || name() != "Changed" {
			t.Fatalf("an unrecorded change went through: err %v, name %q", err, name())
		}
		if records("test.record", "failed") != 1 {
			t.Fatal("the failure itself wasn't recorded")
		}
	})
	t.Run("nothing to do", func(t *testing.T) {
		err := e.rec.Mutate(context.Background(), audit.Event{Action: "test.none"}, func(q *store.Queries, _ *audit.Event) error {
			if err := rename(context.Background(), q, "Unwanted"); err != nil {
				return err
			}
			return audit.ErrNoChange
		})
		if !errors.Is(err, audit.ErrNoChange) || name() != "Changed" {
			t.Fatalf("err %v, name %q", err, name())
		}
		if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'test.none'"); n != 0 {
			t.Fatalf("%d records for no change", n)
		}
	})
	t.Run("the caller goes away", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		err := e.rec.Mutate(ctx, audit.Event{Action: "test.cancel"}, func(q *store.Queries, _ *audit.Event) error {
			if err := rename(ctx, q, "Abandoned"); err != nil {
				return err
			}
			cancel()
			return nil
		})
		if err == nil || name() != "Changed" {
			t.Fatalf("an abandoned change went through: err %v, name %q", err, name())
		}
		if records("test.cancel", "failed") != 1 {
			t.Fatal("the abandoned change wasn't recorded")
		}
	})
}
