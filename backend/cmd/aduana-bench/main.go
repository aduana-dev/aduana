// Command aduana-bench measures how many people one aduana install serves at once. It only
// runs against the throwaway stack that deploy/bench/run.sh starts; see that script and
// the Sizing page of the operator docs.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"aduana/backend/internal/bench"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "aduana-bench:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		baseURL  = flag.String("base-url", "http://localhost:"+bench.BenchBackendPort, "the benchmark's backend")
		dbURL    = flag.String("database-url", "", "the benchmark's database, as aduana_app")
		adminURL = flag.String("admin-database-url", "", "the same database, as a superuser, for the readings")
		outDir   = flag.String("out", "bench-results", "where the report is written")
		commit   = flag.String("commit", "", "the commit under test, for the report")
		fleet    bench.FleetSize
		caps     bench.Caps
		limits   = bench.DefaultLimits()
		ramp     bench.Ramp
		only     = flag.Int("only", 0, "run one step with this many people instead of searching")
		warmup   = flag.Duration("warmup", 30*time.Second, "the shortest time people arrive and settle in before a step is measured")
		arrivals = flag.Int("arrivals", 10, "how many people a second open the app at the start of a step")
		measure  = flag.Duration("measure", 2*time.Minute, "how long each step is measured")
	)
	flag.IntVar(&fleet.Clusters, "clusters", 10, "clusters, each with a stand-in agent")
	flag.IntVar(&fleet.Projects, "projects", 60, "projects")
	flag.IntVar(&fleet.EnvsPerProject, "environments", 2, "environments per project")
	flag.IntVar(&fleet.AppsPerEnv, "apps", 25, "apps per environment")
	flag.IntVar(&ramp.Start, "start", 50, "people in the first step")
	flag.IntVar(&ramp.Max, "max", 6400, "the most people to try")
	flag.IntVar(&ramp.Refine, "refine", 3, "steps spent closing in after the first failure")
	flag.Float64Var(&caps.BackendCPUs, "backend-cpus", 0, "the backend container's CPU limit")
	flag.Float64Var(&caps.BackendMemoryMiB, "backend-memory-mib", 0, "the backend container's memory limit")
	flag.Float64Var(&caps.PostgresCPUs, "postgres-cpus", 0, "the Postgres container's CPU limit")
	flag.Float64Var(&caps.PostgresMemMiB, "postgres-memory-mib", 0, "the Postgres container's memory limit")
	flag.DurationVar(&limits.ReadP95, "limit-read-p95", limits.ReadP95, "a step fails when any kind of read's p95 is over this")
	flag.DurationVar(&limits.P99, "limit-p99", limits.P99, "a step fails when any kind of request's p99 is over this")
	flag.Float64Var(&limits.ErrorRate, "limit-errors", limits.ErrorRate, "a step fails when more than this share of requests fail")
	flag.DurationVar(&limits.EventDelay, "limit-event-delay", limits.EventDelay, "a step fails when canvases hear of status changes later than this (p95)")
	flag.Parse()

	if err := bench.CheckTarget(*baseURL, *dbURL, *adminURL); err != nil {
		return err
	}
	if fleet.Clusters < 1 || fleet.Projects < 1 || fleet.EnvsPerProject < 1 || fleet.AppsPerEnv < 1 {
		return fmt.Errorf("the fleet needs at least one cluster, project, environment and app")
	}
	most := max(ramp.Max, *only)
	if got := raiseFileLimit(); got < uint64(most)*3 {
		fmt.Fprintf(os.Stderr, "warning: this process may open %d files, and %d people need about %d; raise it with ulimit -n\n", got, most, most*3)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logf := func(format string, args ...any) {
		fmt.Printf("%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	}

	cfg, err := pgxpool.ParseConfig(*dbURL)
	if err != nil {
		return fmt.Errorf("the database URL: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "aduana-bench"
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	admin, err := pgxpool.New(ctx, *adminURL)
	if err != nil {
		return err
	}
	defer admin.Close()

	transport := &http.Transport{MaxIdleConnsPerHost: 20000, IdleConnTimeout: 90 * time.Second}
	rec, tracker := bench.NewRecorder(), bench.NewTracker()
	load := &bench.Load{Base: *baseURL, HTTP: &http.Client{Transport: transport}, Stream: &http.Client{Transport: transport}, Rec: rec, Tracker: tracker}
	seeder := &bench.Seeder{Base: *baseURL, Pool: pool, HTTP: load.HTTP, Tracker: tracker, Log: logf}
	sampler := &bench.Sampler{Admin: admin, Backend: "aduana-bench-backend", Postgres: "aduana-bench-postgres", Caps: caps}

	report := &bench.Report{Started: time.Now(), Commit: *commit, Fleet: fleet, Caps: caps, Limits: limits, Warmup: *warmup, Arrivals: *arrivals, Measure: *measure,
		Machine: fmt.Sprintf("%s/%s, %d CPUs", runtime.GOOS, runtime.GOARCH, runtime.NumCPU()), LoadAtStart: bench.HostLoad(), Cores: runtime.NumCPU()}
	if report.Busy() {
		logf("warning: this machine is busy with other work (a load of %.1f on %d cores); the numbers will be lower than on a quiet machine", report.LoadAtStart, report.Cores)
	}
	if err := seeder.Fleet(ctx, fleet); err != nil {
		return err
	}
	logf("the fleet is up: %d agents connected, %d apps reporting", len(seeder.Agents), fleet.Apps())

	step := func(people int) (bench.Step, error) {
		persons, err := seeder.People(ctx, people, bench.MCPEvery)
		if err != nil {
			return bench.Step{}, err
		}
		s := bench.Step{People: people}
		for _, p := range persons {
			if p.MCPToken != "" {
				s.Connections++
			}
		}
		count := func(of func(*bench.Agent) uint64) (n uint64) {
			for _, a := range seeder.Agents {
				n += of(a)
			}
			return n
		}
		dropsBefore := count((*bench.Agent).Drops)
		stepCtx, end := context.WithCancel(ctx)
		done := make(chan struct{})
		// People open the app a few a second, not all at once: a rush of page loads is a
		// different load from people working, and it would be measured as theirs.
		arrive := max(*warmup*2/3, time.Duration(people)*time.Second/time.Duration(max(*arrivals, 1)))
		go func() { load.RunPeople(stepCtx, persons, arrive); close(done) }()
		wait := func(d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		}
		wait(arrive + *warmup/3)
		before := count((*bench.Agent).Applies)
		rec.Start()
		sampler.Start(ctx)
		began := time.Now()
		wait(*measure)
		s.Seconds = time.Since(began).Seconds()
		s.Measured = rec.Stop()
		s.Applied = count((*bench.Agent).Applies) - before
		s.Measured.AgentDrops = count((*bench.Agent).Drops) - dropsBefore
		s.Readings = sampler.Stop(context.WithoutCancel(ctx))
		end()
		<-done
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		s.Why = bench.Judge(s.Measured, s.Readings, limits)
		s.Passed = len(s.Why) == 0
		if !s.Passed {
			s.Cause = bench.Cause(s.Measured, s.Readings, caps)
		}
		bench.Totals(&s)
		logf("%s", s.Line())
		wait(10 * time.Second) // Let the backend settle before the next step
		return s, nil
	}

	var runErr error
	if *only > 0 {
		s, err := step(*only)
		runErr = err
		if err == nil {
			report.Steps = append(report.Steps, s)
		}
	} else {
		for {
			people, more := ramp.Next()
			if !more {
				report.Complete = true
				break
			}
			s, err := step(people)
			if err != nil {
				runErr = err
				break
			}
			report.Steps = append(report.Steps, s)
			ramp.Record(people, s.Passed)
			if !s.Readings.BackendRunning {
				logf("the backend stopped, so the search ends here")
				break
			}
		}
		report.Passed, report.Failed = ramp.Answer()
	}
	if len(report.Steps) > 0 {
		path, err := report.Write(*outDir)
		if err != nil {
			return err
		}
		logf("report: %s", path)
	}
	if runErr != nil {
		return runErr
	}
	if report.Complete {
		switch {
		case report.Passed == 0:
			logf("no step passed: %d people already broke a limit", report.Failed)
		case report.Failed == 0:
			logf("%d people passed, and the limit wasn't found below -max", report.Passed)
		default:
			logf("answer: %d people at once (%d failed)", report.Passed, report.Failed)
		}
	} else if *only > 0 && !report.Steps[0].Passed {
		return fmt.Errorf("the step failed")
	}
	return nil
}

// raiseFileLimit lifts this process's open-file limit as far as it may go: every person
// holds a few connections.
func raiseFileLimit() uint64 {
	var l syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &l) != nil {
		return 0
	}
	for _, want := range []uint64{l.Max, 65536, 24576, 10240} {
		if want > l.Cur && want <= l.Max {
			try := l
			try.Cur = want
			if syscall.Setrlimit(syscall.RLIMIT_NOFILE, &try) == nil {
				return want
			}
		}
	}
	return l.Cur
}
