package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"aduana/obs"
)

const telemetryScope = "aduana/backend"

// ownTelemetry is what the backend measures about itself. Without an OTLP endpoint every
// tracer and instrument here is a no-op, so the calls cost next to nothing.
//
// What happens to builds, deploys and everything else people or the platform change is
// counted where it is recorded, in the audit recorder (aduana.audit.events).
type ownTelemetry struct {
	tracer trace.Tracer

	requestDuration metric.Float64Histogram
	eventStreams    metric.Int64UpDownCounter
	agentMessages   metric.Int64Counter
	messageDuration metric.Float64Histogram
	workerDuration  metric.Float64Histogram
	workerErrors    metric.Int64Counter
	buildDuration   metric.Float64Histogram
	scans           metric.Int64Counter
	webhooks        metric.Int64Counter
}

func newOwnTelemetry(s *Server) *ownTelemetry {
	meter := otel.GetMeterProvider().Meter(telemetryScope)
	t := &ownTelemetry{tracer: otel.GetTracerProvider().Tracer(telemetryScope)}
	seconds := metric.WithExplicitBucketBoundaries(obs.DurationBuckets...)
	must := func(err error) {
		if err != nil {
			otel.Handle(err)
		}
	}
	var err error
	// The boundaries the HTTP conventions name, so shared dashboards read them.
	t.requestDuration, err = meter.Float64Histogram("http.server.request.duration", metric.WithUnit("s"),
		metric.WithDescription("How long API requests take. Streams and the agents' connections aren't counted."),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10))
	must(err)
	t.eventStreams, err = meter.Int64UpDownCounter("aduana.event_streams", metric.WithUnit("{stream}"),
		metric.WithDescription("Event and log streams that browsers hold open."))
	must(err)
	t.agentMessages, err = meter.Int64Counter("aduana.agent.messages", metric.WithUnit("{message}"),
		metric.WithDescription("Messages received from agents, by type."))
	must(err)
	t.messageDuration, err = meter.Float64Histogram("aduana.agent.message.duration", metric.WithUnit("s"),
		metric.WithDescription("How long an agent's message takes to handle, by type."), seconds)
	must(err)
	t.workerDuration, err = meter.Float64Histogram("aduana.worker.duration", metric.WithUnit("s"),
		metric.WithDescription("How long one round of a background worker takes."), seconds)
	must(err)
	t.workerErrors, err = meter.Int64Counter("aduana.worker.errors", metric.WithUnit("{round}"),
		metric.WithDescription("Rounds of a background worker that logged an error."))
	must(err)
	t.buildDuration, err = meter.Float64Histogram("aduana.build.duration", metric.WithUnit("s"),
		metric.WithDescription("From sending a build to its cluster until the cluster reported how it ended."),
		metric.WithExplicitBucketBoundaries(5, 10, 30, 60, 120, 300, 600, 900, 1800, 3600))
	must(err)
	t.scans, err = meter.Int64Counter("aduana.scans", metric.WithUnit("{scan}"),
		metric.WithDescription("Scan results received from clusters, by how they ended."))
	must(err)
	t.webhooks, err = meter.Int64Counter("aduana.webhook.deliveries", metric.WithUnit("{delivery}"),
		metric.WithDescription("Deploy webhook deliveries attempted, by how they ended."))
	must(err)

	connections, err := meter.Int64ObservableUpDownCounter("aduana.agent.connections", metric.WithUnit("{connection}"),
		metric.WithDescription("Agents connected to this replica."))
	must(err)
	queued, err := meter.Int64ObservableUpDownCounter("aduana.builds.queued", metric.WithUnit("{build}"),
		metric.WithDescription("Builds waiting to be sent to a cluster."))
	must(err)
	if connections != nil && queued != nil {
		_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
			o.ObserveInt64(connections, int64(len(s.hub.connected())))
			// Read once per export, a minute apart by default. Every replica reports the
			// same number, so dashboards take the highest, not the sum.
			if n, err := s.q.CountQueuedBuilds(ctx); err == nil {
				o.ObserveInt64(queued, n)
			}
			return nil
		}, connections, queued)
		must(err)
	}
	return t
}

