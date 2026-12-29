// Package obs is how aduana's own programs report on themselves. Every program logs JSON
// lines to standard output. When an OTLP endpoint is configured through the standard
// OTEL_* variables, it also pushes traces, metrics and logs there. Without one, tracing
// and metrics cost nothing: every tracer and meter is a no-op.
//
// The backend and the agent are separate Go modules, so this lives in a third.
package obs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Setup makes slog write JSON lines and, when an OTLP endpoint is configured, starts
// pushing traces, metrics and logs to it. Call it first, and call the function it returns
// before the program exits, so that what is still buffered gets sent.
func Setup(ctx context.Context, service, version string) (func(context.Context) error, error) {
	return setup(ctx, service, version, os.Getenv, os.Stdout)
}

func setup(ctx context.Context, service, version string, getenv func(string) string, out io.Writer) (func(context.Context) error, error) {
	level, text, err := logOptions(getenv)
	if err != nil {
		// Say why in the format people asked for everywhere else.
		slog.SetDefault(slog.New(newHandler(out, slog.LevelInfo, false, service, version)))
		return nil, err
	}
	stdout := newHandler(out, level, text, service, version)
	slog.SetDefault(slog.New(stdout))
	// OpenTelemetry's own complaints go to standard output only. Sending them through
	// the exporter they complain about would loop.
	own := slog.New(stdout)
	// Only its warnings and errors: at debug level it narrates every tracer it makes.
	otel.SetLogger(logr.FromSlogHandler(atLeast{stdout, slog.LevelWarn}))
	var last atomic.Int64
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		// A collector that is down fails every batch. Once a minute says enough.
		now := time.Now().Unix()
		if prev := last.Load(); now-prev >= 60 && last.CompareAndSwap(prev, now) {
			own.Warn("telemetry: export failed", "error", err)
		}
	}))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	signals, err := readSignals(getenv)
	if err != nil {
		return nil, err
	}
	if !signals.any() {
		return func(context.Context) error { return nil }, nil
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", service),
			attribute.String("service.version", version),
			attribute.String("service.instance.id", instance()),
		),
		// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win over the defaults above.
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
	)
	if err != nil && res == nil {
		return nil, fmt.Errorf("telemetry: describing this process: %w", err)
	}

	var stops []func(context.Context) error
	shutdown := func(ctx context.Context) error {
		var errs []error
		for i := len(stops) - 1; i >= 0; i-- {
			errs = append(errs, stops[i](ctx))
		}
		return errors.Join(errs...)
	}
	fail := func(err error) (func(context.Context) error, error) {
		_ = shutdown(ctx)
		return nil, fmt.Errorf("telemetry: %w", err)
	}

	if signals.traces != "" {
		exp, err := traceExporter(ctx, signals.traces)
		if err != nil {
			return fail(err)
		}
		tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
		otel.SetTracerProvider(tp)
		stops = append(stops, tp.Shutdown)
	}
	if signals.metrics != "" {
		exp, err := metricExporter(ctx, signals.metrics)
		if err != nil {
			return fail(err)
		}
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)), sdkmetric.WithResource(res))
		otel.SetMeterProvider(mp)
		stops = append(stops, mp.Shutdown)
		if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
			return fail(err)
		}
	}
	if signals.logs != "" {
		exp, err := logExporter(ctx, signals.logs)
		if err != nil {
			return fail(err)
		}
		lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)), sdklog.WithResource(res))
		stops = append(stops, lp.Shutdown)
		pushed := &contextHandler{Handler: otelslog.NewHandler(service, otelslog.WithLoggerProvider(lp), otelslog.WithVersion(version))}
		slog.SetDefault(slog.New(&fanout{level: level, handlers: []slog.Handler{stdout, pushed}}))
	}
	own.Info("telemetry: pushing over OTLP", "traces", signals.traces != "", "metrics", signals.metrics != "", "logs", signals.logs != "")
	return shutdown, nil
}

// instance tells replicas apart. In Kubernetes the host name is the pod's name.
func instance() string {
	if name, err := os.Hostname(); err == nil {
		return name
	}
	return "unknown"
}

// signals holds the protocol each signal is pushed with, or "" for a signal that isn't.
type signals struct{ traces, metrics, logs string }

func (s signals) any() bool { return s.traces != "" || s.metrics != "" || s.logs != "" }

// readSignals decides what to push from the standard variables. A signal is pushed when
// an endpoint is set for it or for all signals, unless its exporter is "none". Nothing is
// pushed without an endpoint: the specification's default of localhost would only fill
// the log with failed exports.
func readSignals(getenv func(string) string) (signals, error) {
	if getenv("OTEL_SDK_DISABLED") == "true" {
		return signals{}, nil
	}
	one := func(name string) (string, error) {
		switch exporter := getenv("OTEL_" + name + "_EXPORTER"); exporter {
		case "none":
			return "", nil
		case "", "otlp":
		default:
			return "", fmt.Errorf("OTEL_%s_EXPORTER must be otlp or none, not %q", name, exporter)
		}
		if getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && getenv("OTEL_EXPORTER_OTLP_"+name+"_ENDPOINT") == "" {
			return "", nil
		}
		protocol := getenv("OTEL_EXPORTER_OTLP_" + name + "_PROTOCOL")
		if protocol == "" {
			protocol = getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
		}
		switch protocol {
		case "":
			return "http/protobuf", nil
		case "http/protobuf", "grpc":
			return protocol, nil
		}
		return "", fmt.Errorf("the OTLP protocol must be http/protobuf or grpc, not %q", protocol)
	}
	var s signals
	var errs [3]error
	s.traces, errs[0] = one("TRACES")
	s.metrics, errs[1] = one("METRICS")
	s.logs, errs[2] = one("LOGS")
	return s, errors.Join(errs[:]...)
}
