// Package telemetry reads what clusters observed about apps: the logs, request metrics
// and traces their collectors wrote to ClickHouse, in the OpenTelemetry Collector's
// standard tables. The platform has no connection to that ClickHouse. Every query is
// handed to a Runner, which carries it to the cluster's agent and brings the answer back.
package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Runner runs one query in a cluster's telemetry database and returns ClickHouse's answer
// in its JSONCompact format. Values travel as params, named in the SQL as {name:Type}.
type Runner func(ctx context.Context, sql string, params map[string]string) ([]byte, error)

// Window is the time a query covers and the width of each point in its series.
type Window struct {
	From, To time.Time
	Step     time.Duration
}

// Scope limits a query to some apps: an environment's, or one of them. Rows carry their
// app's ID as the service name, and nothing else says whose they are.
type Scope struct {
	Apps []uuid.UUID
}

// arrayParam writes strings as a ClickHouse array literal. It is only for values known
// to be plain: IDs and level names.
func arrayParam(values []string) string {
	return "['" + strings.Join(values, "','") + "']"
}

// stringParam escapes a value for a String parameter, which ClickHouse reads with
// backslash escapes.
func stringParam(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`).Replace(s)
}

func (sc Scope) apps() string {
	ids := make([]string, len(sc.Apps))
	for i, id := range sc.Apps {
		ids[i] = id.String()
	}
	return arrayParam(ids)
}

// answer is what ClickHouse returns in JSONCompact: rows of values in column order.
// 64-bit integers arrive quoted.
type answer struct {
	Data [][]json.RawMessage `json:"data"`
}

func parse(raw []byte) (answer, error) {
	var a answer
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, fmt.Errorf("reading ClickHouse's answer: %w", err)
	}
	return a, nil
}

func text(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return string(v)
}

func integer(v json.RawMessage) uint64 {
	n, _ := strconv.ParseUint(strings.Trim(string(v), `"`), 10, 64)
	return n
}

func integers(v json.RawMessage) []uint64 {
	var items []json.RawMessage
	_ = json.Unmarshal(v, &items)
	out := make([]uint64, len(items))
	for i, item := range items {
		out[i] = integer(item)
	}
	return out
}

func floats(v json.RawMessage) []float64 {
	var out []float64
	_ = json.Unmarshal(v, &out)
	return out
}

// RedStats is requests, errors and duration over a time: a whole window, or one point of it.
type RedStats struct {
	Requests uint64   `json:"requests"`
	Errors   uint64   `json:"errors"`
	P50      *float64 `json:"p50"` // Seconds. Nil without requests.
	P95      *float64 `json:"p95"`
	P99      *float64 `json:"p99"`
	hist     histogram
}

type RedPoint struct {
	T time.Time `json:"t"`
	RedStats
}

// RedSeries is one group's totals over the window and its points in time order.
type RedSeries struct {
	Key string `json:"key"`
	RedStats
	Points []RedPoint `json:"points"`
}

// histogram is an explicit-bucket histogram: buckets[i] counts values up to bounds[i],
// and the last bucket counts everything above the last bound.
type histogram struct {
	bounds  []float64
	buckets []uint64
}

// add merges another histogram in. Histograms with other bounds can't be merged; the one
// with more values is kept, which only matters across a change of bucket settings.
func (h *histogram) add(bounds []float64, buckets []uint64) {
	if len(buckets) != len(bounds)+1 {
		return
	}
	if h.buckets == nil {
		h.bounds, h.buckets = slices.Clone(bounds), slices.Clone(buckets)
		return
	}
	if slices.Equal(h.bounds, bounds) {
		for i, n := range buckets {
			h.buckets[i] += n
		}
		return
	}
	if total(buckets) > total(h.buckets) {
		h.bounds, h.buckets = slices.Clone(bounds), slices.Clone(buckets)
	}
}

func total(buckets []uint64) (n uint64) {
	for _, b := range buckets {
		n += b
	}
	return n
}

// quantile estimates the value below which a share q of requests fall, assuming values
// spread evenly inside a bucket. Above the last bound it answers that bound.
func (h histogram) quantile(q float64) *float64 {
	n := total(h.buckets)
	if n == 0 {
		return nil
	}
	rank := q * float64(n)
	var seen float64
	for i, count := range h.buckets {
		if count == 0 {
			continue
		}
		if seen+float64(count) >= rank {
			if i >= len(h.bounds) {
				v := h.bounds[len(h.bounds)-1]
				return &v
			}
			low := 0.0
			if i > 0 {
				low = h.bounds[i-1]
			}
			v := low + (h.bounds[i]-low)*(rank-seen)/float64(count)
			return &v
		}
		seen += float64(count)
	}
	v := h.bounds[len(h.bounds)-1]
	return &v
}

func (r *RedStats) finish() {
	r.P50, r.P95, r.P99 = r.hist.quantile(0.5), r.hist.quantile(0.95), r.hist.quantile(0.99)
}

