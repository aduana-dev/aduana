package telemetry

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestQuantilesFromBuckets(t *testing.T) {
	h := histogram{}
	h.add([]float64{0.1, 1}, []uint64{7, 2, 1})
	h.add([]float64{0.1, 1}, []uint64{7, 2, 1})
	if p := h.quantile(0.5); p == nil || *p < 0.071 || *p > 0.072 {
		t.Errorf("p50: %v", p)
	}
	if p := h.quantile(0.8); p == nil || *p < 0.54 || *p > 0.56 { // A quarter into the second bucket
		t.Errorf("p80: %v", *p)
	}
	if p := h.quantile(0.99); p == nil || *p != 1 {
		t.Errorf("above the last bound, the answer is that bound: %v", p)
	}
	if (histogram{}).quantile(0.5) != nil {
		t.Error("no requests, no quantile")
	}
	// Other bounds can't be merged; the fuller histogram wins.
	h.add([]float64{5}, []uint64{1, 0})
	if len(h.bounds) != 2 {
		t.Error("a smaller histogram with other bounds replaced the larger")
	}
	h.add([]float64{5}, []uint64{1}) // Malformed
	if total(h.buckets) != 20 {
		t.Errorf("total: %d", total(h.buckets))
	}
}

func TestLogShapes(t *testing.T) {
	app := uuid.New()
	var gotSQL string
	var gotParams map[string]string
	run := func(_ context.Context, sql string, params map[string]string) ([]byte, error) {
		gotSQL, gotParams = sql, params
		return []byte(`{"data":[["` + app.String() + `","200","150","120"]]}`), nil
	}
	since := time.Unix(1700000000, 0)
	got, err := LogShapes(context.Background(), run, Scope{Apps: []uuid.UUID{app}}, since)
	if err != nil {
		t.Fatal(err)
	}
	if want := (LogShape{Lines: 200, JSON: 150, JSONLevel: 120}); got[app.String()] != want {
		t.Errorf("got %+v", got)
	}
	if !strings.Contains(gotSQL, "LIMIT 1000 BY ServiceName") || gotParams["apps"] != "['"+app.String()+"']" || gotParams["from"] != "1700000000000000000" {
		t.Errorf("sql %q params %v", gotSQL, gotParams)
	}
	// No apps: nothing to ask the cluster.
	if got, err := LogShapes(context.Background(), nil, Scope{}, since); err != nil || len(got) != 0 {
		t.Errorf("got %v %v", got, err)
	}
}

func TestTraceFilters(t *testing.T) {
	app := uuid.New()
	var gotSQL string
	var gotParams map[string]string
	run := func(_ context.Context, sql string, params map[string]string) ([]byte, error) {
		gotSQL, gotParams = sql, params
		return []byte(`{"data":[]}`), nil
	}
	w := Window{From: time.Unix(1700000000, 0), To: time.Unix(1700003600, 0)}
	f := TraceFilter{OKOnly: true, Fields: []FieldFilter{
		{Key: "method", Value: "get"},
		{Key: "status", Value: "200", Not: true},
		{Key: "trace", Value: "4BF92F3577B34DA6A3CE929D0E0E4736"},
		{Key: "user.id", Value: "42"},
	}}
	if _, _, err := Traces(context.Background(), run, Scope{Apps: []uuid.UUID{app}}, w, f); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"NOT failed",
		"upper(SpanAttributes['http.request.method']) = {t0v:String}",
		"SpanAttributes['http.response.status_code'] != {t1v:String}",
		"lower(TraceId) = {t2v:String}",
		"SpanAttributes[{t3k:String}] = {t3v:String}",
	} {
		if !strings.Contains(gotSQL, want) {
			t.Errorf("sql lacks %q:\n%s", want, gotSQL)
		}
	}
	if gotParams["t0v"] != stringParam("GET") || gotParams["t2v"] != stringParam("4bf92f3577b34da6a3ce929d0e0e4736") || gotParams["t3k"] != stringParam("user.id") {
		t.Errorf("params %v", gotParams)
	}
}

func TestTraceSorts(t *testing.T) {
	app := uuid.New()
	var gotSQL string
	var gotParams map[string]string
	rows := `{"data":[["a","100","` + app.String() + `","p","GET /a","GET","/a","200","0","3000000"],["b","200","` + app.String() + `","p","GET /b","GET","/b","200","0","2000000"]]}`
	run := func(_ context.Context, sql string, params map[string]string) ([]byte, error) {
		gotSQL, gotParams = sql, params
		return []byte(rows), nil
	}
	sc, w := Scope{Apps: []uuid.UUID{app}}, Window{From: time.Unix(1700000000, 0), To: time.Unix(1700003600, 0)}

	// The slowest first, one per page: the token carries the duration and the start.
	got, next, err := Traces(context.Background(), run, sc, w, TraceFilter{Sort: "slowest", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].TraceID != "a" || next != "3000000.100" {
		t.Errorf("got %+v next %q", got, next)
	}
	if !strings.Contains(gotSQL, "ORDER BY Duration DESC, Timestamp DESC LIMIT 2") {
		t.Errorf("sql:\n%s", gotSQL)
	}
	if _, _, err := Traces(context.Background(), run, sc, w, TraceFilter{Sort: "slowest", Before: next, Limit: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotSQL, "(Duration, toUnixTimestamp64Nano(Timestamp)) < ({pageDuration:UInt64}, {pageTime:Int64})") ||
		gotParams["pageDuration"] != "3000000" || gotParams["pageTime"] != "100" {
		t.Errorf("sql %s params %v", gotSQL, gotParams)
	}
	if _, _, err := Traces(context.Background(), run, sc, w, TraceFilter{Sort: "fastest", Before: next}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotSQL, ") > ({pageDuration:UInt64}") || !strings.Contains(gotSQL, "ORDER BY Duration ASC, Timestamp ASC") {
		t.Errorf("sql:\n%s", gotSQL)
	}
	// A newest-first token isn't one of a duration sort.
	if _, _, err := Traces(context.Background(), run, sc, w, TraceFilter{Sort: "slowest", Before: "100"}); err != ErrBadCursor {
		t.Errorf("err %v", err)
	}

	// The newest first, as before: the token is the start, and the last page has none.
	got, next, err = Traces(context.Background(), run, sc, w, TraceFilter{Before: "300"})
	if err != nil || len(got) != 2 || next != "" {
		t.Errorf("got %+v next %q err %v", got, next, err)
	}
	if !strings.Contains(gotSQL, "Timestamp < fromUnixTimestamp64Nano({before:Int64})") || !strings.Contains(gotSQL, "ORDER BY Timestamp DESC") {
		t.Errorf("sql:\n%s", gotSQL)
	}
	if _, next, _ = Traces(context.Background(), run, sc, w, TraceFilter{Limit: 1}); next != "100" {
		t.Errorf("next %q", next)
	}
	if _, _, err := Traces(context.Background(), run, sc, w, TraceFilter{Sort: "oldest", Before: "100"}); err != nil || !strings.Contains(gotSQL, "Timestamp > fromUnixTimestamp64Nano({pageTime:Int64})") {
		t.Errorf("err %v sql:\n%s", err, gotSQL)
	}
}
