package telemetry

import (
	"fmt"
	"time"
)

// The kinds of RED alert every app has: one per signal.
const (
	AlertErrors   = "errors"   // Share of requests that failed, in percent
	AlertDuration = "duration" // p95 request duration, in milliseconds
	AlertTraffic  = "traffic"  // Requests stopped after steady traffic
	AlertCustom   = "custom"   // From a rule someone wrote
)

var AlertKinds = []string{AlertErrors, AlertDuration, AlertTraffic}

// AlertRule is when an alert of one kind opens. Threshold is in the kind's unit; traffic
// has none. MinRequests is, for errors and duration, how many requests the window needs
// before it's judged at all, and for traffic, how many the hour before must have seen.
type AlertRule struct {
	Kind          string  `json:"kind"`
	Enabled       bool    `json:"enabled"`
	Threshold     float64 `json:"threshold"`
	WindowMinutes int     `json:"windowMinutes"`
	MinRequests   int     `json:"minRequests"`
}

// DefaultAlertRules are the built-in alerts, used wherever nobody changed them.
var DefaultAlertRules = map[string]AlertRule{
	AlertErrors:   {Kind: AlertErrors, Enabled: true, Threshold: 5, WindowMinutes: 5, MinRequests: 20},
	AlertDuration: {Kind: AlertDuration, Enabled: true, Threshold: 1000, WindowMinutes: 5, MinRequests: 20},
	AlertTraffic:  {Kind: AlertTraffic, Enabled: true, WindowMinutes: 10, MinRequests: 60},
}

const (
	MaxAlertWindow = 60 // Minutes
	// trafficBaseline is the hour before a traffic rule's window, which must have seen
	// steady traffic for silence to mean something.
	trafficBaseline = 60
	// AlertLookback is how many minutes of points Evaluate needs at most.
	AlertLookback = (MaxAlertWindow + trafficBaseline) * time.Minute
)

// Normalized clears what a kind doesn't use, so equal rules compare equal.
func (r AlertRule) Normalized() AlertRule {
	if r.Kind == AlertTraffic {
		r.Threshold = 0
	}
	return r
}

// Validate checks a rule someone set.
func (r AlertRule) Validate() error {
	if _, ok := DefaultAlertRules[r.Kind]; !ok {
		return fmt.Errorf("an alert is errors, duration or traffic")
	}
	if r.WindowMinutes < 1 || r.WindowMinutes > MaxAlertWindow {
		return fmt.Errorf("an alert's window is 1 to %d minutes", MaxAlertWindow)
	}
	if r.MinRequests < 0 || r.MinRequests > 1_000_000 {
		return fmt.Errorf("the minimum request count is 0 to 1,000,000")
	}
	switch r.Kind {
	case AlertErrors:
		if r.Threshold <= 0 || r.Threshold >= 100 {
			return fmt.Errorf("the error threshold is a percentage above 0 and below 100")
		}
	case AlertDuration:
		if r.Threshold < 1 || r.Threshold > 600_000 {
			return fmt.Errorf("the duration threshold is 1 ms to 10 minutes")
		}
	}
	return nil
}

// Reading is what a rule found in an app's latest minutes.
type Reading struct {
	Firing bool
	// Value is in the threshold's unit: the error share, or p95 in milliseconds. For
	// traffic it's the requests per minute the app had before it went quiet.
	Value float64
}

// Evaluate applies a rule to an app's points, one per minute and oldest first, ending
// at the last minute whose counts have all arrived. An app without telemetry has no
// points. open says whether the alert is open now: a traffic alert stays open while
// the app is silent, however long ago its steady traffic was.
func Evaluate(rule AlertRule, points []RedPoint, open bool) Reading {
	window := last(points, rule.WindowMinutes)
	var sum RedStats
	for _, p := range window {
		sum.Requests += p.Requests
		sum.Errors += p.Errors
		sum.hist.add(p.hist.bounds, p.hist.buckets)
	}
	switch rule.Kind {
	case AlertErrors:
		if sum.Requests == 0 {
			return Reading{}
		}
		share := 100 * float64(sum.Errors) / float64(sum.Requests)
		return Reading{Firing: sum.Requests >= uint64(rule.MinRequests) && share > rule.Threshold, Value: share}
	case AlertDuration:
		p95 := sum.hist.quantile(0.95)
		if p95 == nil {
			return Reading{}
		}
		ms := *p95 * 1000
		return Reading{Firing: sum.Requests >= uint64(rule.MinRequests) && ms > rule.Threshold, Value: ms}
	case AlertTraffic:
		if sum.Requests > 0 || len(window) < rule.WindowMinutes {
			return Reading{}
		}
		before := last(points[:len(points)-len(window)], trafficBaseline)
		var requests uint64
		active := 0
		for _, p := range before {
			requests += p.Requests
			if p.Requests > 0 {
				active++
			}
		}
		perMinute := float64(requests) / trafficBaseline
		// Steady: enough requests, spread over at least half the hour, so an app that
		// served one burst and went quiet as usual doesn't alert.
		steady := len(before) == trafficBaseline && requests >= uint64(max(rule.MinRequests, 1)) && active >= trafficBaseline/2
		return Reading{Firing: open || steady, Value: perMinute}
	}
	return Reading{}
}