// Groupings of request metrics. Each is a ClickHouse expression that names a row's group.
const (
	ByApp   = "ServiceName"
	ByRoute = "if(Attributes['http.route'] != '', concat(Attributes['http.request.method'], ' ', Attributes['http.route']), " +
		"if(Attributes['http.request.method'] != '', Attributes['http.request.method'], Attributes['rpc.method']))"
	ByStatus = "if(Attributes['http.response.status_code'] != '', Attributes['http.response.status_code'], " +
		"if(Attributes['rpc.response.status_code'] != '', Attributes['rpc.response.status_code'], 'none'))"
	Together = "''"
)

// served are the histograms of requests an app answered, as opposed to calls it made.
const served = "MetricName IN ('http.server.request.duration', 'rpc.server.call.duration', 'rpc.server.duration')"

// failed says whether a row's requests count as errors: a 5xx answer over HTTP, or an
// error the instrumentation named, or an RPC status other than OK.
const failed = "if(Attributes['http.response.status_code'] != '', toUInt16OrZero(Attributes['http.response.status_code']) >= 500, " +
	"Attributes['error.type'] != '' OR Attributes['rpc.response.status_code'] NOT IN ('', '0', 'OK') OR Attributes['rpc.grpc.status_code'] NOT IN ('', '0'))"

// RedBy reads the requests apps served in a window, grouped by one of the groupings
// above. Groups come back busiest first; every group's points cover the same steps.
// Only delta histograms are read: cumulative ones can't be summed over a window, and the
// collector turns everything into deltas before writing.
func RedBy(ctx context.Context, run Runner, sc Scope, w Window, grouping string) ([]RedSeries, error) {
	return RedFiltered(ctx, run, sc, w, grouping, RequestFilter{})
}

// RequestFilter narrows request metrics to some requests. Empty fields match any.
type RequestFilter struct {
	Route  string `json:"route"`  // The route template, such as /orders/*
	Method string `json:"method"` // GET, POST and so on
	Status string `json:"status"` // An exact code such as 503, or a class such as 5xx
}

// statusCode is a row's response code, over HTTP or RPC.
const statusCode = "if(Attributes['http.response.status_code'] != '', Attributes['http.response.status_code'], Attributes['rpc.response.status_code'])"

// clause adds the filter's conditions to a query, its values as params.
func (f RequestFilter) clause(params map[string]string) string {
	var out strings.Builder
	if f.Route != "" {
		params["route"] = stringParam(f.Route)
		out.WriteString(" AND Attributes['http.route'] = {route:String}")
	}
	if f.Method != "" {
		params["method"] = strings.ToUpper(f.Method)
		out.WriteString(" AND Attributes['http.request.method'] = {method:String}")
	}
	if f.Status != "" {
		if class, ok := strings.CutSuffix(strings.ToLower(f.Status), "xx"); ok {
			params["status_class"] = class
			out.WriteString(" AND intDiv(toUInt16OrZero(" + statusCode + "), 100) = {status_class:UInt16}")
		} else {
			params["status"] = f.Status
			out.WriteString(" AND " + statusCode + " = {status:String}")
		}
	}
	return out.String()
}

var (
	statusFilter = regexp.MustCompile(`^[1-5]([0-9]{2}|xx)$`)
	methodFilter = regexp.MustCompile(`^[A-Za-z]{1,12}$`)
)

// Validate checks a filter someone wrote.
func (f RequestFilter) Validate() error {
	if len(f.Route) > 300 || strings.ContainsAny(f.Route, "\n\r\t") {
		return fmt.Errorf("a route is at most 300 characters on one line")
	}
	if f.Method != "" && !methodFilter.MatchString(f.Method) {
		return fmt.Errorf("a method is a word such as GET or POST")
	}
	if f.Status != "" && !statusFilter.MatchString(strings.ToLower(f.Status)) {
		return fmt.Errorf("a status is a code such as 503, or a class such as 5xx")
	}
	return nil
}

