// Package bench is the capacity benchmark: it fills a throwaway aduana with a fleet, stands
// in for its agents, and adds simulated people until the backend stops being responsive.
// See deploy/bench/run.sh for the stack it runs against.
package bench

import (
	"math"
	"sort"
	"sync"
	"time"
)

const (
	histBase    = 50 * time.Microsecond
	histGrowth  = 1.05 // Each bucket is 5% wider than the one before, so a quantile is at most 5% high
	histBuckets = 320  // Reaches past five minutes
)

var histLogGrowth = math.Log(histGrowth)

// Hist is a latency histogram. The zero value is ready to use.
type Hist struct {
	mu     sync.Mutex
	counts [histBuckets]uint64
	n      uint64
	max    time.Duration
}

func bucketOf(d time.Duration) int {
	if d <= histBase {
		return 0
	}
	i := int(math.Log(float64(d)/float64(histBase))/histLogGrowth) + 1
	return min(i, histBuckets-1)
}

func bucketTop(i int) time.Duration {
	return time.Duration(float64(histBase) * math.Pow(histGrowth, float64(i)))
}

func (h *Hist) Record(d time.Duration) {
	h.mu.Lock()
	h.counts[bucketOf(d)]++
	h.n++
	h.max = max(h.max, d)
	h.mu.Unlock()
}

func (h *Hist) Count() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// Quantile returns the value that the share q of the recorded ones are at or under. It is
// the top of that value's bucket, and never more than the largest value recorded.
func (h *Hist) Quantile(q float64) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.n == 0 {
		return 0
	}
	rank := uint64(math.Ceil(q * float64(h.n)))
	rank = max(rank, 1)
	var seen uint64
	for i, c := range h.counts {
		seen += c
		if seen >= rank {
			if i == histBuckets-1 {
				return h.max // The last bucket has no top
			}
			return min(bucketTop(i), h.max)
		}
	}
	return h.max
}

func (h *Hist) reset() {
	h.mu.Lock()
	h.counts, h.n, h.max = [histBuckets]uint64{}, 0, 0
	h.mu.Unlock()
}

// GroupResult is one kind of request over a measured step.
type GroupResult struct {
	Name        string  `json:"name"`
	Write       bool    `json:"write"`
	Count       uint64  `json:"count"`
	Errors      uint64  `json:"errors"`
	P50         float64 `json:"p50Ms"`
	P95         float64 `json:"p95Ms"`
	P99         float64 `json:"p99Ms"`
	Max         float64 `json:"maxMs"`
	SampleError string  `json:"sampleError,omitempty"`
}

// Measured is everything the load generator saw during a measured step.
type Measured struct {
	Groups []GroupResult `json:"groups"`
	// Lag is how late the generator sent requests against its own schedule. A large lag
	// means the machine running the benchmark was the limit, not aduana.
	LagP99 float64 `json:"generatorLagP99Ms"`
	// EventDelay is the time from an agent sending a status change to a canvas hearing of it.
	EventDelayP95 float64 `json:"eventDelayP95Ms"`
	EventDelays   uint64  `json:"eventDelays"`
	// AgentDrops counts over the whole step, warm-up included: an agent that reconnects
	// reports every workload again, which the measured part then carries.
	AgentDrops  uint64 `json:"agentDrops"`
	StreamDrops uint64 `json:"streamDrops"`
}

type groupStats struct {
	hist     Hist
	write    bool
	ok, errs uint64
	firstErr string
}

// Recorder collects what the simulated people and agents measure. Nothing is kept outside
// a measured window, so warm-up and cool-down don't count.
type Recorder struct {
	mu          sync.Mutex
	on          bool
	groups      map[string]*groupStats
	lag         Hist
	eventDelay  Hist
	streamDrops uint64
}

func NewRecorder() *Recorder { return &Recorder{groups: map[string]*groupStats{}} }

// Start opens a measured window, forgetting what came before.
func (r *Recorder) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups = map[string]*groupStats{}
	r.lag.reset()
	r.eventDelay.reset()
	r.streamDrops = 0
	r.on = true
}

// Observe records one finished request. err is why it failed, or nil.
func (r *Recorder) Observe(name string, write bool, took time.Duration, err error) {
	r.mu.Lock()
	if !r.on {
		r.mu.Unlock()
		return
	}
	g := r.groups[name]
	if g == nil {
		g = &groupStats{write: write}
		r.groups[name] = g
	}
	if err != nil {
		g.errs++
		if g.firstErr == "" {
			g.firstErr = truncate(err.Error(), 300)
		}
	} else {
		g.ok++
	}
	r.mu.Unlock()
	// A failed request's time still counts: a timeout is the slowest answer there is.
	g.hist.Record(took)
}

func (r *Recorder) measuring() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.on
}

func (r *Recorder) Lag(d time.Duration) {
	if r.measuring() {
		r.lag.Record(d)
	}
}

func (r *Recorder) EventDelay(d time.Duration) {
	if r.measuring() {
		r.eventDelay.Record(d)
	}
}

func (r *Recorder) StreamDropped() {
	r.mu.Lock()
	if r.on {
		r.streamDrops++
	}
	r.mu.Unlock()
}

func ms(d time.Duration) float64 { return math.Round(float64(d)/float64(time.Millisecond)*10) / 10 }

// Stop closes the window and returns what it held.
func (r *Recorder) Stop() Measured {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on = false
	out := Measured{LagP99: ms(r.lag.Quantile(0.99)), EventDelayP95: ms(r.eventDelay.Quantile(0.95)),
		EventDelays: r.eventDelay.Count(), StreamDrops: r.streamDrops}
	for name, g := range r.groups {
		out.Groups = append(out.Groups, GroupResult{Name: name, Write: g.write, Count: g.ok + g.errs, Errors: g.errs,
			P50: ms(g.hist.Quantile(0.5)), P95: ms(g.hist.Quantile(0.95)), P99: ms(g.hist.Quantile(0.99)),
			Max: ms(g.hist.Quantile(1)), SampleError: g.firstErr})
	}
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].Name < out.Groups[j].Name })
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
