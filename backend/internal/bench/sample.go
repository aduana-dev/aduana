package bench

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Caps are the limits the two containers run under, as deploy/bench/run.sh set them.
type Caps struct {
	BackendCPUs      float64 `json:"backendCpus"`
	BackendMemoryMiB float64 `json:"backendMemoryMiB"`
	PostgresCPUs     float64 `json:"postgresCpus"`
	PostgresMemMiB   float64 `json:"postgresMemoryMiB"`
}

// Statement is one of the queries Postgres spent the most time on during a step.
type Statement struct {
	Query   string  `json:"query"`
	Calls   int64   `json:"calls"`
	TotalMs float64 `json:"totalMs"`
	MeanMs  float64 `json:"meanMs"`
}

// Readings are what the two containers and Postgres showed during a step. CPU is in
// cores: 1.0 is one core fully used.
type Readings struct {
	BackendCPUAvg float64 `json:"backendCpuAvg"`
	BackendCPUMax float64 `json:"backendCpuMax"`
	// AtCap is the share of readings in which the container used 90% or more of its CPU
	// limit. Load that comes in bursts shows here long before it shows in the average.
	BackendAtCap   float64 `json:"backendCpuAtCapShare"`
	PostgresAtCap  float64 `json:"postgresCpuAtCapShare"`
	BackendMemMax  float64 `json:"backendMemoryMaxMiB"`
	PostgresCPUAvg float64 `json:"postgresCpuAvg"`
	PostgresCPUMax float64 `json:"postgresCpuMax"`
	PostgresMemMax float64 `json:"postgresMemoryMaxMiB"`
	// The backend's database connections: how many it holds, and how many were running a
	// query at the instants sampled.
	Connections int `json:"backendConnections"`
	// AllBusy is the share of instants at which every connection but the one that listens
	// for notifications was running a query.
	AllBusy       float64 `json:"backendConnectionsAllBusyShare"`
	ActiveAvg     float64 `json:"backendConnectionsActiveAvg"`
	ActiveMax     int     `json:"backendConnectionsActiveMax"`
	InTransaction int     `json:"idleInTransactionMax"`
	LockWaitsMax  int     `json:"lockWaitsMax"`

	BackendRunning bool        `json:"backendRunning"`
	OOMKilled      bool        `json:"backendOomKilled"`
	HostLoad       float64     `json:"hostLoad1"`
	Top            []Statement `json:"topStatements"`
}

// Sampler reads the containers and Postgres while a step is measured.
type Sampler struct {
	Admin    *pgxpool.Pool // A superuser on the benchmark's Postgres
	Backend  string        // Container names
	Postgres string
	Caps     Caps

	mu      sync.Mutex
	r       Readings
	cpuN    int
	actN    int
	actSum  int
	cpuSumB float64
	cpuSumP float64
	capB    int
	capP    int
	busyN   int
	stop    context.CancelFunc
	done    sync.WaitGroup
}

func (s *Sampler) Start(ctx context.Context) {
	ctx, s.stop = context.WithCancel(ctx)
	s.mu.Lock()
	s.r, s.cpuN, s.actN, s.actSum, s.cpuSumB, s.cpuSumP = Readings{BackendRunning: true}, 0, 0, 0, 0, 0
	s.capB, s.capP, s.busyN = 0, 0, 0
	s.mu.Unlock()
	_, _ = s.Admin.Exec(ctx, "SELECT pg_stat_statements_reset()")
	s.done.Add(2)
	go func() {
		defer s.done.Done()
		for ctx.Err() == nil {
			s.containers(ctx)
			sleep(ctx, 2*time.Second)
		}
	}()
	go func() {
		defer s.done.Done()
		for sleep(ctx, time.Second) {
			s.connections(ctx)
		}
	}()
}

// Stop ends the sampling and returns the step's readings.
func (s *Sampler) Stop(ctx context.Context) Readings {
	s.stop()
	s.done.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.r
	if s.cpuN > 0 {
		r.BackendCPUAvg, r.PostgresCPUAvg = round2(s.cpuSumB/float64(s.cpuN)), round2(s.cpuSumP/float64(s.cpuN))
		r.BackendAtCap, r.PostgresAtCap = round2(float64(s.capB)/float64(s.cpuN)), round2(float64(s.capP)/float64(s.cpuN))
	}
	if s.actN > 0 {
		r.ActiveAvg = round2(float64(s.actSum) / float64(s.actN))
		r.AllBusy = round2(float64(s.busyN) / float64(s.actN))
	}
	r.BackendRunning, r.OOMKilled = containerState(ctx, s.Backend)
	r.HostLoad = hostLoad()
	rows, err := s.Admin.Query(ctx, `SELECT s.query, s.calls, s.total_exec_time, s.mean_exec_time
		FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid
		WHERE d.datname = $1 AND s.query NOT ILIKE '%pg_stat_%' ORDER BY s.total_exec_time DESC LIMIT 6`, BenchDatabase)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var st Statement
			if rows.Scan(&st.Query, &st.Calls, &st.TotalMs, &st.MeanMs) == nil {
				st.Query = truncate(strings.Join(strings.Fields(st.Query), " "), 160)
				st.TotalMs, st.MeanMs = round2(st.TotalMs), round2(st.MeanMs)
				r.Top = append(r.Top, st)
			}
		}
	}
	return r
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

