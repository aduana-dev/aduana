package bench

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Step is one measured step of the ramp.
type Step struct {
	People      int      `json:"people"`
	Connections int      `json:"claudeCodeConnections"`
	Seconds     float64  `json:"seconds"`
	Requests    uint64   `json:"requests"`
	Errors      uint64   `json:"errors"`
	PerSecond   float64  `json:"requestsPerSecond"`
	Passed      bool     `json:"passed"`
	Why         []string `json:"why,omitempty"`
	Cause       string   `json:"cause,omitempty"`
	// Applied is how many bundles the agents fetched and applied during the step: deploys
	// that went all the way to a cluster.
	Applied  uint64   `json:"bundlesApplied"`
	Measured Measured `json:"measured"`
	Readings Readings `json:"readings"`
}

// Report is one whole run.
type Report struct {
	Started time.Time `json:"started"`
	Commit  string    `json:"commit"`
	Machine string    `json:"machine"`
	// LoadAtStart is the machine's load average before the run put any load on it, and
	// Cores what it has. A machine busy with other work gives lower numbers, and nothing
	// measured during the run can tell that apart from a slow aduana.
	LoadAtStart float64       `json:"loadAtStart"`
	Cores       int           `json:"cores"`
	Fleet       FleetSize     `json:"fleet"`
	Caps        Caps          `json:"caps"`
	Limits      Limits        `json:"limits"`
	Warmup      time.Duration `json:"warmup"`
	Arrivals    int           `json:"arrivalsPerSecond"`
	Measure     time.Duration `json:"measure"`
	Steps       []Step        `json:"steps"`
	Passed      int           `json:"highestPassed"`
	Failed      int           `json:"lowestFailed"`
	Complete    bool          `json:"complete"` // False when the run was a single step or was interrupted
}

// Totals adds up a step's requests.
func Totals(s *Step) {
	for _, g := range s.Measured.Groups {
		s.Requests += g.Count
		s.Errors += g.Errors
	}
	if s.Seconds > 0 {
		s.PerSecond = round2(float64(s.Requests) / s.Seconds)
	}
}

// Line is a step in one line, for the terminal.
func (s *Step) Line() string {
	verdict := "ok"
	if !s.Passed {
		verdict = "FAILED: " + strings.Join(s.Why, "; ")
	}
	slow := worst(s.Measured.Groups)
	return fmt.Sprintf("%5d people  %7.1f req/s  slowest read p95 %s  backend %.2f CPU %4.0f MiB  postgres %.2f CPU  db connections %.1f/%d busy  %s",
		s.People, s.PerSecond, slow, s.Readings.BackendCPUAvg, s.Readings.BackendMemMax, s.Readings.PostgresCPUAvg, s.Readings.ActiveAvg, s.Readings.Connections, verdict)
}

func worst(groups []GroupResult) string {
	name, p95 := "-", 0.0
	for _, g := range groups {
		if !g.Write && !untimed[g.Name] && g.Count >= minForP95 && g.P95 > p95 {
			name, p95 = g.Name, g.P95
		}
	}
	return fmt.Sprintf("%.0f ms (%s)", p95, name)
}

// Write saves the report as JSON and Markdown and returns the Markdown file's path.
func (r *Report) Write(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := r.Started.Format("2006-01-02-150405")
	if r.Commit != "" {
		name += "-" + r.Commit
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o644); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name+".md")
	return path, os.WriteFile(path, []byte(r.Markdown()), 0o644)
}

