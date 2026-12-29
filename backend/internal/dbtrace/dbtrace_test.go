package dbtrace

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestName(t *testing.T) {
	for sql, want := range map[string]string{
		"-- name: GetBuild :one\nSELECT * FROM builds WHERE id = $1": "GetBuild",
		"  -- name: ListApps :many\nSELECT 1":                        "ListApps",
		"SELECT 1":                                                   "SELECT",
		"LISTEN aduana_agent":                                        "LISTEN",
		"begin":                                                      "BEGIN",
		"select pg_notify($1, $2)":                                   "SELECT",
		"":                                                           "other",
		"/* odd */ SELECT 1":                                         "other",
		"-- name: \nSELECT 'x' AS a ":                                "other",
	} {
		if got := Name(sql); got != want {
			t.Errorf("Name(%q) = %q, want %q", sql, got, want)
		}
	}
}

// A query is named by its sqlc name, and what it was called with is never recorded:
// arguments hold what people typed, secrets included.
func TestQueriesAreNamedAndTheirArgumentsLeftOut(t *testing.T) {
	url := os.Getenv("ADUANA_TEST_ADMIN_URL")
	if url == "" {
		t.Skip("ADUANA_TEST_ADMIN_URL is not set")
	}
	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = New()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := WatchPool(pool, "test"); err != nil {
		t.Fatal(err)
	}
	const secret = "a-secret-someone-typed"
	const sql = "-- name: EchoSecret :one\nSELECT $1::text"

	// Outside a trace, as a polling worker runs: timed, but no span.
	var got string
	if err := pool.QueryRow(ctx, sql, secret).Scan(&got); err != nil || got != secret {
		t.Fatal(got, err)
	}
	if n := len(spans.Ended()); n != 0 {
		t.Fatalf("%d spans outside a trace", n)
	}

	// Inside one: a span named after the query.
	traced, parent := otel.Tracer("test").Start(ctx, "request")
	if err := pool.QueryRow(traced, sql, secret).Scan(&got); err != nil {
		t.Fatal(err)
	}
	// A failing query says how it failed, by Postgres's code, not with its text.
	if _, err := pool.Exec(traced, "-- name: Broken :exec\nSELECT * FROM a_table_that_is_not_there"); err == nil {
		t.Fatal("the broken query worked")
	}
	parent.End()

	names := map[string]bool{}
	for _, s := range spans.Ended() {
		names[s.Name()] = true
		if s.Name() != "request" && s.Parent().SpanID() != parent.SpanContext().SpanID() {
			t.Errorf("%s isn't under the request", s.Name())
		}
		for _, kv := range s.Attributes() {
			if strings.Contains(kv.Value.Emit(), secret) || strings.Contains(kv.Value.Emit(), "SELECT") {
				t.Errorf("span %s holds the argument or the statement: %s", s.Name(), kv.Key)
			}
		}
	}
	if !names["EchoSecret"] || !names["Broken"] {
		t.Errorf("spans: %v", names)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	var failed string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			seen[m.Name]++
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == "db.client.operation.duration" {
				for _, p := range h.DataPoints {
					if name, _ := p.Attributes.Value("db.operation.name"); name.AsString() == "Broken" {
						code, _ := p.Attributes.Value("error.type")
						failed = code.AsString()
					}
					if name, _ := p.Attributes.Value("db.operation.name"); name.AsString() == "EchoSecret" && p.Count != 2 {
						t.Errorf("EchoSecret ran twice, counted %d", p.Count)
					}
				}
			}
		}
	}
	for _, name := range []string{"db.client.operation.duration", "db.client.connection.count", "db.client.connection.max"} {
		if seen[name] == 0 {
			t.Errorf("no %s", name)
		}
	}
	if failed != "42P01" { // undefined_table
		t.Errorf("the broken query's error type is %q", failed)
	}
}
