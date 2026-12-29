package main

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"aduana/obs"
)

const telemetryScope = "aduana/agent"

// ownTelemetry is what the agent measures about itself. Without an OTLP endpoint every
// tracer and instrument here is a no-op.
type ownTelemetry struct {
	tracer trace.Tracer

	sessions      metric.Int64Counter
	applyDuration metric.Float64Histogram
	buildsRunning metric.Int64UpDownCounter
	buildDuration metric.Float64Histogram
	scanDuration  metric.Float64Histogram
	queryDuration metric.Float64Histogram
}

// newTelemetry makes the agent's instruments. connected and leading are read each time
// metrics are exported.
func newTelemetry(connected, leading func() bool) *ownTelemetry {
	meter := otel.GetMeterProvider().Meter(telemetryScope)
	t := &ownTelemetry{tracer: otel.GetTracerProvider().Tracer(telemetryScope)}
	must := func(err error) {
		if err != nil {
			otel.Handle(err)
		}
	}
	seconds := metric.WithExplicitBucketBoundaries(obs.DurationBuckets...)
	long := metric.WithExplicitBucketBoundaries(5, 10, 30, 60, 120, 300, 600, 900, 1800, 3600)
	var err error
	t.sessions, err = meter.Int64Counter("aduana.agent.sessions", metric.WithUnit("{connection}"),
		metric.WithDescription("Connections to the platform that were established. More than one means it reconnected."))
	must(err)
	t.applyDuration, err = meter.Float64Histogram("aduana.agent.bundle.apply.duration", metric.WithUnit("s"),
		metric.WithDescription("How long applying a bundle takes."), seconds)
	must(err)
	t.buildsRunning, err = meter.Int64UpDownCounter("aduana.agent.builds.running", metric.WithUnit("{build}"),
		metric.WithDescription("Builds and base image updates this agent follows now."))
	must(err)
	t.buildDuration, err = meter.Float64Histogram("aduana.agent.build.duration", metric.WithUnit("s"),
		metric.WithDescription("How long a build or base image update takes in the cluster."), long)
	must(err)
	t.scanDuration, err = meter.Float64Histogram("aduana.agent.scan.duration", metric.WithUnit("s"),
		metric.WithDescription("How long scanning an image takes in the cluster."), long)
	must(err)
	t.queryDuration, err = meter.Float64Histogram("aduana.agent.query.duration", metric.WithUnit("s"),
		metric.WithDescription("How long a telemetry query takes against the cluster's store."), seconds)
	must(err)

	isConnected, err := meter.Int64ObservableUpDownCounter("aduana.agent.connected", metric.WithUnit("{connection}"),
		metric.WithDescription("1 while this agent is connected to the platform."))
	must(err)
	isLeading, err := meter.Int64ObservableUpDownCounter("aduana.agent.leader", metric.WithUnit("{replica}"),
		metric.WithDescription("1 on the replica that holds the lease and does the work."))
	must(err)
	if isConnected != nil && isLeading != nil {
		_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
			o.ObserveInt64(isConnected, flag(connected()))
			o.ObserveInt64(isLeading, flag(leading()))
			return nil
		}, isConnected, isLeading)
		must(err)
	}
	return t
}

func flag(on bool) int64 {
	if on {
		return 1
	}
	return 0
}

// work starts a span for something the platform asked for. traceparent is the trace the
// platform's message named. The work joins it, so that it shows up in the trace of the
// request that caused it. Without one the span starts a trace of the agent's own.
func (t *ownTelemetry) work(ctx context.Context, traceparent, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return t.tracer.Start(obs.Extract(ctx, traceparent), name, trace.WithAttributes(attrs...))
}

// finish ends a span, marking it failed when ok is false. What went wrong is in the
// result the agent reports and in its log, not on the span.
func finish(span trace.Span, ok bool) {
	if !ok {
		span.SetStatus(codes.Error, "failed")
	}
	span.End()
}

func since(started time.Time) float64 { return time.Since(started).Seconds() }

func outcome(ok bool) attribute.KeyValue {
	if ok {
		return attribute.String("aduana.outcome", "succeeded")
	}
	return attribute.String("aduana.outcome", "failed")
}
