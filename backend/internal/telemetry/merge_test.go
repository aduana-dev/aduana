package telemetry

import (
	"strconv"
	"testing"
	"time"
)

func redSeries(key string, at time.Time, requests, errors uint64, buckets []uint64) RedSeries {
	s := RedSeries{Key: key, RedStats: RedStats{Requests: requests, Errors: errors}}
	s.hist.add([]float64{0.1, 1}, buckets)
	p := RedPoint{T: at, RedStats: RedStats{Requests: requests, Errors: errors}}
	p.hist.add([]float64{0.1, 1}, buckets)
	p.finish()
	s.Points = []RedPoint{p}
	s.finish()
	return s
}

func TestMergeRed(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	// One cluster's requests are all fast and another's all slow: the merged p50 sits
	// between them, which only adding the histograms gives.
	a := []RedSeries{redSeries("GET /", at, 10, 0, []uint64{10, 0, 0}), redSeries("GET /a", at, 1, 0, []uint64{1, 0, 0})}
	b := []RedSeries{redSeries("GET /", at, 10, 5, []uint64{0, 10, 0}), redSeries("GET /b", at, 30, 0, []uint64{30, 0, 0})}
	got := MergeRed(a, b)
	if len(got) != 3 || got[0].Key != "GET /b" || got[1].Key != "GET /" || got[2].Key != "GET /a" {
		t.Fatalf("groups, busiest first: %+v", got)
	}
	m := got[1]
	if m.Requests != 20 || m.Errors != 5 || len(m.Points) != 1 || m.Points[0].Requests != 20 {
		t.Fatalf("merged group: %+v", m)
	}
	if m.P50 == nil || *m.P50 != 0.1 || m.P99 == nil || *m.P99 < 0.9 {
		t.Fatalf("merged quantiles: p50 %v p99 %v", m.P50, m.P99)
	}
	if m.Points[0].P50 == nil || *m.Points[0].P50 != 0.1 {
		t.Fatalf("merged point's p50: %v", m.Points[0].P50)
	}
}

func line(ns int64, app string) LogLine {
	return LogLine{Time: time.Unix(0, ns).UTC(), Cursor: strconv.FormatInt(ns, 10), App: app}
}

func TestMergeLogs(t *testing.T) {
	a := LogPage{Lines: []LogLine{line(9, "a"), line(5, "a"), line(1, "a")}}
	b := LogPage{Lines: []LogLine{line(8, "b"), line(7, "b")}, More: true}
	got, more := MergeLogs(3, false, a, b)
	if len(got) != 3 || got[0].Cursor != "9" || got[1].Cursor != "8" || got[2].Cursor != "7" || !more {
		t.Fatalf("newest first, cut to the limit: %+v %v", got, more)
	}
	got, more = MergeLogs(10, false, a, LogPage{Lines: []LogLine{line(8, "b")}})
	if len(got) != 4 || more {
		t.Fatalf("everything fits: %+v %v", got, more)
	}
	if _, more = MergeLogs(10, false, a, b); !more {
		t.Fatal("a cluster with more lines means more")
	}
	got, _ = MergeLogs(2, true, LogPage{Lines: []LogLine{line(2, "a"), line(6, "a")}}, LogPage{Lines: []LogLine{line(3, "b")}})
	if len(got) != 2 || got[0].Cursor != "2" || got[1].Cursor != "3" {
		t.Fatalf("after a cursor, oldest first: %+v", got)
	}
}

func TestMergeFacets(t *testing.T) {
	got := MergeFacets(
		LogFacets{Levels: map[string]uint64{"info": 2, "error": 1}, Instances: []string{"web-b", "web-a"}, Fields: []string{"msg", "order"}},
		LogFacets{Levels: map[string]uint64{"info": 3}, Instances: []string{"web-a", "api-x"}, Fields: []string{"user", "msg"}},
	)
	if got.Levels["info"] != 5 || got.Levels["error"] != 1 {
		t.Fatalf("levels: %v", got.Levels)
	}
	if len(got.Instances) != 3 || got.Instances[0] != "api-x" || got.Instances[2] != "web-b" {
		t.Fatalf("instances: %v", got.Instances)
	}
	if len(got.Fields) != 3 || got.Fields[0] != "msg" || got.Fields[1] != "user" || got.Fields[2] != "order" {
		t.Fatalf("fields by best rank: %v", got.Fields)
	}
}

