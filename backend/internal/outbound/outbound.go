// Package outbound measures the HTTP calls the backend makes: to Git servers, registries,
// webhooks, the identity provider and other replicas.
package outbound

import (
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"aduana/obs"
)

const scope = "aduana/backend/outbound"

// The kinds of server the backend calls.
const (
	Git      = "git"
	Registry = "registry"
	Webhook  = "webhook"
	ECR      = "ecr"
	OIDC     = "oidc"
	Replica  = "replica"
)

type transport struct {
	base     http.RoundTripper
	peer     string
	tracer   trace.Tracer
	duration metric.Float64Histogram
}

// Transport wraps base, or the default transport when base is nil, so that each call is
// timed and, inside a trace, gets a span. peer says what kind of server is called.
//
// Only the method, the host and the status are recorded. A URL's path can be a secret by
// itself, as a chat webhook's is, and query strings carry tokens, so neither is kept.
// The trace is passed on only to other replicas: no outside server needs it.
func Transport(base http.RoundTripper, peer string) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	duration, err := otel.GetMeterProvider().Meter(scope).Float64Histogram("http.client.request.duration",
		metric.WithUnit("s"), metric.WithDescription("How long the backend's outbound HTTP calls take."),
		metric.WithExplicitBucketBoundaries(obs.DurationBuckets...))
	if err != nil {
		otel.Handle(err)
	}
	return &transport{base: base, peer: peer, tracer: otel.GetTracerProvider().Tracer(scope), duration: duration}
}

func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx := r.Context()
	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", r.Method),
		attribute.String("server.address", r.URL.Hostname()),
		attribute.String("aduana.peer", t.peer),
	}
	// A span only inside a trace: a worker polling a Git server every few seconds would
	// otherwise make a trace of its own each time.
	var span trace.Span
	if trace.SpanContextFromContext(ctx).IsValid() {
		ctx, span = t.tracer.Start(ctx, r.Method+" "+t.peer, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
		defer span.End()
		r = r.Clone(ctx)
		if t.peer == Replica {
			if tp := obs.Inject(ctx); tp != "" {
				r.Header.Set("traceparent", tp)
			}
		}
	}
	started := time.Now()
	res, err := t.base.RoundTrip(r)
	if err != nil {
		attrs = append(attrs, attribute.String("error.type", "request"))
		if span != nil {
			span.SetStatus(codes.Error, "the call failed")
		}
	} else {
		attrs = append(attrs, attribute.Int("http.response.status_code", res.StatusCode))
		if span != nil {
			span.SetAttributes(attribute.Int("http.response.status_code", res.StatusCode))
			if res.StatusCode >= 400 {
				span.SetStatus(codes.Error, strconv.Itoa(res.StatusCode))
			}
		}
	}
	if t.duration != nil {
		t.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attrs...))
	}
	return res, err
}
