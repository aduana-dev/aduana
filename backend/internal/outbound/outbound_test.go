package outbound

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// A webhook's address can be a secret by itself, and query strings carry tokens. Calls
// are recorded by method, host and status only, and the trace is passed on to other
// replicas and to nobody else.
func TestCallsAreRecordedWithoutTheirAddress(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))

	var sentAlong []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentAlong = append(sentAlong, r.Header.Get("traceparent"))
		if strings.HasPrefix(r.URL.Path, "/missing") {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	call := func(ctx context.Context, peer, path string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, nil)
		res, err := (&http.Client{Transport: Transport(nil, peer)}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}

	// Outside a trace, as a polling worker calls: timed, but no span.
	call(context.Background(), Git, "/rest/api/latest/repos?limit=100")
	if n := len(spans.Ended()); n != 0 {
		t.Fatalf("%d spans outside a trace", n)
	}

	ctx, parent := otel.Tracer("test").Start(context.Background(), "request")
	call(ctx, Webhook, "/services/T000/B000/the-secret-part?token=another-secret")
	call(ctx, Replica, "/peer/v1/telemetry-query")
	call(ctx, Registry, "/missing")
	parent.End()

	if sentAlong[0] != "" || sentAlong[1] != "" || sentAlong[3] != "" {
		t.Errorf("the trace was sent to an outside server: %q", sentAlong)
	}
	if !strings.Contains(sentAlong[2], parent.SpanContext().TraceID().String()) {
		t.Errorf("the trace wasn't passed on to the replica: %q", sentAlong[2])
	}
	names := map[string]bool{}
	for _, s := range spans.Ended() {
		names[s.Name()] = true
		for _, kv := range s.Attributes() {
			if v := kv.Value.Emit(); strings.Contains(v, "secret") || strings.Contains(v, "/services") {
				t.Errorf("span %s holds the address in %s: %s", s.Name(), kv.Key, v)
			}
		}
	}
	if !names["POST webhook"] || !names["POST replica"] || !names["POST registry"] {
		t.Errorf("spans: %v", names)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	peers := map[string]string{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == "http.client.request.duration" {
				for _, p := range h.DataPoints {
					peer, _ := p.Attributes.Value("aduana.peer")
					status, _ := p.Attributes.Value("http.response.status_code")
					peers[peer.AsString()] = status.Emit()
					for _, kv := range p.Attributes.ToSlice() {
						if strings.Contains(kv.Value.Emit(), "secret") {
							t.Errorf("a metric holds the address: %s", kv.Key)
						}
					}
				}
			}
		}
	}
	if peers[Git] != "200" || peers[Webhook] != "200" || peers[Registry] != "404" || peers[Replica] != "200" {
		t.Errorf("durations by peer: %v", peers)
	}
}