func (s *Sampler) containers(ctx context.Context) {
	// --no-stream takes about two seconds: it reads usage twice to work out the CPU share.
	out, err := exec.CommandContext(ctx, "docker", "stats", "--no-stream", "--format", "{{.Name}}|{{.CPUPerc}}|{{.MemUsage}}", s.Backend, s.Postgres).Output()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "|")
		if len(f) != 3 {
			continue
		}
		pct, err := strconv.ParseFloat(strings.TrimSuffix(f[1], "%"), 64)
		if err != nil {
			continue
		}
		cores, mem := pct/100, parseMiB(strings.TrimSpace(strings.Split(f[2], "/")[0]))
		switch f[0] {
		case s.Backend:
			s.cpuSumB += cores
			s.r.BackendCPUMax, s.r.BackendMemMax = max(s.r.BackendCPUMax, round2(cores)), max(s.r.BackendMemMax, mem)
			if s.Caps.BackendCPUs > 0 && cores >= 0.9*s.Caps.BackendCPUs {
				s.capB++
			}
			seen++
		case s.Postgres:
			s.cpuSumP += cores
			s.r.PostgresCPUMax, s.r.PostgresMemMax = max(s.r.PostgresCPUMax, round2(cores)), max(s.r.PostgresMemMax, mem)
			if s.Caps.PostgresCPUs > 0 && cores >= 0.9*s.Caps.PostgresCPUs {
				s.capP++
			}
			seen++
		}
	}
	if seen == 2 {
		s.cpuN++
	}
}

// parseMiB reads docker's "123.4MiB" or "1.2GiB".
func parseMiB(v string) float64 {
	for suffix, factor := range map[string]float64{"GiB": 1024, "MiB": 1, "KiB": 1.0 / 1024, "B": 1.0 / (1 << 20)} {
		if n, ok := strings.CutSuffix(v, suffix); ok && !strings.HasSuffix(n, "i") {
			if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
				return math.Round(f * factor)
			}
		}
	}
	return 0
}

func (s *Sampler) connections(ctx context.Context) {
	var total, active, inTx, locks int
	err := s.Admin.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state = 'active'),
		count(*) FILTER (WHERE state = 'idle in transaction'), count(*) FILTER (WHERE wait_event_type = 'Lock')
		FROM pg_stat_activity WHERE datname = $1 AND usename = 'aduana_app' AND application_name <> $2`, BenchDatabase, appName).
		Scan(&total, &active, &inTx, &locks)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r.Connections = max(s.r.Connections, total)
	s.r.ActiveMax = max(s.r.ActiveMax, active)
	s.r.InTransaction = max(s.r.InTransaction, inTx)
	s.r.LockWaitsMax = max(s.r.LockWaitsMax, locks)
	s.actSum += active
	if total > 1 && active >= total-1 {
		s.busyN++
	}
	s.actN++
}

// appName marks the benchmark's own database connections, so they aren't counted as the
// backend's.
const appName = "aduana-bench"

func containerState(ctx context.Context, name string) (running, oom bool) {
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}} {{.State.OOMKilled}}", name).Output()
	if err != nil {
		return false, false
	}
	f := strings.Fields(string(out))
	return len(f) == 2 && f[0] == "true", len(f) == 2 && f[1] == "true"
}

// HostLoad is the machine's one-minute load average.
func HostLoad() float64 { return hostLoad() }

func hostLoad() float64 {
	var raw []byte
	if runtime.GOOS == "darwin" {
		raw, _ = exec.Command("sysctl", "-n", "vm.loadavg").Output()
	} else {
		raw, _ = os.ReadFile("/proc/loadavg")
	}
	for _, f := range strings.Fields(strings.Trim(string(raw), "{} \n")) {
		if v, err := strconv.ParseFloat(f, 64); err == nil {
			return v
		}
	}
	return 0
}

// burstShare is how often a container must be at its CPU limit, or the connections all
// busy, for that to count as what gave out, when the average is well under the limit.
const burstShare = 0.1

// Cause says what gave out first in a failed step, by a fixed rule, in order: the machine
// running the benchmark, the backend stopping, the backend's CPU, Postgres's CPU, the
// backend's memory, then the backend's database connections. CPU and connections count
// when they were at their limit throughout, or in a tenth of the readings: load that comes
// in bursts makes requests wait while the average stays low.
func Cause(m Measured, r Readings, c Caps) string {
	switch {
	case m.LagP99 > 250:
		return "The machine running the benchmark: it sent requests late, so this step doesn't measure aduana."
	case !r.BackendRunning && r.OOMKilled:
		return "Backend memory: the container was killed at its memory limit."
	case !r.BackendRunning:
		return "The backend stopped."
	case c.BackendCPUs > 0 && r.BackendCPUAvg >= 0.9*c.BackendCPUs:
		return "Backend CPU: it used all the CPU it was given."
	case r.BackendAtCap >= burstShare:
		return fmt.Sprintf("Backend CPU, in bursts: it averaged %.2f cores of the %s it was given, but was at its limit in %.0f%% of the readings.", r.BackendCPUAvg, trimFloat(c.BackendCPUs), 100*r.BackendAtCap)
	case c.PostgresCPUs > 0 && r.PostgresCPUAvg >= 0.9*c.PostgresCPUs:
		return "Postgres CPU: it used all the CPU it was given."
	case r.PostgresAtCap >= burstShare:
		return fmt.Sprintf("Postgres CPU, in bursts: it averaged %.2f cores of the %s it was given, but was at its limit in %.0f%% of the readings.", r.PostgresCPUAvg, trimFloat(c.PostgresCPUs), 100*r.PostgresAtCap)
	case c.BackendMemoryMiB > 0 && r.BackendMemMax >= 0.95*c.BackendMemoryMiB:
		return "Backend memory: it reached its limit."
	case r.Connections > 1 && (r.ActiveAvg >= float64(r.Connections-1)*0.8 || r.AllBusy >= burstShare):
		return fmt.Sprintf("The backend's database connections: all %d were busy in %.0f%% of the readings, so requests waited for one.", r.Connections, 100*r.AllBusy)
	}
	return "Not clear from the readings: neither CPU, memory nor database connections were at their limit."
}
