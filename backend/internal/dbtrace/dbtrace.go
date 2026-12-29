// Package dbtrace measures the backend's Postgres queries.
package dbtrace

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const scope = "aduana/backend/db"

var system = attribute.String("db.system.name", "postgresql")

// Tracer times every query and, inside a trace, gives it a span. A query is named by its
// sqlc name (GetBuild), which is the comment each generated query starts with. Arguments
// are never recorded: they hold what people typed, including secrets on their way to
// being encrypted.
type Tracer struct {
	tracer   trace.Tracer
	duration metric.Float64Histogram
}

func New() *Tracer {
	duration, err := otel.GetMeterProvider().Meter(scope).Float64Histogram("db.client.operation.duration",
		metric.WithUnit("s"), metric.WithDescription("How long Postgres queries take, by query."),
		metric.WithExplicitBucketBoundaries(0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10))
	if err != nil {
		otel.Handle(err)
	}
	return &Tracer{tracer: otel.GetTracerProvider().Tracer(scope), duration: duration}
}

type queryKey struct{}

type query struct {
	name    string
	started time.Time
	span    trace.Span
}

// Name is a query's sqlc name, or what kind of statement it is when it has none.
func Name(sql string) string {
	sql = strings.TrimSpace(sql)
	if rest, ok := strings.CutPrefix(sql, "-- name: "); ok {
		// Only what looks like a name is taken as one: it becomes a metric's attribute, and
		// those must stay a short, fixed list.
		if name, _, _ := strings.Cut(rest, " "); isWord(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") {
			return name
		}
		return "other"
	}
	if word, _, _ := strings.Cut(sql, " "); isWord(strings.ToUpper(word), "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		return strings.ToUpper(word)
	}
	return "other"
}

func isWord(s, letters string) bool {
	return len(s) > 0 && len(s) <= 64 && strings.Trim(s, letters) == ""
}

func (t *Tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	q := &query{name: Name(data.SQL), started: time.Now()}
	// A span only inside a trace, so workers that poll the database make none by themselves.
	if trace.SpanContextFromContext(ctx).IsValid() {
		ctx, q.span = t.tracer.Start(ctx, q.name, trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(system, attribute.String("db.operation.name", q.name)))
	}
	return context.WithValue(ctx, queryKey{}, q)
}

func (t *Tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	q, _ := ctx.Value(queryKey{}).(*query)
	if q == nil {
		return
	}
	attrs := []attribute.KeyValue{system, attribute.String("db.operation.name", q.name)}
	// Finding no row is an answer, and a cancelled request isn't the database's failure.
	if err := data.Err; err != nil && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, context.Canceled) {
		kind := "error"
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			kind = pg.Code // The SQLSTATE, such as 23505 for a unique violation
		}
		attrs = append(attrs, attribute.String("error.type", kind))
		if q.span != nil {
			q.span.SetStatus(codes.Error, kind)
		}
	}
	if q.span != nil {
		q.span.End()
	}
	if t.duration != nil {
		t.duration.Record(ctx, time.Since(q.started).Seconds(), metric.WithAttributes(attrs...))
	}
}

// WatchPool reports how busy a pool is: connections in use and idle, the most it may
// open, and how long callers waited for one.
func WatchPool(pool *pgxpool.Pool, name string) error {
	meter := otel.GetMeterProvider().Meter(scope)
	named := attribute.String("db.client.connection.pool.name", name)
	count, err := meter.Int64ObservableUpDownCounter("db.client.connection.count",
		metric.WithUnit("{connection}"), metric.WithDescription("Postgres connections, by whether they are in use."))
	if err != nil {
		return err
	}
	limit, err := meter.Int64ObservableUpDownCounter("db.client.connection.max",
		metric.WithUnit("{connection}"), metric.WithDescription("The most Postgres connections the pool opens."))
	if err != nil {
		return err
	}
	waits, err := meter.Int64ObservableCounter("db.client.connection.waits",
		metric.WithUnit("{wait}"), metric.WithDescription("Times a caller had to wait because every connection was in use."))
	if err != nil {
		return err
	}
	waited, err := meter.Float64ObservableCounter("db.client.connection.wait_time",
		metric.WithUnit("s"), metric.WithDescription("Time callers spent getting a connection."))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := pool.Stat()
		o.ObserveInt64(count, int64(st.AcquiredConns()), metric.WithAttributes(named, attribute.String("db.client.connection.state", "used")))
		o.ObserveInt64(count, int64(st.IdleConns()), metric.WithAttributes(named, attribute.String("db.client.connection.state", "idle")))
		o.ObserveInt64(limit, int64(st.MaxConns()), metric.WithAttributes(named))
		o.ObserveInt64(waits, st.EmptyAcquireCount(), metric.WithAttributes(named))
		o.ObserveFloat64(waited, st.AcquireDuration().Seconds(), metric.WithAttributes(named))
		return nil
	}, count, limit, waits, waited)
	return err
}