func trace(id string, ns int64, ms uint64) TraceSummary {
	return TraceSummary{TraceID: id, Time: time.Unix(0, ns).UTC(), Cursor: strconv.FormatInt(ns, 10), Duration: float64(ms), nanos: ms * 1e6}
}

func TestMergeTraces(t *testing.T) {
	a := TracePage{Traces: []TraceSummary{trace("t1", 30, 5), trace("t2", 10, 50)}}
	b := TracePage{Traces: []TraceSummary{trace("t3", 20, 500), trace("t4", 5, 1)}, Next: "5"}
	got, next := MergeTraces("newest", 3, a, b)
	if len(got) != 3 || got[0].TraceID != "t1" || got[1].TraceID != "t3" || got[2].TraceID != "t2" || next != "10" {
		t.Fatalf("newest: %+v next %q", got, next)
	}
	got, next = MergeTraces("slowest", 2, a, b)
	if len(got) != 2 || got[0].TraceID != "t3" || got[1].TraceID != "t2" || next != "50000000.10" {
		t.Fatalf("slowest: %+v next %q", got, next)
	}
	got, next = MergeTraces("oldest", 10, a, b)
	if len(got) != 4 || got[0].TraceID != "t4" || next != "30" {
		t.Fatalf("oldest, with a cluster that has more: %+v next %q", got, next)
	}
	if _, next = MergeTraces("newest", 10, a); next != "" {
		t.Fatalf("the last page has no next: %q", next)
	}
	// A trace that crossed clusters is listed once, where it started.
	got, _ = MergeTraces("newest", 10, TracePage{Traces: []TraceSummary{trace("x", 40, 2)}}, TracePage{Traces: []TraceSummary{trace("x", 35, 9)}})
	if len(got) != 1 || got[0].Cursor != "35" {
		t.Fatalf("a trace on two clusters: %+v", got)
	}
}

func TestMergeSpans(t *testing.T) {
	got, truncated := MergeSpans(false, []Span{{SpanID: "b", StartNs: 2}}, []Span{{SpanID: "a", StartNs: 1}, {SpanID: "c", StartNs: 3}})
	if len(got) != 3 || got[0].SpanID != "a" || got[2].SpanID != "c" || truncated {
		t.Fatalf("spans in start order: %+v", got)
	}
}

func TestMergeUsage(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	v := func(f float64) *float64 { return &f }
	one := []UsagePoint{{T: at.Add(time.Minute), CPUTotal: v(100), CPUAvg: v(50), CPUMax: v(60), NetworkIn: v(5)}}
	two := []UsagePoint{{T: at, MemoryTotal: v(7)}, {T: at.Add(time.Minute), CPUTotal: v(300), CPUAvg: v(300), CPUMax: v(300)}}
	if got := MergeUsage(one); got[0].CPUAvg == nil {
		t.Fatal("one cluster's usage is kept as it is")
	}
	got := MergeUsage(one, nil, two)
	if len(got) != 2 || !got[0].T.Equal(at) || *got[0].MemoryTotal != 7 || got[0].CPUTotal != nil {
		t.Fatalf("points: %+v", got)
	}
	if p := got[1]; *p.CPUTotal != 400 || *p.CPUMax != 300 || p.CPUAvg != nil || *p.NetworkIn != 5 || p.NetworkOut != nil {
		t.Fatalf("merged: %+v", p)
	}
	if *one[0].CPUTotal != 100 {
		t.Fatal("merging changed a cluster's own points")
	}
}
