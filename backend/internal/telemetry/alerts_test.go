package telemetry

import (
	"strings"
	"testing"
	"time"
)

// minutes builds n points of one minute each, oldest first. Every request takes the
// same time, in seconds, so the p95 lands in that bucket.
func minutes(n int, requests, errors uint64, seconds float64) []RedPoint {
	bounds := []float64{0.1, 0.5, 1, 2.5, 5}
	out := make([]RedPoint, n)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := range out {
		out[i].T = start.Add(time.Duration(i) * time.Minute)
		out[i].Requests, out[i].Errors = requests, errors
		if requests > 0 {
			buckets := make([]uint64, len(bounds)+1)
			b := len(bounds)
			for j, bound := range bounds {
				if seconds <= bound {
					b = j
					break
				}
			}
			buckets[b] = requests
			out[i].hist.add(bounds, buckets)
		}
	}
	return out
}

func TestErrorAlert(t *testing.T) {
	rule := DefaultAlertRules[AlertErrors]
	healthy := minutes(120, 100, 1, 0.05)
	if r := Evaluate(rule, healthy, false); r.Firing || r.Value != 1 {
		t.Fatalf("1%% errors: %+v", r)
	}
	// The last five minutes fail one request in ten.
	failing := append(minutes(115, 100, 0, 0.05), minutes(5, 100, 10, 0.05)...)
	if r := Evaluate(rule, failing, false); !r.Firing || r.Value != 10 {
		t.Fatalf("10%% errors: %+v", r)
	}
	// Four of those minutes are older than the window: diluted below the threshold.
	older := append(append(minutes(111, 100, 0, 0.05), minutes(4, 100, 10, 0.05)...), minutes(5, 100, 0, 0.05)...)
	if r := Evaluate(rule, older, false); r.Firing {
		t.Fatalf("errors before the window: %+v", r)
	}
	// Too few requests to judge.
	if r := Evaluate(rule, minutes(120, 2, 1, 0.05), false); r.Firing {
		t.Fatalf("10 requests in the window: %+v", r)
	}
}

func TestDurationAlert(t *testing.T) {
	rule := DefaultAlertRules[AlertDuration]
	if r := Evaluate(rule, minutes(120, 50, 0, 0.3), false); r.Firing || r.Value > 500 {
		t.Fatalf("fast requests: %+v", r)
	}
	slow := append(minutes(115, 50, 0, 0.3), minutes(5, 50, 0, 2)...)
	if r := Evaluate(rule, slow, false); !r.Firing || r.Value <= 1000 {
		t.Fatalf("2 s requests: %+v", r)
	}
	rule.Threshold = 3000
	if r := Evaluate(rule, slow, false); r.Firing {
		t.Fatalf("under a raised threshold: %+v", r)
	}
}

func TestTrafficAlert(t *testing.T) {
	rule := DefaultAlertRules[AlertTraffic]
	// Steady traffic, then ten silent minutes.
	stopped := append(minutes(110, 20, 0, 0.05), minutes(10, 0, 0, 0)...)
	if r := Evaluate(rule, stopped, false); !r.Firing || r.Value != 20 {
		t.Fatalf("silent after steady traffic: %+v", r)
	}
	// Nine silent minutes aren't enough.
	if r := Evaluate(rule, append(minutes(111, 20, 0, 0.05), minutes(9, 0, 0, 0)...), false); r.Firing {
		t.Fatalf("nine silent minutes: %+v", r)
	}
	// An app that is mostly quiet anyway, with a burst now and then, doesn't alert.
	bursty := minutes(120, 0, 0, 0)
	for i := 50; i < 60; i++ {
		bursty[i] = minutes(1, 500, 0, 0.05)[0]
	}
	if r := Evaluate(rule, bursty, false); r.Firing {
		t.Fatalf("bursty app: %+v", r)
	}
	// Long silent: no baseline any more, but an open alert stays open.
	silent := minutes(120, 0, 0, 0)
	if r := Evaluate(rule, silent, false); r.Firing {
		t.Fatalf("never had traffic: %+v", r)
	}
	if r := Evaluate(rule, silent, true); !r.Firing {
		t.Fatalf("open and still silent: %+v", r)
	}
	// One request resolves it.
	back := append(minutes(119, 0, 0, 0), minutes(1, 1, 0, 0.05)...)
	if r := Evaluate(rule, back, true); r.Firing {
		t.Fatalf("traffic is back: %+v", r)
	}
}

