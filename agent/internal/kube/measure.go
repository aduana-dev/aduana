package kube

import (
	"net/http"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// measured times every call to the Kubernetes API. There are no spans: applying one
// bundle can make thousands of calls, and a trace that large is of no use. The path isn't
// recorded either, since it names the objects.
type measured struct {
	base     http.RoundTripper
	duration metric.Float64Histogram
}

func measure(base http.RoundTripper) http.RoundTripper {
	duration, err := otel.GetMeterProvider().Meter("aduana/agent/kube").Float64Histogram("http.client.request.duration",
		metric.WithUnit("s"), metric.WithDescription("How long the agent's calls to the Kubernetes API take."),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30))
	if err != nil {
		otel.Handle(err)
		return base
	}
	return &measured{base: base, duration: duration}
}

func (m *measured) RoundTrip(r *http.Request) (*http.Response, error) {
	started := time.Now()
	res, err := m.base.RoundTrip(r)
	attrs := []attribute.KeyValue{attribute.String("http.request.method", r.Method), attribute.String("aduana.peer", "kubernetes")}
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", "request"))
	} else {
		attrs = append(attrs, attribute.Int("http.response.status_code", res.StatusCode))
	}
	// A watch stays open for minutes by design, so it would only distort the durations.
	if r.URL.Query().Get("watch") != "true" {
		m.duration.Record(r.Context(), time.Since(started).Seconds(), metric.WithAttributes(attrs...))
	}
	return res, err
}
