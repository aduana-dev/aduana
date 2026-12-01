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