func (r *Report) Markdown() string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	p("# aduana capacity benchmark")
	p("")
	switch {
	case !r.Complete:
		p("**This run wasn't a full search**, so it gives no answer. Its steps are below.")
	case r.Passed == 0:
		p("**No step passed.** The smallest one, %d people, already broke a limit.", r.Failed)
	case r.Failed == 0:
		p("**%d people at once, and the limit wasn't found:** the largest step tried still passed.", r.Passed)
	default:
		p("**%d people at once.** %d was the highest count that stayed within the limits; %d was the lowest that didn't.", r.Passed, r.Passed, r.Failed)
	}
	p("")
	if r.Busy() {
		p("**The machine was busy with other work when this run started** (a load of %.1f on %d cores), so these numbers are lower than a quiet machine would give. Run it again when the machine is idle.", r.LoadAtStart, r.Cores)
		p("")
	}
	if first := r.firstFailure(); first != nil {
		p("**What gave out first:** %s", first.Cause)
		p("")
	}
	p("| | |")
	p("| --- | --- |")
	p("| Run | %s, commit `%s` |", r.Started.Format("2 January 2006 15:04"), r.Commit)
	p("| Machine | %s |", r.Machine)
	p("| Fleet | %d clusters, %d projects, %d environments, %d apps |", r.Fleet.Clusters, r.Fleet.Projects, r.Fleet.Projects*r.Fleet.EnvsPerProject, r.Fleet.Apps())
	p("| Backend | 1 replica, %s CPU, %.0f MiB memory |", trimFloat(r.Caps.BackendCPUs), r.Caps.BackendMemoryMiB)
	p("| Postgres | %s CPU, %.0f MiB memory |", trimFloat(r.Caps.PostgresCPUs), r.Caps.PostgresMemMiB)
	p("| Each step | People open the app at %d a second, over at least %s. Then %s to settle, then %s measured |", r.Arrivals, r.Warmup*2/3, r.Warmup/3, r.Measure)
	p("")
	p("## Limits")
	p("")
	p("A step fails when any of these is broken:")
	p("")
	p("- Any kind of read: 95%% answered within %s.", r.Limits.ReadP95)
	p("- Any kind of request: 99%% answered within %s.", r.Limits.P99)
	p("- At most %.1f%% of requests fail or time out (a request times out after %s).", 100*r.Limits.ErrorRate, requestTimeout)
	p("- A canvas hears of a status change within %s of the agent sending it (95%%).", r.Limits.EventDelay)
	p("- No agent loses its connection.")
	p("")
	p("## Who the people are")
	p("")
	p("| What they have open | Share |")
	p("| --- | --- |")
	for _, s := range RoleShares {
		p("| %s | %d%% |", s.Role, s.Share)
	}
	p("")
	p("One person in %d also has a Claude Code connection making tool calls.", MCPEvery)
	p("")
	p("## Steps")
	p("")
	p("CPU is in cores. Database connections are the backend's: how many were running a query on average, out of how many it holds.")
	p("")
	p("| People | Requests/s | Errors | Slowest read (p95) | Event delay (p95) | Backend CPU | Backend memory | Postgres CPU | Connections busy | Result |")
	p("| ---: | ---: | ---: | --- | ---: | ---: | ---: | ---: | ---: | --- |")
	steps := append([]Step{}, r.Steps...)
	sort.SliceStable(steps, func(i, j int) bool { return steps[i].People < steps[j].People })
	for _, s := range steps {
		result := "Passed"
		if !s.Passed {
			result = "**Failed**"
		}
		p("| %d | %.0f | %d | %s | %.0f ms | %.2f | %.0f MiB | %.2f | %.1f of %d | %s |", s.People, s.PerSecond, s.Errors, worst(s.Measured.Groups),
			s.Measured.EventDelayP95, s.Readings.BackendCPUAvg, s.Readings.BackendMemMax, s.Readings.PostgresCPUAvg, s.Readings.ActiveAvg, s.Readings.Connections, result)
	}
	p("")
	for _, s := range steps {
		if s.Passed {
			continue
		}
		p("### Why %d people failed", s.People)
		p("")
		for _, w := range s.Why {
			p("- %s", w)
		}
		p("")
		p("%s", s.Cause)
		p("")
	}
	detailed := []*Step{r.step(r.Passed), r.step(r.Failed)}
	if detailed[0] == nil && detailed[1] == nil && len(r.Steps) > 0 {
		detailed = []*Step{&r.Steps[len(r.Steps)-1]}
	}
	for _, s := range detailed {
		if s == nil {
			continue
		}
		p("## Requests at %d people", s.People)
		p("")
		p("| Request | Count | Errors | p50 | p95 | p99 | Slowest |")
		p("| --- | ---: | ---: | ---: | ---: | ---: | ---: |")
		for _, g := range s.Measured.Groups {
			note := ""
			if untimed[g.Name] {
				note = " (slow by design, not judged)"
			}
			p("| %s%s | %d | %d | %.0f ms | %.0f ms | %.0f ms | %.0f ms |", g.Name, note, g.Count, g.Errors, g.P50, g.P95, g.P99, g.Max)
		}
		p("")
		for _, g := range s.Measured.Groups {
			if g.SampleError != "" {
				p("- First error of `%s`: %s", g.Name, strings.ReplaceAll(g.SampleError, "\n", " "))
			}
		}
		p("")
		p("Where Postgres spent its time:")
		p("")
		p("| Statement | Calls | Total | Each |")
		p("| --- | ---: | ---: | ---: |")
		for _, st := range s.Readings.Top {
			p("| `%s` | %d | %.0f ms | %.2f ms |", strings.ReplaceAll(st.Query, "|", "\\|"), st.Calls, st.TotalMs, st.MeanMs)
		}
		p("")
	}
	return b.String()
}

// Busy reports whether other work already used more than a quarter of the machine before
// the run began.
func (r *Report) Busy() bool { return r.Cores > 0 && r.LoadAtStart > float64(r.Cores)/4 }

func trimFloat(f float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", f), "0"), ".")
}

func (r *Report) step(people int) *Step {
	for i := range r.Steps {
		if r.Steps[i].People == people && people > 0 {
			return &r.Steps[i]
		}
	}
	return nil
}

func (r *Report) firstFailure() *Step {
	var first *Step
	for i := range r.Steps {
		if s := &r.Steps[i]; !s.Passed && (first == nil || s.People < first.People) {
			first = s
		}
	}
	return first
}
