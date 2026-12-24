package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"aduana/backend/migrations"
)

// Replicas that start together on a database with migrations to apply take turns, rather
// than deadlocking.
func TestReplicasMigrateTogether(t *testing.T) {
	adminURL := os.Getenv("ADUANA_TEST_ADMIN_URL")
	if adminURL == "" {
		t.Skip("ADUANA_TEST_ADMIN_URL is not set")
	}
	// An upgrade, from the version where replicas were seen to deadlock. On an empty
	// database, goose's retry around creating its version table can hide the problem.
	t.Run("upgrade", func(t *testing.T) { migrateTogether(t, adminURL, 49) })
	t.Run("empty database", func(t *testing.T) { migrateTogether(t, adminURL, 0) })
}

func migrateTogether(t *testing.T, adminURL string, from int64) {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "aduana_test_" + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER aduana_owner"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") }()
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("aduana_owner", "aduana_owner_dev")
	u.Path = "/" + name
	dsn := u.String()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if from > 0 {
		if _, err := provider.UpTo(ctx, from); err != nil {
			t.Fatal(err)
		}
	}

	const replicas = 3
	start, errs := make(chan struct{}), make(chan error, replicas)
	for range replicas {
		go func() {
			<-start
			errs <- migrate(ctx, dsn)
		}()
	}
	close(start)
	for range replicas {
		if err := <-errs; err != nil {
			t.Errorf("a replica failed to migrate: %v", err)
		}
	}
	if pending, err := provider.HasPending(ctx); err != nil || pending {
		t.Errorf("migrations left to apply: %v %v", pending, err)
	}
}
