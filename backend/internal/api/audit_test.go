package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// sealAll seals everything committed so far, waiting out the seal delay.
func (e *env) sealAll() int {
	e.t.Helper()
	time.Sleep(6 * time.Second)
	n, err := e.rec.Seal(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestAppRoleCannotChangeHistory(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/projects", nameRequest{"History"}) // Something for the trigger to guard
	for _, stmt := range []string{
		"UPDATE audit_events SET action = 'x'",
		"DELETE FROM audit_events",
		"TRUNCATE audit_events",
		"UPDATE audit_seals SET hash = ''",
		"DELETE FROM audit_seals",
		"DROP TABLE audit_events",
	} {
		if _, err := e.app.Exec(ctx, stmt); err == nil {
			t.Errorf("app role ran: %s", stmt)
		} else if !strings.Contains(err.Error(), "permission denied") && !strings.Contains(err.Error(), "must be owner") {
			t.Errorf("%s: unexpected error %v", stmt, err)
		}
	}
	// The trigger also stops the owner role.
	if _, err := e.owner.Exec(ctx, "UPDATE audit_events SET action = 'x'"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("owner edited history: %v", err)
	}
	if _, err := e.owner.Exec(ctx, "DELETE FROM audit_events"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("owner deleted history: %v", err)
	}
}

func TestChainDetectsTampering(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, _ := e.signInAdmin()
	for _, name := range []string{"One", "Uno", "Eins", "Un", "Um"} {
		admin.must(201, "POST", "/projects", nameRequest{name})
	}
	if n := e.sealAll(); n < 5 {
		t.Fatalf("sealed only %d records", n)
	}
	res, err := e.rec.Verify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Checked < 5 {
		t.Fatalf("clean chain failed: %+v", res)
	}

	// Sealing again adds nothing, and new records extend the same chain.
	if n, _ := e.rec.Seal(ctx); n != 0 {
		t.Fatalf("resealed %d records", n)
	}
	admin.must(201, "POST", "/projects", nameRequest{"Two"})
	e.sealAll()
	if res, _ := e.rec.Verify(ctx); !res.OK {
		t.Fatalf("extended chain failed: %+v", res)
	}

	// A superuser disables the trigger and rewrites a record.
	for _, stmt := range []string{
		"ALTER TABLE audit_events DISABLE TRIGGER USER",
		"SET session_replication_role = replica",
		"UPDATE audit_events SET actor_label = 'someone else' WHERE action = 'project.create'",
		"SET session_replication_role = DEFAULT",
	} {
		if _, err := e.super.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	res, err = e.rec.Verify(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.BrokenAt == nil {
		t.Fatalf("tampering went unnoticed: %+v", res)
	}
}

func TestChainDetectsDeletion(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/projects", nameRequest{"One"})
	e.sealAll()
	for _, stmt := range []string{
		"SET session_replication_role = replica",
		"DELETE FROM audit_events WHERE action = 'project.create'",
		"SET session_replication_role = DEFAULT",
	} {
		if _, err := e.super.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if res, _ := e.rec.Verify(ctx); res.OK {
		t.Fatal("deleted record went unnoticed")
	}
}

func TestRetentionDropsOldMonthsAndChainStillVerifies(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.owner.Exec(ctx, `CREATE TABLE audit_events_2020_01 PARTITION OF audit_events
		FOR VALUES FROM ('2020-01-01') TO ('2020-02-01')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.owner.Exec(ctx, "GRANT SELECT, INSERT ON audit_events_2020_01 TO aduana_app"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Exec(ctx, `INSERT INTO audit_events (occurred_at, actor_type, actor_label, action, target_type, target_id, outcome)
		VALUES ('2020-01-15', 'system', 'aduana', 'old.event', 'x', 'x', 'success')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.rec.Seal(ctx); err != nil {
		t.Fatal(err)
	}
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/projects", nameRequest{"New"})
	e.sealAll()

	if err := e.jobs.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	var old, seals int
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM audit_events WHERE action = 'old.event'").Scan(&old); err != nil {
		t.Fatal(err)
	}
	if old != 0 {
		t.Fatal("expired record survived")
	}
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM audit_seals WHERE event_occurred_at < '2021-01-01'").Scan(&seals); err != nil {
		t.Fatal(err)
	}
	if seals != 0 {
		t.Fatal("expired seal survived")
	}
	if res, err := e.rec.Verify(ctx); err != nil || !res.OK {
		t.Fatalf("chain broke after retention: %+v %v", res, err)
	}
	if !hasEvent(admin.audit(""), "audit.retention", "success") {
		t.Fatal("retention was not audited")
	}
}
