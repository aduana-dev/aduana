package obs

import (
	"context"

	"go.opentelemetry.io/otel/propagation"
)

const traceparent = "traceparent"

// Inject is ctx's trace as a W3C traceparent value, or "" when ctx has none. It is for
// work that leaves the process some other way than HTTP: a message to an agent, a row
// in a queue.
func Inject(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	return carrier[traceparent]
}

// Extract continues the trace a traceparent value names. Spans started from the returned
// context belong to it. An empty or malformed value leaves ctx as it is.
func Extract(ctx context.Context, value string) context.Context {
	if value == "" {
		return ctx
	}
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{traceparent: value})
}

// DurationBuckets are histogram boundaries in seconds, from 5 ms to 5 minutes. The SDK's
// defaults are meant for milliseconds and would put every duration in its first bucket.
var DurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
