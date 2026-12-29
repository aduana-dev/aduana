package bench

import (
	"strings"
	"testing"
	"time"
)

func TestBenchmarkOnlyRunsAgainstItsOwnStack(t *testing.T) {
	const base = "http://localhost:18080"
	const db = "postgres://aduana_app:x@127.0.0.1:55432/aduana_bench"
	if err := CheckTarget(base, db, db); err != nil {
		t.Fatalf("the benchmark's own stack was refused: %v", err)
	}
	refused := []struct{ name, base, db string }{
		{"the Compose database", base, "postgres://aduana_app:aduana_app_dev@127.0.0.1:5432/aduana"},
		{"the Compose database's name on the bench port", base, "postgres://aduana_app:x@127.0.0.1:55432/aduana"},
		{"the bench database's name on the Compose port", base, "postgres://aduana_app:x@127.0.0.1:5432/aduana_bench"},
		{"a remote database", base, "postgres://aduana_app:x@db.example.com:55432/aduana_bench"},
		{"the dev backend", "http://localhost:8080", db},
		{"a remote backend", "https://aduana.example.com", db},
		{"a remote backend on the bench port", "http://aduana.example.com:18080", db},
		{"no database", base, ""},
	}
	for _, c := range refused {
		err := CheckTarget(c.base, c.db)
		if err == nil {
			t.Errorf("%s was accepted", c.name)
		} else if strings.Contains(err.Error(), "aduana_app_dev") {
			t.Errorf("%s: the refusal shows the password: %v", c.name, err)
		}
	}
}

func TestHistQuantiles(t *testing.T) {
	var h Hist
	if h.Quantile(0.95) != 0 {
		t.Fatal("an empty histogram has no quantile")
	}
	for i := 1; i <= 1000; i++ {
		h.Record(time.Duration(i) * time.Millisecond)
	}
	for q, want := range map[float64]time.Duration{0.5: 500 * time.Millisecond, 0.95: 950 * time.Millisecond, 0.99: 990 * time.Millisecond} {
		got := h.Quantile(q)
		// A quantile is the top of its bucket: never under the true value, at most 5% over.
		if got < want || float64(got) > float64(want)*1.051 {
			t.Errorf("p%.0f = %s, want %s to 5%% more", q*100, got, want)
		}
	}
	if got := h.Quantile(1); got != time.Second {
		t.Errorf("the largest value is %s, want 1s", got)
	}
	h.Record(time.Hour) // Past the last bucket
	if got := h.Quantile(1); got != time.Hour {
		t.Errorf("a value past the last bucket reads as %s", got)
	}
}

func TestRecorderKeepsOnlyTheMeasuredWindow(t *testing.T) {
	r := NewRecorder()
	r.Observe("GET apps", false, time.Second, nil) // Warm-up
	r.StreamDropped()
	r.Start()
	r.Observe("GET apps", false, 10*time.Millisecond, nil)
	r.Observe("GET apps", false, 10*time.Second, &apiError{Status: 503, Body: "busy"})
	m := r.Stop()
	r.Observe("GET apps", false, time.Second, nil) // Cool-down
	if len(m.Groups) != 1 || m.Groups[0].Count != 2 || m.Groups[0].Errors != 1 || m.StreamDrops != 0 {
		t.Fatalf("measured %+v", m)
	}
	if m.Groups[0].Max < 10000 || !strings.Contains(m.Groups[0].SampleError, "503") {
		t.Fatalf("a failed request's time and reason weren't kept: %+v", m.Groups[0])
	}
}

func group(name string, write bool, count, errors uint64, p95, p99 float64) GroupResult {
	return GroupResult{Name: name, Write: write, Count: count, Errors: errors, P95: p95, P99: p99}
}

func TestJudge(t *testing.T) {
	l, up := DefaultLimits(), Readings{BackendRunning: true}
	cases := []struct {
		name string
		m    Measured
		r    Readings
		want string // A fragment of the reason, or "" for a pass
	}{
		{"healthy", Measured{Groups: []GroupResult{group("GET apps", false, 5000, 2, 80, 300)}}, up, ""},
		{"slow reads", Measured{Groups: []GroupResult{group("GET apps", false, 5000, 0, 501, 900)}}, up, "GET apps: p95"},
		{"a slow tail", Measured{Groups: []GroupResult{group("GET apps", false, 5000, 0, 400, 2100)}}, up, "GET apps: p99"},
		{"writes have no p95 limit", Measured{Groups: []GroupResult{group("PATCH variables", true, 500, 0, 900, 1500)}}, up, ""},
		{"writes have the p99 limit", Measured{Groups: []GroupResult{group("PATCH variables", true, 500, 0, 900, 2500)}}, up, "PATCH variables: p99"},
		{"too few requests to judge a percentile", Measured{Groups: []GroupResult{group("GET alerts", false, 5, 0, 9000, 9000)}}, up, ""},
		{"slow by design", Measured{Groups: []GroupResult{group("MCP get_app_status", false, 500, 0, 3100, 3200)}}, up, ""},
		{"errors", Measured{Groups: []GroupResult{group("GET apps", false, 1000, 2, 80, 300)}}, up, "of requests failed"},
		{"dropped streams count as errors", Measured{StreamDrops: 5, Groups: []GroupResult{group("GET apps", false, 1000, 0, 80, 300)}}, up, "of requests failed"},
		{"late events", Measured{EventDelays: 100, EventDelayP95: 2500}, up, "status changes"},
		{"an agent dropped", Measured{AgentDrops: 1}, up, "agent connections dropped"},
		{"the backend died", Measured{}, Readings{}, "the backend stopped"},
	}
	for _, c := range cases {
		why := strings.Join(Judge(c.m, c.r, l), "; ")
		if (c.want == "") != (why == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: judged %q, want %q", c.name, why, c.want)
		}
	}
}