func TestAlertRuleValidation(t *testing.T) {
	for _, rule := range DefaultAlertRules {
		if err := rule.Validate(); err != nil {
			t.Errorf("default %s: %v", rule.Kind, err)
		}
	}
	bad := []AlertRule{
		{Kind: "cpu", WindowMinutes: 5},
		{Kind: AlertErrors, Threshold: 0, WindowMinutes: 5},
		{Kind: AlertErrors, Threshold: 5, WindowMinutes: 61},
		{Kind: AlertDuration, Threshold: 0.5, WindowMinutes: 5},
		{Kind: AlertTraffic, WindowMinutes: 10, MinRequests: -1},
	}
	for _, rule := range bad {
		if rule.Validate() == nil {
			t.Errorf("accepted %+v", rule)
		}
	}
}

func TestCustomRules(t *testing.T) {
	p99 := CustomRule{Name: "slow checkout", Enabled: true, Measure: MeasureP99, Comparison: "above", Threshold: 800, WindowMinutes: 5, MinRequests: 10}
	slow := RedStats{Requests: 100}
	slow.hist.add([]float64{0.1, 0.5, 1, 2.5}, []uint64{90, 0, 0, 10, 0})
	slow.finish()
	if r := p99.Judge(slow, true, false); !r.Firing || r.Value < 1000 {
		t.Fatalf("p99 of a tenth at 1 to 2.5 s: %+v", r)
	}
	few := RedStats{Requests: 5}
	few.hist.add([]float64{0.1, 0.5, 1, 2.5}, []uint64{0, 0, 0, 5, 0})
	few.finish()
	if r := p99.Judge(few, true, false); r.Firing {
		t.Fatalf("under the minimum request count: %+v", r)
	}

	errs := CustomRule{Name: "e", Measure: MeasureErrorRate, Comparison: "above", Threshold: 2, WindowMinutes: 5}
	if r := errs.Judge(RedStats{Requests: 100, Errors: 3}, true, false); !r.Firing || r.Value != 3 {
		t.Fatalf("3%% errors: %+v", r)
	}

	// A rate below: silence counts for a rule on one app, but not for a rule on every app
	// unless it's already open.
	rate := CustomRule{Name: "orders", Measure: MeasureRate, Comparison: "below", Threshold: 10, WindowMinutes: 5}
	if r := rate.Judge(RedStats{}, true, false); !r.Firing {
		t.Fatalf("one app, silent: %+v", r)
	}
	if r := rate.Judge(RedStats{}, false, false); r.Firing {
		t.Fatalf("every app, one silent: %+v", r)
	}
	if r := rate.Judge(RedStats{}, false, true); !r.Firing {
		t.Fatalf("every app, open and silent: %+v", r)
	}
	if r := rate.Judge(RedStats{Requests: 100}, true, true); r.Firing || r.Value != 20 {
		t.Fatalf("20 a minute: %+v", r)
	}
}

func TestCustomRuleValidation(t *testing.T) {
	good := CustomRule{Name: "x", Measure: MeasureP95, Comparison: "above", Threshold: 500, WindowMinutes: 5,
		RequestFilter: RequestFilter{Route: "/orders/*", Method: "POST", Status: "5xx"}}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*CustomRule){
		func(r *CustomRule) { r.Name = "" },
		func(r *CustomRule) { r.Measure = "p90" },
		func(r *CustomRule) { r.Comparison = "equals" },
		func(r *CustomRule) { r.WindowMinutes = 0 },
		func(r *CustomRule) { r.Measure, r.Threshold = MeasureErrorRate, 150 },
		func(r *CustomRule) { r.Status = "50" },
		func(r *CustomRule) { r.Status = "6xx" },
		func(r *CustomRule) { r.Method = "GET; DROP" },
		func(r *CustomRule) { r.Route = "/a\n/b" },
	} {
		r := good
		change(&r)
		if r.Validate() == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

func TestRequestFilterClause(t *testing.T) {
	params := map[string]string{}
	got := RequestFilter{Route: "/orders/*", Method: "post", Status: "5XX"}.clause(params)
	if params["route"] != "/orders/*" || params["method"] != "POST" || params["status_class"] != "5" || !strings.Contains(got, "{status_class:UInt16}") {
		t.Fatalf("%s %v", got, params)
	}
	params = map[string]string{}
	if got := (RequestFilter{Status: "503"}).clause(params); params["status"] != "503" || !strings.Contains(got, "{status:String}") {
		t.Fatalf("%s %v", got, params)
	}
	if got := (RequestFilter{}).clause(map[string]string{}); got != "" {
		t.Fatalf("an empty filter: %q", got)
	}
}