// tick runs one round of a background worker and measures it. A round counts as failed
// when anything in it logged an error with the round's context.
func (s *Server) tick(ctx context.Context, worker string, round func(context.Context)) {
	ctx, failed := obs.WatchErrors(ctx)
	started := time.Now()
	round(ctx)
	attrs := metric.WithAttributes(attribute.String("aduana.worker", worker))
	s.own.workerDuration.Record(ctx, time.Since(started).Seconds(), attrs)
	if failed() && ctx.Err() == nil {
		s.own.workerErrors.Add(ctx, 1, attrs)
	}
}

// work starts a span for a unit of background work that changes something: sending a
// build, delivering a webhook. Idle rounds of a worker make no trace. The caller ends
// the span, usually through finish.
func (s *Server) work(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return s.own.tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// step starts a span only inside a trace. It is for work that requests and background
// polling both do, such as asking a cluster's agent a question: the request's trace shows
// it, and the polling makes no trace of its own.
func (s *Server) step(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx, trace.SpanFromContext(context.Background()) // A span that records nothing
	}
	return s.own.tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

// finish ends a span, marking it failed when err is set. The error's text isn't
// recorded: errors from dependencies can quote what was sent to them.
func finish(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, "failed")
	}
	span.End()
}

// isStream says whether a request stays open: an event stream, or a connection that is
// taken over, as an agent's is. They aren't traced or timed as requests. A span would
// last as long as the stream and collect every query made for it.
func isStream(r *http.Request) bool {
	return isEventStream(r) || strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func isEventStream(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

// methodName is a request's method as telemetry records it. The caller chooses the method,
// so any but the standard ones counts as "_OTHER", as the HTTP conventions name it.
func methodName(method string) string {
	switch method {
	case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace:
		return method
	}
	return "_OTHER"
}

// spanName names a request's span. The conventions call one with another method "HTTP".
func spanName(method string) string {
	if name := methodName(method); name != "_OTHER" {
		return name
	}
	return "HTTP"
}

// startRequest starts a request's span. On the public API a trace someone sent along is
// linked, not continued: anyone can reach it, and a caller who chose the trace could
// also choose that it is sampled. Replicas calling each other are trusted to continue.
func (s *Server) startRequest(r *http.Request, trusted bool) (context.Context, trace.Span) {
	ctx := r.Context()
	opts := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindServer),
		// The path, never the query string: sign-in codes travel there.
		trace.WithAttributes(attribute.String("http.request.method", methodName(r.Method)), attribute.String("url.path", r.URL.Path)),
	}
	if incoming := r.Header.Get("traceparent"); incoming != "" {
		if trusted {
			ctx = obs.Extract(ctx, incoming)
		} else if sc := trace.SpanContextFromContext(obs.Extract(context.Background(), incoming)); sc.IsValid() {
			opts = append(opts, trace.WithLinks(trace.Link{SpanContext: sc}))
		}
	}
	return s.own.tracer.Start(ctx, spanName(r.Method), opts...)
}

// endRequest names the span after the route, which is only known once the request was
// routed, and records how long the request took.
func (s *Server) endRequest(r *http.Request, span trace.Span, w *statusWriter, started time.Time, stream bool) {
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	route := routeOf(r)
	if span != nil {
		if route != "" {
			span.SetName(spanName(r.Method) + " " + route)
			span.SetAttributes(attribute.String("http.route", route))
		}
		span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(status))
		}
		span.End()
	}
	if stream || r.URL.Path == "/healthz" {
		return
	}
	// With no route, every probe of a made-up path would otherwise become a series.
	if route == "" {
		route = "unmatched"
	}
	s.own.requestDuration.Record(r.Context(), time.Since(started).Seconds(), metric.WithAttributes(
		attribute.String("http.request.method", methodName(r.Method)),
		attribute.String("http.route", route),
		attribute.Int("http.response.status_code", status),
	))
}
