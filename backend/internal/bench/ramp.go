package bench

import (
	"fmt"
	"time"
)

// Limits are what "still responsive" means. A step that breaks one of them fails.
type Limits struct {
	ReadP95    time.Duration `json:"readP95"`    // Any kind of read, 95th percentile
	P99        time.Duration `json:"p99"`        // Any kind of request, 99th percentile
	ErrorRate  float64       `json:"errorRate"`  // Share of requests that failed or timed out
	EventDelay time.Duration `json:"eventDelay"` // Agent sends a status change -> a canvas hears of it, 95th percentile
}

func DefaultLimits() Limits {
	return Limits{ReadP95: 500 * time.Millisecond, P99: 2 * time.Second, ErrorRate: 0.001, EventDelay: 2 * time.Second}
}

// Too few requests say nothing about a percentile: one slow answer out of ten would be
// "the p95". Kinds of request with fewer than these are judged on errors only.
const (
	minForP95 = 20
	minForP99 = 100
)

// Judge returns why a step failed, or nothing if it passed.
func Judge(m Measured, r Readings, l Limits) []string {
	var why []string
	if !r.BackendRunning {
		why = append(why, "the backend stopped")
	}
	var total, failed uint64
	for _, g := range m.Groups {
		total += g.Count
		failed += g.Errors
		if untimed[g.Name] {
			continue
		}
		if !g.Write && g.Count >= minForP95 && g.P95 > ms(l.ReadP95) {
			why = append(why, fmt.Sprintf("%s: p95 %.0f ms, over %.0f ms", g.Name, g.P95, ms(l.ReadP95)))
		}
		if g.Count >= minForP99 && g.P99 > ms(l.P99) {
			why = append(why, fmt.Sprintf("%s: p99 %.0f ms, over %.0f ms", g.Name, g.P99, ms(l.P99)))
		}
	}
	// A live stream that drops is a canvas that stopped updating: a failure like any other.
	failed += m.StreamDrops
	if total > 0 && float64(failed)/float64(total) > l.ErrorRate {
		why = append(why, fmt.Sprintf("%.2f%% of requests failed, over %.2f%%", 100*float64(failed)/float64(total), 100*l.ErrorRate))
	}
	if m.EventDelays >= minForP95 && m.EventDelayP95 > ms(l.EventDelay) {
		why = append(why, fmt.Sprintf("canvases heard of status changes %.0f ms late (p95), over %.0f ms", m.EventDelayP95, ms(l.EventDelay)))
	}
	if m.AgentDrops > 0 {
		why = append(why, fmt.Sprintf("%d agent connections dropped", m.AgentDrops))
	}
	return why
}

// Ramp decides how many people the next step has: double until a step fails, then close
// in between the last count that passed and the first that failed.
type Ramp struct {
	Start  int
	Max    int
	Refine int // How many times to halve the gap after the first failure

	lastPass, firstFail, refined int
}

// Answer is the highest count that passed, and the lowest that failed (0 if none did).
func (r *Ramp) Answer() (passed, failed int) { return r.lastPass, r.firstFail }

func (r *Ramp) Record(people int, passed bool) {
	if passed {
		r.lastPass = max(r.lastPass, people)
		return
	}
	if r.firstFail == 0 || people < r.firstFail {
		r.firstFail = people
	}
}

// Next returns the next step's count, or false when the search is over.
func (r *Ramp) Next() (int, bool) {
	if r.firstFail == 0 {
		switch {
		case r.lastPass == 0:
			return r.Start, true
		case r.lastPass >= r.Max:
			return 0, false
		}
		return min(r.lastPass*2, r.Max), true
	}
	gap := r.firstFail - r.lastPass
	// Closer than 5% isn't worth another step: two runs differ by more than that.
	if r.refined >= r.Refine || gap <= max(1, r.firstFail/20) {
		return 0, false
	}
	r.refined++
	mid := r.lastPass + gap/2
	if gap >= 40 {
		mid = (mid + 5) / 10 * 10
	}
	if mid <= r.lastPass || mid >= r.firstFail {
		return 0, false
	}
	return mid, true
}
