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
	"aduana/backend/internal/dbtrace"
	"aduana/backend/internal/secure"
	"aduana/backend/migrations"
	"aduana/obs"
)

// version is the release this binary was built for. The image build sets it.
var version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("aduana-backend stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// First, so that every line is JSON, including what is wrong with the settings.
	flush, err := obs.Setup(ctx, "aduana-backend", version)
	if err != nil {
		return err
	}
	defer func() {
		// What is still buffered goes out even when ctx has ended.
		end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := flush(end); err != nil {
			slog.WarnContext(ctx, "telemetry: flushing", "error", err)
		}
	}()
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	if err := migrate(ctx, cfg.MigrateDatabaseURL); err != nil {
		return fmt.Errorf("migrating: %w", err)
	}
	queries := dbtrace.New()
	pool, err := connect(ctx, cfg.DatabaseURL, "app", queries)
	if err != nil {
		return err
	}
	defer pool.Close()
	owner, err := connect(ctx, cfg.MigrateDatabaseURL, "owner", queries)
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

	// net/http reports a panic in a handler, a failed TLS handshake and the like through
	// this logger. Without it they would be the only lines that aren't JSON.
	serverLog := slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn)
	httpServer := &http.Server{
		Addr: cfg.HTTPAddr, Handler: srv.Handler(), ErrorLog: serverLog,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	errs := make(chan error, 1)
	go func() {
		slog.InfoContext(ctx, "listening", "addr", cfg.HTTPAddr)
		errs <- httpServer.ListenAndServe()
	}()
	var peerServer *http.Server
	if cfg.PeerAddr != "" {
		peerServer = &http.Server{Addr: cfg.PeerAddr, Handler: srv.PeerHandler(), ErrorLog: serverLog, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
		go func() {
			slog.InfoContext(ctx, "listening for replicas", "addr", cfg.PeerAddr, "advertised", cfg.PeerURL)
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

// connect opens a pool whose queries are timed and traced, and whose use is reported
// under name.
func connect(ctx context.Context, dsn, name string, queries *dbtrace.Tracer) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = queries
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := dbtrace.WatchPool(pool, name); err != nil {
		slog.WarnContext(ctx, "telemetry: watching the database pool", "pool", name, "error", err)
	}
	return pool, nil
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
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS, goose.WithSessionLocker(locker), goose.WithSlog(slog.Default()))
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