func last(points []RedPoint, n int) []RedPoint {
	if len(points) <= n {
		return points
	}
	return points[len(points)-n:]
}

// Measures a custom rule can compare.
const (
	MeasureRate      = "rate"       // Requests a minute
	MeasureErrorRate = "error_rate" // Percent of requests that failed
	MeasureP50       = "p50"        // Milliseconds
	MeasureP95       = "p95"
	MeasureP99       = "p99"
)

var measures = map[string]bool{MeasureRate: true, MeasureErrorRate: true, MeasureP50: true, MeasureP95: true, MeasureP99: true}

// CustomRule is a rule someone wrote: a measure of the requests the filter matches,
// above or below a threshold over a window.
type CustomRule struct {
	Name          string  `json:"name"`
	Enabled       bool    `json:"enabled"`
	Measure       string  `json:"measure"`
	Comparison    string  `json:"comparison"` // above or below
	Threshold     float64 `json:"threshold"`
	WindowMinutes int     `json:"windowMinutes"`
	MinRequests   int     `json:"minRequests"` // Requests needed before a measure other than rate is judged
	RequestFilter
}

// Validate checks a rule someone wrote.
func (r CustomRule) Validate() error {
	switch {
	case r.Name == "" || len([]rune(r.Name)) > 80:
		return fmt.Errorf("a rule needs a name of up to 80 characters")
	case !measures[r.Measure]:
		return fmt.Errorf("a rule measures rate, error_rate, p50, p95 or p99")
	case r.Comparison != "above" && r.Comparison != "below":
		return fmt.Errorf("a rule opens above or below its threshold")
	case r.WindowMinutes < 1 || r.WindowMinutes > MaxAlertWindow:
		return fmt.Errorf("a rule's window is 1 to %d minutes", MaxAlertWindow)
	case r.MinRequests < 0 || r.MinRequests > 1_000_000:
		return fmt.Errorf("the minimum request count is 0 to 1,000,000")
	case r.Threshold < 0 || r.Threshold > 1e9:
		return fmt.Errorf("the threshold can't be negative")
	case r.Measure == MeasureErrorRate && r.Threshold > 100:
		return fmt.Errorf("an error rate is a percentage up to 100")
	}
	return r.RequestFilter.Validate()
}

// HigherIsWorse says which way a reading gets worse.
func (r CustomRule) HigherIsWorse() bool { return r.Comparison == "above" }

// Judge applies the rule to the totals of its window. Without requests, only a rate can
// be judged, and then only for a rule on one app, or one already open: a rule for every
// app would otherwise open for each app that never serves its route.
func (r CustomRule) Judge(st RedStats, oneApp, open bool) Reading {
	var value float64
	switch r.Measure {
	case MeasureRate:
		if st.Requests == 0 && !oneApp && !open {
			return Reading{}
		}
		value = float64(st.Requests) / float64(r.WindowMinutes)
	case MeasureErrorRate:
		if st.Requests == 0 || st.Requests < uint64(r.MinRequests) {
			return Reading{}
		}
		value = 100 * float64(st.Errors) / float64(st.Requests)
	default:
		p := map[string]*float64{MeasureP50: st.P50, MeasureP95: st.P95, MeasureP99: st.P99}[r.Measure]
		if p == nil || st.Requests < uint64(r.MinRequests) {
			return Reading{}
		}
		value = *p * 1000
	}
	firing := value > r.Threshold
	if r.Comparison == "below" {
		firing = value < r.Threshold
	}
	return Reading{Firing: firing, Value: value}
}