// RedFiltered is RedBy for only the requests a filter matches.
func RedFiltered(ctx context.Context, run Runner, sc Scope, w Window, grouping string, f RequestFilter) ([]RedSeries, error) {
	if len(sc.Apps) == 0 {
		return nil, nil
	}
	params := map[string]string{
		"apps": sc.apps(), "step": strconv.Itoa(int(w.Step.Seconds())),
		"from": strconv.FormatInt(w.From.Unix(), 10), "to": strconv.FormatInt(w.To.Unix(), 10),
	}
	filter := f.clause(params)
	q := `SELECT ` + grouping + ` AS g, toUnixTimestamp(toStartOfInterval(TimeUnix, toIntervalSecond({step:UInt32}))) AS t, ExplicitBounds AS bounds,
  sum(Count) AS requests, sumIf(Count, ` + failed + `) AS errors, sumForEach(BucketCounts) AS b
FROM otel_metrics_histogram
WHERE ServiceName IN {apps:Array(String)} AND ` + served + `
  AND TimeUnix >= toDateTime({from:UInt32}) AND TimeUnix < toDateTime({to:UInt32})
  AND AggregationTemporality = 1 AND length(BucketCounts) = length(ExplicitBounds) + 1` + filter + `
GROUP BY g, t, bounds ORDER BY t`
	raw, err := run(ctx, q, params)
	if err != nil {
		return nil, err
	}
	a, err := parse(raw)
	if err != nil {
		return nil, err
	}
	groups := map[string]*RedSeries{}
	points := map[string]map[int64]*RedPoint{}
	for _, row := range a.Data {
		if len(row) != 6 {
			return nil, fmt.Errorf("a row of %d columns, want 6", len(row))
		}
		key, t := text(row[0]), int64(integer(row[1]))
		bounds, requests, errors, buckets := floats(row[2]), integer(row[3]), integer(row[4]), integers(row[5])
		g := groups[key]
		if g == nil {
			g = &RedSeries{Key: key}
			groups[key], points[key] = g, map[int64]*RedPoint{}
		}
		g.Requests, g.Errors = g.Requests+requests, g.Errors+errors
		g.hist.add(bounds, buckets)
		p := points[key][t]
		if p == nil {
			p = &RedPoint{T: time.Unix(t, 0).UTC()}
			points[key][t] = p
		}
		p.Requests, p.Errors = p.Requests+requests, p.Errors+errors
		p.hist.add(bounds, buckets)
	}
	out := make([]RedSeries, 0, len(groups))
	for key, g := range groups {
		g.finish()
		// A step without requests is a point at zero, so a chart shows the gap as quiet
		// rather than joining the points on either side of it.
		for t := w.From.Truncate(w.Step); t.Before(w.To); t = t.Add(w.Step) {
			p := points[key][t.Unix()]
			if p == nil {
				p = &RedPoint{T: t.UTC()}
			}
			p.finish()
			g.Points = append(g.Points, *p)
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// LogFilter narrows a log search. Empty fields don't filter.
type LogFilter struct {
	Instance string
	Levels   []string // Known level names only; the caller checks them
	Text     string   // Case-insensitive, anywhere in the line
	TraceID  string   // 32 hex digits; the caller checks it
	Fields   []FieldFilter
	Before   string // A line's Cursor: only lines older than it
	After    string // A line's Cursor: only lines newer than it, oldest first
	Limit    int
}

// FieldFilter matches lines by one of their own fields: a JSON line's property, nested
// with dots (http.status), or a key=value pair of a logfmt line.
type FieldFilter struct {
	Key   string
	Value string
	Not   bool // Lines whose field is anything else, or missing
}

// MaxFields is how many field filters one search may have; MaxFieldDepth how deep a dotted
// key may reach into a JSON line.
const (
	MaxFields     = 8
	MaxFieldDepth = 4
)

// fieldName is a property name aduana filters by. Keys are passed as parameters, so this
// only keeps them readable, not safe.
var fieldName = regexp.MustCompile(`^[A-Za-z0-9_@$\-]+(\.[A-Za-z0-9_@$\-]+)*$`)

// ValidField says whether a key can be filtered by.
func ValidField(key string) bool {
	return len(key) <= 128 && fieldName.MatchString(key) && strings.Count(key, ".") < MaxFieldDepth
}

// fieldClause is the condition for one field filter, with its parameters named after i.
// A JSON line is read by path; any other line by a key=value pair, for logfmt.
func fieldClause(i int, f FieldFilter, params map[string]string) string {
	parts := strings.Split(f.Key, ".")
	path := make([]string, len(parts))
	for j, part := range parts {
		name := fmt.Sprintf("f%dk%d", i, j)
		params[name] = stringParam(part)
		path[j] = "{" + name + ":String}"
	}
	quoted, _ := json.Marshal(f.Value)
	params[fmt.Sprintf("f%dv", i)] = stringParam(f.Value)
	params[fmt.Sprintf("f%dq", i)] = stringParam(string(quoted))
	params[fmt.Sprintf("f%dr", i)] = stringParam(`(^|\s)` + regexp.QuoteMeta(f.Key) + `="?` + regexp.QuoteMeta(f.Value) + `"?(\s|$)`)
	match := fmt.Sprintf("(if(isValidJSON(Body), JSONExtractRaw(Body, %s) IN ({f%dv:String}, {f%dq:String}), match(Body, {f%dr:String})))",
		strings.Join(path, ", "), i, i, i)
	if f.Not {
		return "NOT " + match
	}
	return match
}

// traceFieldClause is the condition for one filter on a request: a few keys name what the
// trace list shows, and any other is an attribute of the request's span.
func traceFieldClause(i int, f FieldFilter, params map[string]string) string {
	value := f.Value
	var col string
	switch f.Key {
	case "method":
		col, value = "upper(SpanAttributes['http.request.method'])", strings.ToUpper(value)
	case "route":
		col = "route"
	case "status":
		col = "SpanAttributes['http.response.status_code']"
	case "instance":
		col = "ResourceAttributes['k8s.pod.name']"
	case "trace":
		col, value = "lower(TraceId)", strings.ToLower(value)
	default:
		key := fmt.Sprintf("t%dk", i)
		params[key] = stringParam(f.Key)
		col = "SpanAttributes[{" + key + ":String}]"
	}
	params[fmt.Sprintf("t%dv", i)] = stringParam(value)
	op := "="
	if f.Not {
		op = "!="
	}
	return fmt.Sprintf("%s %s {t%dv:String}", col, op, i)
}

type LogLine struct {
	Time     time.Time `json:"time"`
	Cursor   string    `json:"cursor"` // Passed back as Before to read on
	App      string    `json:"appId"`
	Instance string    `json:"instance"`
	Severity string    `json:"severity"`
	Body     string    `json:"body"`
	TraceID  string    `json:"traceId,omitempty"`
	SpanID   string    `json:"spanId,omitempty"`
}

// A line the collector found no level in is stored with none.
const (
	severity = "if(SeverityText = '', 'unknown', SeverityText)"
	instance = "ResourceAttributes['k8s.pod.name']"
	maxBody  = 16 << 10
)

// where is the part every log query shares: whose lines, and when.
func logWhere(sc Scope, w Window, f LogFilter, withLevels bool) (string, map[string]string) {
	clauses := []string{
		"ServiceName IN {apps:Array(String)}",
		"Timestamp >= fromUnixTimestamp64Nano({from:Int64})", "Timestamp < fromUnixTimestamp64Nano({to:Int64})",
	}
	params := map[string]string{
		"apps": sc.apps(), "from": strconv.FormatInt(w.From.UnixNano(), 10), "to": strconv.FormatInt(w.To.UnixNano(), 10),
	}
	if f.Instance != "" {
		clauses, params["instance"] = append(clauses, instance+" = {instance:String}"), stringParam(f.Instance)
	}
	if withLevels && len(f.Levels) > 0 {
		clauses, params["levels"] = append(clauses, severity+" IN {levels:Array(String)}"), arrayParam(f.Levels)
	}
	if f.Text != "" {
		clauses, params["text"] = append(clauses, "positionCaseInsensitiveUTF8(Body, {text:String}) > 0"), stringParam(f.Text)
	}
	if f.TraceID != "" {
		clauses, params["trace"] = append(clauses, "TraceId = {trace:String}"), f.TraceID
	}
	for i, ff := range f.Fields {
		clauses = append(clauses, fieldClause(i, ff, params))
	}
	return strings.Join(clauses, " AND "), params
}

// ErrBadCursor is a Before that isn't a line's cursor.
var ErrBadCursor = fmt.Errorf("bad cursor")

// Logs returns the newest lines that match, newest first, and whether older ones remain.
// With After it returns the lines newer than it instead, oldest first, and whether more
// newer ones remain.
func Logs(ctx context.Context, run Runner, sc Scope, w Window, f LogFilter) ([]LogLine, bool, error) {
	lines := []LogLine{}
	if len(sc.Apps) == 0 {
		return lines, false, nil
	}
	where, params := logWhere(sc, w, f, true)
	order := "DESC"
	for name, cursor := range map[string]string{"before": f.Before, "after": f.After} {
		if cursor == "" {
			continue
		}
		if _, err := strconv.ParseInt(cursor, 10, 64); err != nil {
			return nil, false, ErrBadCursor
		}
		op := "<"
		if name == "after" {
			op, order = ">", "ASC"
		}
		where += " AND Timestamp " + op + " fromUnixTimestamp64Nano({" + name + ":Int64})"
		params[name] = cursor
	}
	limit := f.Limit
	if limit < 1 || limit > 1000 {
		limit = 200
	}
	q := fmt.Sprintf("SELECT toUnixTimestamp64Nano(Timestamp), ServiceName, %s, %s, substring(Body, 1, %d), TraceId, SpanId FROM otel_logs WHERE %s ORDER BY Timestamp %s LIMIT %d",
		instance, severity, maxBody, where, order, limit+1)
	raw, err := run(ctx, q, params)
	if err != nil {
		return nil, false, err
	}
	a, err := parse(raw)
	if err != nil {
		return nil, false, err
	}
	for _, row := range a.Data {
		if len(row) != 7 {
			return nil, false, fmt.Errorf("a row of %d columns, want 7", len(row))
		}
		ns := int64(integer(row[0]))
		lines = append(lines, LogLine{
			Time: time.Unix(0, ns).UTC(), Cursor: strconv.FormatInt(ns, 10), App: text(row[1]), Instance: text(row[2]),
			Severity: text(row[3]), Body: text(row[4]), TraceID: text(row[5]), SpanID: text(row[6]),
		})
	}
	if len(lines) > limit {
		return lines[:limit], true, nil
	}
	return lines, false, nil
}

// LogFacets is what a search could be narrowed to: how many matching lines each level
// has, whatever levels the filter picks, and the instances with lines in the window.
type LogFacets struct {
	Levels    map[string]uint64
	Instances []string
	Fields    []string // The top-level properties of matching JSON lines, most common first
}

// Facets reads both in one query, since each query is a round trip through the agent.
func Facets(ctx context.Context, run Runner, sc Scope, w Window, f LogFilter) (LogFacets, error) {
	out := LogFacets{Levels: map[string]uint64{}, Instances: []string{}, Fields: []string{}}
	if len(sc.Apps) == 0 {
		return out, nil
	}
	where, _ := logWhere(sc, w, f, false)
	withLevels, params := logWhere(sc, w, f, true) // Its parameters are a superset of the others'.
	everyone := f
	everyone.Instance, everyone.Text, everyone.TraceID, everyone.Fields = "", "", "", nil
	all, _ := logWhere(sc, w, everyone, false)
	q := "SELECT 'level', " + severity + " AS k, count() FROM otel_logs WHERE " + where + " GROUP BY k" +
		" UNION ALL SELECT * FROM (SELECT 'instance', " + instance + " AS k, count() FROM otel_logs WHERE " + all + " AND k != '' GROUP BY k ORDER BY k LIMIT 200)" +
		" UNION ALL SELECT * FROM (SELECT 'field', k, count() AS n FROM (SELECT Body FROM otel_logs WHERE " + withLevels +
		" AND isValidJSON(Body) ORDER BY Timestamp DESC LIMIT 2000) ARRAY JOIN JSONExtractKeys(Body) AS k GROUP BY k ORDER BY n DESC, k LIMIT 60)"
	raw, err := run(ctx, q, params)
	if err != nil {
		return out, err
	}
	a, err := parse(raw)
	if err != nil {
		return out, err
	}
	for _, row := range a.Data {
		if len(row) != 3 {
			return out, fmt.Errorf("a row of %d columns, want 3", len(row))
		}
		switch text(row[0]) {
		case "level":
			out.Levels[text(row[1])] = integer(row[2])
		case "instance":
			out.Instances = append(out.Instances, text(row[1]))
		case "field":
			out.Fields = append(out.Fields, text(row[1]))
		}
	}
	sort.Strings(out.Instances)
	return out, nil
}

// UsagePoint is one step of what a scope's instances use. Fields are nil in a step with no
// reading of that metric. Totals add up every instance; the mean and the busiest one are
// per instance, to hold against what each is given.
type UsagePoint struct {
	T           time.Time `json:"t"`
	CPUTotal    *float64  `json:"cpuTotal"` // Millicores
	CPUAvg      *float64  `json:"cpuAvg"`
	CPUMax      *float64  `json:"cpuMax"`
	MemoryTotal *float64  `json:"memoryTotal"` // Bytes
	MemoryAvg   *float64  `json:"memoryAvg"`
	MemoryMax   *float64  `json:"memoryMax"`
	NetworkIn   *float64  `json:"networkIn"` // Bytes per second, over every instance
	NetworkOut  *float64  `json:"networkOut"`
}

// UsageMetrics are the names the collector stores usage under: CPU and memory as gauges per
// container, network as the bytes since the reading before, per pod and direction.
type UsageMetrics struct {
	CPU, Memory, Network string
}

// Usage reads what the scope's instances use over a window, one point per step that has
// readings, in time order. Every instance is read once a minute, so totals are added up
// minute by minute and a step shows its minutes' mean: an instance that ran for half a step
// counts for half, and a rollout doesn't count its old and new instances both in full.
func Usage(ctx context.Context, run Runner, sc Scope, w Window, m UsageMetrics) ([]UsagePoint, error) {
	out := []UsagePoint{}
	if len(sc.Apps) == 0 {
		return out, nil
	}
	const step = `toUnixTimestamp(toStartOfInterval(minute, toIntervalSecond({step:UInt32})))`
	const window = `TimeUnix >= fromUnixTimestamp64Nano({from:Int64}) AND TimeUnix < fromUnixTimestamp64Nano({to:Int64})`
	q := `SELECT * FROM (
  SELECT ` + step + ` AS t, metric, sum(added) / sum(readings) AS mean, max(peak) AS busiest, avg(used) AS total
  FROM (
    SELECT minute, metric, sum(podAdded) AS added, sum(podReadings) AS readings, max(podPeak) AS peak, sum(podAdded / podReadings) AS used
    FROM (
      SELECT toStartOfMinute(TimeUnix) AS minute, toString(MetricName) AS metric, sum(Value) AS podAdded, count() AS podReadings, max(Value) AS podPeak
      FROM otel_metrics_gauge
      WHERE ServiceName IN {apps:Array(String)} AND MetricName IN ({cpu:String}, {memory:String}) AND ` + window + `
      GROUP BY minute, metric, ServiceName, ResourceAttributes['k8s.pod.name']
    ) GROUP BY minute, metric
  ) GROUP BY t, metric
  UNION ALL
  SELECT ` + step + ` AS t, direction AS metric, toFloat64(0) AS mean, toFloat64(0) AS busiest, avg(moved) / 60 AS total
  FROM (
    SELECT toStartOfMinute(TimeUnix) AS minute, Attributes['direction'] AS direction, sum(Value) AS moved
    FROM otel_metrics_sum
    WHERE ServiceName IN {apps:Array(String)} AND MetricName = {network:String} AND ` + window + `
    GROUP BY minute, direction
  ) GROUP BY t, direction
) ORDER BY t`
	raw, err := run(ctx, q, map[string]string{
		"apps": sc.apps(), "step": strconv.Itoa(int(w.Step.Seconds())), "cpu": m.CPU, "memory": m.Memory, "network": m.Network,
		"from": strconv.FormatInt(w.From.UnixNano(), 10), "to": strconv.FormatInt(w.To.UnixNano(), 10),
	})
	if err != nil {
		return nil, err
	}
	a, err := parse(raw)
	if err != nil {
		return nil, err
	}
	for _, row := range a.Data {
		if len(row) != 5 {
			return nil, fmt.Errorf("a row of %d columns, want 5", len(row))
		}
		t := time.Unix(int64(integer(row[0])), 0).UTC()
		if len(out) == 0 || !out[len(out)-1].T.Equal(t) {
			out = append(out, UsagePoint{T: t})
		}
		p := &out[len(out)-1]
		avg, peak, total := number(row[2]), number(row[3]), number(row[4])
		switch text(row[1]) {
		case m.CPU:
			avg, peak, total = avg*1000, peak*1000, total*1000 // Cores to millicores
			p.CPUAvg, p.CPUMax, p.CPUTotal = &avg, &peak, &total
		case m.Memory:
			p.MemoryAvg, p.MemoryMax, p.MemoryTotal = &avg, &peak, &total
		case "receive":
			p.NetworkIn = &total
		case "transmit":
			p.NetworkOut = &total
		}
	}
	return out, nil
}

func number(v json.RawMessage) float64 {
	f, _ := strconv.ParseFloat(strings.Trim(string(v), `"`), 64)
	return f
}

// LogShape is how an app's recent lines are written: how many were looked at, how many
// are a JSON object, and how many of those carry a level the collector recognised.
type LogShape struct {
	Lines, JSON, JSONLevel uint64
}

// logShapeSample is how many of each app's newest lines LogShape reads, so a busy app
// costs no more than a quiet one.
const logShapeSample = 1000

// LogShapes reads the shape of each app's newest lines since a time, by app ID. Apps that
// wrote nothing are left out.
func LogShapes(ctx context.Context, run Runner, sc Scope, since time.Time) (map[string]LogShape, error) {
	out := map[string]LogShape{}
	if len(sc.Apps) == 0 {
		return out, nil
	}
	q := fmt.Sprintf(`SELECT ServiceName, count(), countIf(j), countIf(j AND SeverityText != '') FROM (
  SELECT ServiceName, SeverityText, isValidJSON(Body) AND startsWith(trimLeft(Body), '{') AS j FROM otel_logs
  WHERE ServiceName IN {apps:Array(String)} AND Timestamp >= fromUnixTimestamp64Nano({from:Int64})
  ORDER BY Timestamp DESC LIMIT %d BY ServiceName)
GROUP BY ServiceName`, logShapeSample)
	raw, err := run(ctx, q, map[string]string{"apps": sc.apps(), "from": strconv.FormatInt(since.UnixNano(), 10)})
	if err != nil {
		return nil, err
	}
	a, err := parse(raw)
	if err != nil {
		return nil, err
	}
	for _, row := range a.Data {
		if len(row) != 4 {
			return nil, fmt.Errorf("a row of %d columns, want 4", len(row))
		}
		out[text(row[0])] = LogShape{Lines: integer(row[1]), JSON: integer(row[2]), JSONLevel: integer(row[3])}
	}
	return out, nil
}

// Latest is when the newest row of any signal was written, or the zero time when the
// database holds nothing yet. A table that doesn't exist yet counts as empty.
func Latest(ctx context.Context, run Runner) (time.Time, error) {
	raw, err := run(ctx, `SELECT max(t) FROM (
  SELECT toUnixTimestamp(max(Timestamp)) AS t FROM otel_logs WHERE Timestamp > now() - INTERVAL 1 DAY
  UNION ALL SELECT toUnixTimestamp(max(TimeUnix)) FROM otel_metrics_histogram WHERE TimeUnix > now() - INTERVAL 1 DAY
  UNION ALL SELECT toUnixTimestamp(max(Timestamp)) FROM otel_traces WHERE Timestamp > now() - INTERVAL 1 DAY)`, nil)
	if err != nil {
		return time.Time{}, err
	}
	a, err := parse(raw)
	if err != nil || len(a.Data) == 0 || len(a.Data[0]) == 0 {
		return time.Time{}, err
	}
	if t := int64(integer(a.Data[0][0])); t > 0 {
		return time.Unix(t, 0).UTC(), nil
	}
	return time.Time{}, nil
}

// The collector writes span kinds and statuses as words.
const (
	serverSpan = "SpanKind = 'Server'"
	failedSpan = "(StatusCode = 'Error' OR toUInt16OrZero(SpanAttributes['http.response.status_code']) >= 500)"
)

// TraceFilter narrows the list of traces. Empty fields don't filter.
type TraceFilter struct {
	Text        string        // Case-insensitive, in the request's name or route
	ErrorsOnly  bool          // Only requests that failed
	OKOnly      bool          // Only requests that didn't fail
	Fields      []FieldFilter // By method, route, status, instance, trace, or an attribute of the request
	MinDuration time.Duration // Only requests at least this slow
	Sort        string        // One of TraceSorts; newest when empty
	Before      string        // The Next of the page before: only traces past it in the sort order
	Limit       int
}

// TraceSorts are the orders the list of traces can be read in.
var TraceSorts = map[string]bool{"newest": true, "oldest": true, "slowest": true, "fastest": true}

// tracePage is the condition for the traces past a page token, in the sort's order, and
// the ORDER BY of the sort. A token is a trace's start in Unix nanoseconds; sorted by
// duration, it is its duration and its start, both in nanoseconds: 1500000.1700000000000000000.
func tracePage(sort, token string, params map[string]string) (cond, order string, err error) {
	switch sort {
	case "slowest", "fastest":
		order = "Duration DESC, Timestamp DESC"
		op := "<"
		if sort == "fastest" {
			order, op = "Duration ASC, Timestamp ASC", ">"
		}
		if token == "" {
			return "", order, nil
		}
		d, ts, ok := strings.Cut(token, ".")
		if _, err := strconv.ParseUint(d, 10, 64); !ok || err != nil {
			return "", "", ErrBadCursor
		}
		if _, err := strconv.ParseInt(ts, 10, 64); err != nil {
			return "", "", ErrBadCursor
		}
		params["pageDuration"], params["pageTime"] = d, ts
		return "(Duration, toUnixTimestamp64Nano(Timestamp)) " + op + " ({pageDuration:UInt64}, {pageTime:Int64})", order, nil
	case "oldest":
		if token == "" {
			return "", "Timestamp ASC", nil
		}
		if _, err := strconv.ParseInt(token, 10, 64); err != nil {
			return "", "", ErrBadCursor
		}
		params["pageTime"] = token
		return "Timestamp > fromUnixTimestamp64Nano({pageTime:Int64})", "Timestamp ASC", nil
	}
	return "", "Timestamp DESC", nil
}

// TraceSummary is one request an app served: where its trace entered the environment.
type TraceSummary struct {
	TraceID  string    `json:"traceId"`
	Time     time.Time `json:"time"`
	Cursor   string    `json:"cursor"`
	App      string    `json:"appId"`
	Instance string    `json:"instance"`
	Name     string    `json:"name"`
	Method   string    `json:"method"`
	Route    string    `json:"route"`
	Status   string    `json:"status"`
	Error    bool      `json:"error"`
	Duration float64   `json:"durationMs"`
	nanos    uint64    // Duration as stored, which page tokens carry
}

// Traces lists the requests the scope's apps served, in f.Sort's order (newest first by
// default): for each trace, the first server span of it that the scope holds. A trace that
// came in through an app of another environment starts, here, where it reached this one.
// next is the token that reads the page after this one, or empty when this is the last.
func Traces(ctx context.Context, run Runner, sc Scope, w Window, f TraceFilter) (traces []TraceSummary, next string, err error) {
	out := []TraceSummary{}
	if len(sc.Apps) == 0 {
		return out, "", nil
	}
	clauses := []string{
		"ServiceName IN {apps:Array(String)}", serverSpan,
		"Timestamp >= fromUnixTimestamp64Nano({from:Int64})", "Timestamp < fromUnixTimestamp64Nano({to:Int64})",
	}
	params := map[string]string{"apps": sc.apps(), "from": strconv.FormatInt(w.From.UnixNano(), 10), "to": strconv.FormatInt(w.To.UnixNano(), 10)}
	// What the outer filters see is the trace's first span, so they run after LIMIT BY.
	var outer []string
	if f.Sort == "" || f.Sort == "newest" {
		// Spans after the page's start can't change which span a trace starts with.
		if f.Before != "" {
			if _, err := strconv.ParseInt(f.Before, 10, 64); err != nil {
				return nil, "", ErrBadCursor
			}
			clauses, params["before"] = append(clauses, "Timestamp < fromUnixTimestamp64Nano({before:Int64})"), f.Before
		}
	}
	page, order, err := tracePage(f.Sort, f.Before, params)
	if err != nil {
		return nil, "", err
	}
	if page != "" {
		outer = append(outer, page)
	}
	if f.Text != "" {
		outer, params["text"] = append(outer, "(positionCaseInsensitiveUTF8(SpanName, {text:String}) > 0 OR positionCaseInsensitiveUTF8(route, {text:String}) > 0)"), stringParam(f.Text)
	}
	if f.ErrorsOnly {
		outer = append(outer, "failed")
	}
	if f.OKOnly {
		outer = append(outer, "NOT failed")
	}
	for i, ff := range f.Fields {
		outer = append(outer, traceFieldClause(i, ff, params))
	}
	if f.MinDuration > 0 {
		outer, params["min"] = append(outer, "Duration >= {min:UInt64}"), strconv.FormatInt(int64(f.MinDuration), 10)
	}
	limit := f.Limit
	if limit < 1 || limit > 500 {
		limit = 100
	}
	where := ""
	if len(outer) > 0 {
		where = " WHERE " + strings.Join(outer, " AND ")
	}
	q := `SELECT TraceId, toUnixTimestamp64Nano(Timestamp), ServiceName, ResourceAttributes['k8s.pod.name'], SpanName,
  SpanAttributes['http.request.method'], route, SpanAttributes['http.response.status_code'], failed, Duration
FROM (
  SELECT TraceId, Timestamp, ServiceName, ResourceAttributes, SpanName, SpanAttributes, Duration,
    if(SpanAttributes['http.route'] != '', SpanAttributes['http.route'], SpanAttributes['url.path']) AS route,
    ` + failedSpan + ` AS failed
  FROM otel_traces WHERE ` + strings.Join(clauses, " AND ") + `
  ORDER BY Timestamp ASC LIMIT 1 BY TraceId
)` + where + fmt.Sprintf(" ORDER BY %s LIMIT %d", order, limit+1)
	raw, err := run(ctx, q, params)
	if err != nil {
		return nil, "", err
	}
	a, err := parse(raw)
	if err != nil {
		return nil, "", err
	}
	for _, row := range a.Data {
		if len(row) != 10 {
			return nil, "", fmt.Errorf("a row of %d columns, want 10", len(row))
		}
		ns := int64(integer(row[1]))
		out = append(out, TraceSummary{
			TraceID: text(row[0]), Time: time.Unix(0, ns).UTC(), Cursor: strconv.FormatInt(ns, 10), App: text(row[2]), Instance: text(row[3]),
			Name: text(row[4]), Method: text(row[5]), Route: text(row[6]), Status: text(row[7]), Error: integer(row[8]) == 1,
			Duration: float64(integer(row[9])) / 1e6, nanos: integer(row[9]),
		})
	}
	if len(out) <= limit {
		return out, "", nil
	}
	return out[:limit], pageToken(f.Sort, out[limit-1]), nil
}

// pageToken is the token that reads on past a trace, in a sort's order.
func pageToken(sort string, t TraceSummary) string {
	if sort == "slowest" || sort == "fastest" {
		return strconv.FormatUint(t.nanos, 10) + "." + t.Cursor
	}
	return t.Cursor
}

// Span is one step of a trace.
type Span struct {
	SpanID     string            `json:"spanId"`
	ParentID   string            `json:"parentId"`
	App        string            `json:"appId"`
	Instance   string            `json:"instance"`
	Name       string            `json:"name"`
	Kind       string            `json:"kind"` // Server, Client, Internal, Producer or Consumer
	Start      time.Time         `json:"start"`
	StartNs    int64             `json:"startNs"`
	Duration   float64           `json:"durationMs"`
	Status     string            `json:"status"` // Ok, Error or Unset
	Message    string            `json:"message"`
	Error      bool              `json:"error"`
	Attributes map[string]string `json:"attributes"`
}

// MaxSpans is how many spans of one trace are read.
const MaxSpans = 2000

// Trace reads the spans of one trace that the scope's apps recorded, in start order, and
// whether there were more than MaxSpans. Spans of apps outside the scope are left out, so
// a trace that crosses environments shows only this one's part.
func Trace(ctx context.Context, run Runner, sc Scope, w Window, traceID string) ([]Span, bool, error) {
	spans := []Span{}
	if len(sc.Apps) == 0 {
		return spans, false, nil
	}
	q := fmt.Sprintf(`SELECT SpanId, ParentSpanId, ServiceName, ResourceAttributes['k8s.pod.name'], SpanName, SpanKind,
  toUnixTimestamp64Nano(Timestamp), Duration, StatusCode, StatusMessage, %s, toJSONString(SpanAttributes)
FROM otel_traces
WHERE TraceId = {trace:String} AND ServiceName IN {apps:Array(String)}
  AND Timestamp >= fromUnixTimestamp64Nano({from:Int64}) AND Timestamp < fromUnixTimestamp64Nano({to:Int64})
ORDER BY Timestamp ASC LIMIT %d`, failedSpan, MaxSpans+1)
	raw, err := run(ctx, q, map[string]string{
		"trace": traceID, "apps": sc.apps(), "from": strconv.FormatInt(w.From.UnixNano(), 10), "to": strconv.FormatInt(w.To.UnixNano(), 10),
	})
	if err != nil {
		return nil, false, err
	}
	a, err := parse(raw)
	if err != nil {
		return nil, false, err
	}
	for _, row := range a.Data {
		if len(row) != 12 {
			return nil, false, fmt.Errorf("a row of %d columns, want 12", len(row))
		}
		ns := int64(integer(row[6]))
		sp := Span{
			SpanID: text(row[0]), ParentID: text(row[1]), App: text(row[2]), Instance: text(row[3]), Name: text(row[4]), Kind: text(row[5]),
			Start: time.Unix(0, ns).UTC(), StartNs: ns, Duration: float64(integer(row[7])) / 1e6, Status: text(row[8]), Message: text(row[9]),
			Error: integer(row[10]) == 1, Attributes: map[string]string{},
		}
		_ = json.Unmarshal([]byte(text(row[11])), &sp.Attributes)
		spans = append(spans, sp)
	}
	if len(spans) > MaxSpans {
		return spans[:MaxSpans], true, nil
	}
	return spans, false, nil
}
