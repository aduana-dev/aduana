// Command aduana-backend serves the aduana API.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"aduana/backend/internal/api"
	"aduana/backend/internal/audit"
	"aduana/backend/internal/config"
	"aduana/backend/internal/secure"
	"aduana/backend/migrations"
)

func main() {
	if err := run(); err != nil {
		slog.Error("aduana-backend stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := migrate(ctx, cfg.MigrateDatabaseURL); err != nil {
		return fmt.Errorf("migrating: %w", err)
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	owner, err := pgxpool.New(ctx, cfg.MigrateDatabaseURL)
	if err != nil {
		return err
	}
	defer owner.Close()

	keys, err := secure.NewKeys(cfg.MasterKey)
	if err != nil {
		return err
	}
	rec := audit.NewRecorder(pool)
	jobs := &audit.Jobs{Recorder: rec, Owner: owner, RetentionMonths: cfg.AuditRetentionMonths}
	srv := api.New(cfg, pool, rec, jobs, keys)
	srv.CheckRoleGroups(ctx)
	go jobs.Run(ctx)
	go srv.Run(ctx)

	httpServer := &http.Server{
		Addr: cfg.HTTPAddr, Handler: srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	errs := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.HTTPAddr)
		errs <- httpServer.ListenAndServe()
	}()
	var peerServer *http.Server
	if cfg.PeerAddr != "" {
		peerServer = &http.Server{Addr: cfg.PeerAddr, Handler: srv.PeerHandler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
		go func() {
			slog.Info("listening for replicas", "addr", cfg.PeerAddr, "advertised", cfg.PeerURL)
			errs <- peerServer.ListenAndServe()
		}()
	}
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if peerServer != nil {
		_ = peerServer.Shutdown(shutdown) // Forwarded streams end with their viewers' anyway.
	}
	if err := httpServer.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// migrate brings the schema up to date. Replicas that start together take turns: the first
// holds an advisory lock while it migrates, and the others then find nothing left to do.
// Without the lock they deadlock on each other's tables.
func migrate(ctx context.Context, dsn string) error {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	// Try every second, for up to 5 minutes.
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 300))
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker))
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