// search runs a ramp against a backend that takes up to limit people.
func search(r *Ramp, limit int) (steps []int) {
	for {
		n, ok := r.Next()
		if !ok || len(steps) > 50 {
			return steps
		}
		steps = append(steps, n)
		r.Record(n, n <= limit)
	}
}

func TestRampFindsTheLimit(t *testing.T) {
	for _, limit := range []int{1, 49, 50, 51, 130, 400, 799, 1000, 3333} {
		r := &Ramp{Start: 50, Max: 6400, Refine: 3}
		steps := search(r, limit)
		passed, failed := r.Answer()
		if passed > limit || (failed != 0 && failed <= limit) {
			t.Errorf("limit %d: answered %d passed, %d failed after %v", limit, passed, failed, steps)
		}
		// Doubling then three halvings ends within an eighth of the last doubling.
		if limit >= 50 && float64(passed) < float64(limit)*0.8 {
			t.Errorf("limit %d: answered %d, too far under after %v", limit, passed, steps)
		}
		seen := map[int]bool{}
		for _, s := range steps {
			if seen[s] {
				t.Errorf("limit %d: tried %d twice: %v", limit, s, steps)
			}
			seen[s] = true
		}
	}
}

func TestRampStopsAtMax(t *testing.T) {
	r := &Ramp{Start: 50, Max: 300, Refine: 3}
	steps := search(r, 1_000_000)
	if got := steps[len(steps)-1]; got != 300 {
		t.Fatalf("the last step was %d, want the maximum: %v", got, steps)
	}
	if passed, failed := r.Answer(); passed != 300 || failed != 0 {
		t.Fatalf("answered %d passed, %d failed", passed, failed)
	}
}

func TestCause(t *testing.T) {
	caps := Caps{BackendCPUs: 1, BackendMemoryMiB: 1024, PostgresCPUs: 2, PostgresMemMiB: 2048}
	up := func(r Readings) Readings { r.BackendRunning = true; return r }
	cases := []struct {
		name string
		m    Measured
		r    Readings
		want string
	}{
		{"the generator fell behind", Measured{LagP99: 400}, up(Readings{BackendCPUAvg: 1}), "machine running the benchmark"},
		{"out of memory", Measured{}, Readings{OOMKilled: true}, "killed at its memory limit"},
		{"backend CPU", Measured{}, up(Readings{BackendCPUAvg: 0.95, PostgresCPUAvg: 0.4}), "Backend CPU"},
		{"Postgres CPU", Measured{}, up(Readings{BackendCPUAvg: 0.5, PostgresCPUAvg: 1.9}), "Postgres CPU"},
		{"memory", Measured{}, up(Readings{BackendMemMax: 1000}), "Backend memory"},
		{"connections", Measured{}, up(Readings{BackendCPUAvg: 0.3, Connections: 8, ActiveAvg: 6.5}), "database connections"},
		{"backend CPU in bursts", Measured{}, up(Readings{BackendCPUAvg: 0.6, BackendAtCap: 0.3}), "Backend CPU, in bursts"},
		{"Postgres CPU in bursts", Measured{}, up(Readings{PostgresCPUAvg: 0.9, PostgresAtCap: 0.25}), "Postgres CPU, in bursts"},
		{"connections in bursts", Measured{}, up(Readings{Connections: 8, ActiveAvg: 1, AllBusy: 0.3}), "database connections"},
		{"nothing at its limit", Measured{}, up(Readings{BackendCPUAvg: 0.3, BackendAtCap: 0.05, Connections: 8, ActiveAvg: 2, AllBusy: 0.05}), "Not clear"},
	}
	for _, c := range cases {
		if got := Cause(c.m, c.r, caps); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want it to mention %q", c.name, got, c.want)
		}
	}
}

func TestParseMiB(t *testing.T) {
	for in, want := range map[string]float64{"123.4MiB": 123, "1.5GiB": 1536, "512KiB": 1, "0B": 0, "": 0} {
		if got := parseMiB(in); got != want {
			t.Errorf("parseMiB(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestRolesAddUp(t *testing.T) {
	counts := map[Role]int{}
	for i := range 1000 {
		counts[roleOf(i)]++
	}
	total := 0
	for _, s := range RoleShares {
		total += s.Share
		if counts[s.Role] != s.Share*10 {
			t.Errorf("%s: %d of 1000 people, but the report says %d%%", s.Role, counts[s.Role], s.Share)
		}
	}
	if total != 100 {
		t.Errorf("the shares add up to %d%%", total)
	}
}
