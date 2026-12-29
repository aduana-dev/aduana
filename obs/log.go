package obs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/otel/trace"
)

type requestIDKey struct{}

// WithRequestID marks everything logged with ctx as belonging to one request.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID is the request ctx belongs to, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

type errorWatchKey struct{}

// WatchErrors returns a context and a function that says whether anything was logged at
// error level with that context since. A background worker's round uses it to count the
// rounds that went wrong, without every step having to hand its error back up.
func WatchErrors(ctx context.Context) (context.Context, func() bool) {
	seen := &atomic.Bool{}
	return context.WithValue(ctx, errorWatchKey{}, seen), seen.Load
}

// logOptions reads ADUANA_LOG_LEVEL and ADUANA_LOG_FORMAT.
func logOptions(getenv func(string) string) (slog.Level, bool, error) {
	level := slog.LevelInfo
	switch v := strings.ToLower(getenv("ADUANA_LOG_LEVEL")); v {
	case "", "info":
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		return level, false, fmt.Errorf("ADUANA_LOG_LEVEL must be debug, info, warn or error, not %q", v)
	}
	switch v := strings.ToLower(getenv("ADUANA_LOG_FORMAT")); v {
	case "", "json":
		return level, false, nil
	case "text":
		return level, true, nil
	default:
		return level, false, fmt.Errorf("ADUANA_LOG_FORMAT must be json or text, not %q", v)
	}
}

// NewJSONHandler is the handler Setup installs, writing to w. Tests use it to read what
// a program logs.
func NewJSONHandler(w io.Writer, level slog.Level, service, version string) slog.Handler {
	return newHandler(w, level, false, service, version)
}

// newHandler writes one JSON object per line: time, level, msg, service and version,
// then whatever the call adds. Text is for reading in a terminal.
func newHandler(w io.Writer, level slog.Level, text bool, service, version string) slog.Handler {
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewJSONHandler(w, opts)
	if text {
		h = slog.NewTextHandler(w, opts)
	}
	h = h.WithAttrs([]slog.Attr{slog.String("service", service), slog.String("version", version)})
	return &contextHandler{Handler: h, traceIDs: true}
}

// contextHandler adds what the context knows about a line: the request it belongs to,
// and its trace. A line logged without its context (slog.Info rather than
// slog.InfoContext) carries neither.
type contextHandler struct {
	slog.Handler
	// traceIDs writes trace_id and span_id as fields. The OTLP log handler leaves them
	// out, because a log record there carries its trace by itself.
	traceIDs bool
}

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError {
		if seen, _ := ctx.Value(errorWatchKey{}).(*atomic.Bool); seen != nil {
			seen.Store(true)
		}
	}
	if id := RequestID(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if h.traceIDs {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{Handler: h.Handler.WithAttrs(attrs), traceIDs: h.traceIDs}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{Handler: h.Handler.WithGroup(name), traceIDs: h.traceIDs}
}

// fanout sends each line to several handlers: standard output always, and the OTLP log
// exporter when one is configured. The level is checked once, here, because the OTLP
// handler accepts every level.
type fanout struct {
	level    slog.Level
	handlers []slog.Handler
}

func (f *fanout) Enabled(_ context.Context, l slog.Level) bool { return l >= f.level }

func (f *fanout) Handle(ctx context.Context, r slog.Record) error {
	var first error
	for _, h := range f.handlers {
		if !h.Enabled(ctx, r.Level) {
			continue
		}
		if err := h.Handle(ctx, r.Clone()); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (f *fanout) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := &fanout{level: f.level, handlers: make([]slog.Handler, len(f.handlers))}
	for i, h := range f.handlers {
		out.handlers[i] = h.WithAttrs(attrs)
	}
	return out
}

func (f *fanout) WithGroup(name string) slog.Handler {
	out := &fanout{level: f.level, handlers: make([]slog.Handler, len(f.handlers))}
	for i, h := range f.handlers {
		out.handlers[i] = h.WithGroup(name)
	}
	return out
}

// atLeast passes on only the lines at or above a level, whatever the level set for the
// program's own lines.
type atLeast struct {
	slog.Handler
	level slog.Level
}

func (h atLeast) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.level && h.Handler.Enabled(ctx, l)
}

func (h atLeast) WithAttrs(attrs []slog.Attr) slog.Handler {
	return atLeast{h.Handler.WithAttrs(attrs), h.level}
}

func (h atLeast) WithGroup(name string) slog.Handler {
	return atLeast{h.Handler.WithGroup(name), h.level}
}
