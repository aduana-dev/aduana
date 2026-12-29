package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

func env(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

// lines parses what was logged, failing on anything that isn't one JSON object per line.
func lines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var all []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("not a JSON line: %q: %v", raw, err)
		}
		all = append(all, line)
	}
	return all
}

func TestLinesAreJSONWithTheirContext(t *testing.T) {
	var out bytes.Buffer
	stop, err := setup(context.Background(), "aduana-test", "1.2.3", env(nil), &out)
	if err != nil {
		t.Fatal(err)
	}
	defer stop(context.Background())

	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d, 0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36},
		SpanID:  trace.SpanID{0x00, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7},
	})
	ctx := trace.ContextWithSpanContext(WithRequestID(context.Background(), "req-1"), sc)
	slog.InfoContext(ctx, "deployed", "app", "checkout")
	slog.Debug("not at the default level")
	slog.Warn("no context")

	got := lines(t, &out)
	if len(got) != 2 {
		t.Fatalf("want 2 lines, got %d: %v", len(got), got)
	}
	want := map[string]any{
		"level": "INFO", "msg": "deployed", "service": "aduana-test", "version": "1.2.3", "app": "checkout",
		"request_id": "req-1", "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736", "span_id": "00f067aa0ba902b7",
	}
	for k, v := range want {
		if got[0][k] != v {
			t.Errorf("%s = %v, want %v", k, got[0][k], v)
		}
	}
	if _, err := time.Parse(time.RFC3339Nano, got[0]["time"].(string)); err != nil {
		t.Errorf("time: %v", err)
	}
	for _, k := range []string{"request_id", "trace_id", "span_id"} {
		if _, ok := got[1][k]; ok {
			t.Errorf("a line without context has %s", k)
		}
	}
}

func TestLogLevelAndFormat(t *testing.T) {
	var out bytes.Buffer
	if _, err := setup(context.Background(), "s", "v", env(map[string]string{"ADUANA_LOG_LEVEL": "debug"}), &out); err != nil {
		t.Fatal(err)
	}
	slog.Debug("shown")
	if got := lines(t, &out); len(got) != 1 || got[0]["level"] != "DEBUG" {
		t.Errorf("debug level: %v", got)
	}

	out.Reset()
	if _, err := setup(context.Background(), "s", "v", env(map[string]string{"ADUANA_LOG_FORMAT": "text"}), &out); err != nil {
		t.Fatal(err)
	}
	slog.Info("plain")
	if !strings.Contains(out.String(), "msg=plain") {
		t.Errorf("text format: %q", out.String())
	}

	for _, bad := range []map[string]string{{"ADUANA_LOG_LEVEL": "loud"}, {"ADUANA_LOG_FORMAT": "xml"}} {
		if _, err := setup(context.Background(), "s", "v", env(bad), &out); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}

// The standard library's logger is what net/http and others write through.
func TestStandardLoggerWritesJSON(t *testing.T) {
	var out bytes.Buffer
	if _, err := setup(context.Background(), "s", "v", env(nil), &out); err != nil {
		t.Fatal(err)
	}
	slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn).Print("http: TLS handshake error")
	got := lines(t, &out)
	if len(got) != 1 || got[0]["level"] != "WARN" || got[0]["msg"] != "http: TLS handshake error" {
		t.Errorf("got %v", got)
	}
}

func TestSignals(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want signals
		bad  bool
	}{
		{name: "nothing without an endpoint", env: nil},
		{name: "everything with one", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318"},
			want: signals{"http/protobuf", "http/protobuf", "http/protobuf"}},
		{name: "grpc", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4317", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"},
			want: signals{"grpc", "grpc", "grpc"}},
		{name: "one signal's endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://c:4318/v1/traces"},
			want: signals{traces: "http/protobuf"}},
		{name: "a signal turned off", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_LOGS_EXPORTER": "none"},
			want: signals{traces: "http/protobuf", metrics: "http/protobuf"}},
		{name: "a signal's own protocol", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL": "grpc"},
			want: signals{"http/protobuf", "grpc", "http/protobuf"}},
		{name: "the SDK turned off", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_SDK_DISABLED": "true"}},
		{name: "an exporter aduana doesn't have", env: map[string]string{"OTEL_METRICS_EXPORTER": "prometheus"}, bad: true},
		{name: "a protocol the exporters don't speak", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c:4318", "OTEL_EXPORTER_OTLP_PROTOCOL": "http/json"}, bad: true},
	}
	for _, c := range cases {
		got, err := readSignals(env(c.env))
		if c.bad {
			if err == nil {
				t.Errorf("%s: accepted", c.name)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
}

// Without an endpoint nothing is started: spans are no-ops and carry no IDs.
func TestNothingIsPushedWithoutAnEndpoint(t *testing.T) {
	var out bytes.Buffer
	stop, err := setup(context.Background(), "s", "v", env(nil), &out)
	if err != nil {
		t.Fatal(err)
	}
	defer stop(context.Background())
	ctx, span := otel.Tracer("test").Start(context.Background(), "work")
	defer span.End()
	if span.SpanContext().IsValid() || Inject(ctx) != "" {
		t.Error("a span was recorded without an endpoint")
	}
}

func TestTraceContextRoundTrip(t *testing.T) {
	const value = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx := Extract(context.Background(), value)
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() || !sc.IsRemote() || !sc.IsSampled() || sc.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("extracted %+v", sc)
	}
	if got := Inject(ctx); got != value {
		t.Errorf("injected %q, want %q", got, value)
	}
	for _, bad := range []string{"", "nonsense", "00-00000000000000000000000000000000-0000000000000000-01"} {
		if trace.SpanContextFromContext(Extract(context.Background(), bad)).IsValid() {
			t.Errorf("%q was taken as a trace", bad)
		}
	}
}

// With an endpoint, traces, metrics and logs all arrive there, and stdout still gets
// every line.
func TestPushesAllThreeSignals(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]int{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer collector.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)

	var out bytes.Buffer
	stop, err := setup(context.Background(), "aduana-test", "1.2.3", os.Getenv, &out)
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := otel.Tracer("test").Start(context.Background(), "work")
	if !span.SpanContext().IsValid() {
		t.Fatal("no span was recorded with an endpoint set")
	}
	counter, err := otel.Meter("test").Int64Counter("aduana.test")
	if err != nil {
		t.Fatal(err)
	}
	counter.Add(ctx, 1)
	slog.InfoContext(ctx, "pushed and printed")
	span.End()
	if err := stop(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/v1/traces", "/v1/metrics", "/v1/logs"} {
		if seen[path] == 0 {
			t.Errorf("nothing arrived at %s (got %v)", path, seen)
		}
	}
	var printed bool
	for _, line := range lines(t, &out) {
		if line["msg"] == "pushed and printed" {
			printed = line["trace_id"] == span.SpanContext().TraceID().String()
		}
	}
	if !printed {
		t.Errorf("the line isn't on standard output with its trace: %s", out.String())
	}
}

// A worker's round counts as failed when it logged an error with the round's context.
func TestWatchErrors(t *testing.T) {
	var out bytes.Buffer
	if _, err := setup(context.Background(), "s", "v", env(nil), &out); err != nil {
		t.Fatal(err)
	}
	ctx, failed := WatchErrors(context.Background())
	slog.WarnContext(ctx, "not an error")
	slog.Error("an error from somewhere else")
	if failed() {
		t.Fatal("counted a warning, or another context's error")
	}
	slog.ErrorContext(context.WithValue(ctx, struct{}{}, 1), "this round's error")
	if !failed() {
		t.Fatal("missed the round's error")
	}
}
