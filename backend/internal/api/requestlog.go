package api

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// requestInfo is what a request's log line says that only later code knows. It's in the
// context as a pointer, so guard can fill it in for the middleware that logs.
type requestInfo struct {
	user string // The signed-in person's ID, once the session is loaded
}

type requestInfoKey struct{}

func withRequestInfo(ctx context.Context) (context.Context, *requestInfo) {
	info := &requestInfo{}
	return context.WithValue(ctx, requestInfoKey{}, info), info
}

// noteUser records who a request is from, for its log line.
func noteUser(ctx context.Context, id string) {
	if info, _ := ctx.Value(requestInfoKey{}).(*requestInfo); info != nil {
		info.user = id
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("user.id", id))
}

// statusWriter remembers what a handler answered. It passes on streaming (Flush) and
// taking over the connection (Hijack), which event streams and the agents' WebSocket need.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil && w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

// Unwrap lets http.ResponseController reach the server's own writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// logRequest writes one line per request, once it has ended. A stream or an agent's
// connection is logged when it closes, with how long it lasted.
//
// Successful reads are the bulk of the traffic (every open canvas polls), so they are at
// debug level. Changes and refusals are at info, and failures of ours at error. The line
// has the path but never the query string, which can carry a sign-in code.
func logRequest(r *http.Request, w *statusWriter, info *requestInfo, client string, started time.Time) {
	if r.URL.Path == "/healthz" {
		return
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	level := slog.LevelDebug
	switch {
	case status >= 500:
		level = slog.LevelError
	case status >= 400, r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions:
		level = slog.LevelInfo
	}
	ctx := r.Context()
	if !slog.Default().Enabled(ctx, level) {
		return
	}
	attrs := []slog.Attr{
		slog.String("method", r.Method),
		slog.String("route", routeOf(r)),
		slog.String("path", r.URL.Path),
		slog.Int("status", status),
		slog.Float64("duration_s", time.Since(started).Seconds()),
		slog.Int64("bytes", w.bytes),
		slog.String("client", client),
	}
	if info.user != "" {
		attrs = append(attrs, slog.String("user", info.user))
	}
	slog.LogAttrs(ctx, level, "request", attrs...)
}

// routeOf is the route's pattern, such as /api/v1/projects/{projectID}: what requests to
// the same route have in common. It is "" for a path no route matches.
func routeOf(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil {
		return rc.RoutePattern()
	}
	return ""
}
