package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/config"
	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

// testStore is a cluster's ClickHouse: a private database with the tables the collector
// makes, cut down to the columns aduana reads.
type testStore struct {
	t        *testing.T
	base     string // ClickHouse's HTTP interface, without credentials
	user     string
	password string
	database string
}

func newTestStore(t *testing.T) *testStore {
	t.Helper()
	raw := os.Getenv("ADUANA_TEST_CLICKHOUSE_URL")
	if raw == "" {
		t.Skip("ADUANA_TEST_CLICKHOUSE_URL is not set")
	}
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		t.Fatalf("ADUANA_TEST_CLICKHOUSE_URL must look like http://user:password@host:8123: %v", err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	st := &testStore{t: t, base: u.Scheme + "://" + u.Host, user: u.User.Username(), database: "aduana_test_" + hex.EncodeToString(suffix)}
	st.password, _ = u.User.Password()
	st.exec("", "CREATE DATABASE "+st.database)
	t.Cleanup(func() { st.exec("", "DROP DATABASE "+st.database) })
	for _, ddl := range []string{
		`CREATE TABLE otel_logs (Timestamp DateTime64(9), TraceId String, SpanId String, SeverityText LowCardinality(String),
			ServiceName LowCardinality(String), Body String, ResourceAttributes Map(LowCardinality(String), String))
			ENGINE = MergeTree ORDER BY (toStartOfFiveMinutes(Timestamp), ServiceName, Timestamp)`,
		`CREATE TABLE otel_metrics_histogram (ServiceName LowCardinality(String), MetricName LowCardinality(String),
			Attributes Map(LowCardinality(String), String), TimeUnix DateTime, Count UInt64, Sum Float64,
			BucketCounts Array(UInt64), ExplicitBounds Array(Float64), AggregationTemporality Int32)
			ENGINE = MergeTree ORDER BY (ServiceName, MetricName, TimeUnix)`,
		`CREATE TABLE otel_metrics_gauge (ServiceName LowCardinality(String), MetricName LowCardinality(String),
			ResourceAttributes Map(LowCardinality(String), String), TimeUnix DateTime64(9), Value Float64)
			ENGINE = MergeTree ORDER BY (ServiceName, MetricName, toUnixTimestamp64Nano(TimeUnix))`,
		`CREATE TABLE otel_metrics_sum (ServiceName LowCardinality(String), MetricName LowCardinality(String),
			ResourceAttributes Map(LowCardinality(String), String), Attributes Map(LowCardinality(String), String),
			TimeUnix DateTime64(9), Value Float64)
			ENGINE = MergeTree ORDER BY (ServiceName, MetricName, toUnixTimestamp64Nano(TimeUnix))`,
		`CREATE TABLE otel_traces (Timestamp DateTime64(9), TraceId String, SpanId String, ParentSpanId String, SpanName LowCardinality(String),
			SpanKind LowCardinality(String), ServiceName LowCardinality(String), ResourceAttributes Map(LowCardinality(String), String),
			SpanAttributes Map(LowCardinality(String), String), Duration UInt64, StatusCode LowCardinality(String), StatusMessage String)
			ENGINE = MergeTree ORDER BY (ServiceName, SpanName, toDateTime(Timestamp))`,
	} {
		st.exec(st.database, ddl)
	}
	return st
}

// post sends one statement to ClickHouse the way the agent does.
func (st *testStore) post(database, sql string, params map[string]string) (int, []byte) {
	q := url.Values{"default_format": {"JSONCompact"}}
	if database != "" {
		q.Set("database", database)
	}
	for name, value := range params {
		q.Set("param_"+name, value)
	}
	req, err := http.NewRequest("POST", st.base+"/?"+q.Encode(), strings.NewReader(sql))
	if err != nil {
		return 0, []byte(err.Error())
	}
	req.Header.Set("X-ClickHouse-User", st.user)
	req.Header.Set("X-ClickHouse-Key", st.password)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, body
}

func (st *testStore) exec(database, sql string) {
	st.t.Helper()
	if status, body := st.post(database, sql, nil); status != 200 {
		st.t.Fatalf("clickhouse: %d %s\n%s", status, body, sql)
	}
}

// insert adds rows to a table, each a JSON object.
func (st *testStore) insert(table string, rows ...map[string]any) {
	st.t.Helper()
	var b bytes.Buffer
	b.WriteString("INSERT INTO " + table + " FORMAT JSONEachRow\n")
	for _, r := range rows {
		raw, _ := json.Marshal(r)
		b.Write(raw)
		b.WriteByte('\n')
	}
	st.exec(st.database, b.String())
}

// settings is the store as entered on the Clusters page.
func (st *testStore) settings() telemetryRequest {
	t := render.DefaultTelemetry()
	t.Enabled = true
	t.Store = render.TelemetryStore{Address: st.base, Database: st.database, WriteUser: "obs_writer", ReadUser: "obs_reader"}
	return telemetryRequest{Telemetry: t, WritePassword: "w-secret", ReadPassword: "r-secret"}
}

// askedQueries are the queries a fake agent was asked to run.
type askedQueries struct {
	mu   sync.Mutex
	list []*agentv1.TelemetryQueryPayload
}

func (q *askedQueries) all() []*agentv1.TelemetryQueryPayload {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]*agentv1.TelemetryQueryPayload(nil), q.list...)
}

// serveQueries makes the fake agent answer telemetry queries from st, as the real one
// does from its cluster's ClickHouse.
func (a *fakeAgent) serveQueries(st *testStore) *askedQueries {
	asked := &askedQueries{}
	go func() {
		for {
			_, raw, err := a.ws.Read(context.Background())
			if err != nil {
				return
			}
			m := &agentv1.ServerMessage{}
			if proto.Unmarshal(raw, m) != nil || m.GetTelemetryQuery() == nil {
				continue
			}
			q := m.GetTelemetryQuery()
			sum := sha256.Sum256(q.Payload)
			p := &agentv1.TelemetryQueryPayload{}
			res := &agentv1.TelemetryResult{}
			if !ed25519.Verify(a.platform, append([]byte("aduana-query-v1"), sum[:]...), q.Signature) || proto.Unmarshal(q.Payload, p) != nil || p.ClusterId != a.clusterID {
				res.QueryId, res.Error = p.QueryId, "refused"
			} else {
				asked.mu.Lock()
				asked.list = append(asked.list, p)
				asked.mu.Unlock()
				status, body := st.post(st.database, p.Sql, p.Params)
				res.QueryId, res.Ok, res.Body = p.QueryId, status == 200, body
				if status != 200 {
					res.Body, res.Error = nil, fmt.Sprintf("ClickHouse refused the query (%d): %s", status, body)
				}
			}
			out, _ := proto.Marshal(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryResult{TelemetryResult: res}})
			if a.ws.Write(context.Background(), websocket.MessageBinary, out) != nil {
				return
			}
		}
	}()
	return asked
}

// connectAgent enrolls and connects a fake agent for the cluster.
func (e *env) connectAgent(c *cluster) *fakeAgent {
	e.t.Helper()
	a := e.newAgentKeys()
	if r := a.enroll(e.client(), c.Token); r.Status != 200 {
		e.t.Fatalf("enroll: %d %s", r.Status, r.Body)
	}
	if err := a.connect(); err != nil {
		e.t.Fatal(err)
	}
	return a
}

func histogramRow(app string, at time.Time, temporality int, status string, count int, buckets []int) map[string]any {
	return map[string]any{
		"ServiceName": app, "MetricName": "http.server.request.duration", "TimeUnix": at.Unix(), "Count": count, "Sum": 1.5,
		"BucketCounts": buckets, "ExplicitBounds": []float64{0.1, 1}, "AggregationTemporality": temporality,
		"Attributes": map[string]string{"http.request.method": "GET", "http.route": "/orders/*", "http.response.status_code": status},
	}
}

func logRow(app string, at time.Time, level, body string) map[string]any {
	return map[string]any{
		"ServiceName": app, "Timestamp": at.UTC().Format("2006-01-02 15:04:05.000000000"), "SeverityText": level, "Body": body,
		"ResourceAttributes": map[string]string{"k8s.pod.name": "web-abc"},
	}
}

func TestObservabilityIsReadThroughTheClustersAgent(t *testing.T) {
	st := newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	idle := e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	other := e.createProjectEnv(admin, c, "Other")
	var foreign struct{ ID uuid.UUID }
	admin.must(201, "POST", other+"/apps", createAppRequest{Name: "web", Spec: render.AppSpec{Image: "nginx:1"}}).json(t, &foreign)
	base := c.envPath() + "/observability"

	var status struct {
		Enabled, Connected bool
		Signals            map[string]bool
	}
	admin.must(200, "GET", base+"/status", nil).json(t, &status)
	if status.Enabled {
		t.Fatalf("before it's turned on: %+v", status)
	}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())

	// Nothing can be read while no agent is connected, but the status still answers.
	if r := admin.do("GET", base+"/red", nil); r.Status != 503 || !strings.Contains(string(r.Body), "isn't connected") {
		t.Fatalf("without an agent: %d %s", r.Status, r.Body)
	}
	admin.must(200, "GET", base+"/status", nil).json(t, &status)
	if !status.Enabled || status.Connected || !status.Signals["logs"] {
		t.Fatalf("status without an agent: %+v", status)
	}
	asked := e.connectAgent(c).serveQueries(st)

	// What the cluster wrote: 10 requests to web, all 500s, in buckets 7 (to 0.1s), 2 (to 1s),
	// 1 (above); a cumulative point, which can't be summed; and another project's app.
	at := time.Now().Add(-5 * time.Minute)
	st.insert("otel_metrics_histogram",
		histogramRow(app.ID.String(), at, 1, "500", 10, []int{7, 2, 1}),
		histogramRow(app.ID.String(), at, 2, "200", 900, []int{900, 0, 0}),
		histogramRow(foreign.ID.String(), at, 1, "200", 50, []int{50, 0, 0}),
	)
	st.insert("otel_logs",
		logRow(app.ID.String(), at, "error", `{"level":"error","msg":"BOOM in checkout","order":{"id":42,"region":"eu"}}`),
		logRow(app.ID.String(), at.Add(time.Second), "info", "INFO started user=ana"),
		logRow(app.ID.String(), at.Add(2*time.Second), "", "a line with no level"),
		logRow(foreign.ID.String(), at, "info", "another project's line"),
	)

	type redResponse struct {
		Total  *struct{ Requests uint64 }
		Groups []struct {
			Key      string
			Requests uint64
		}
	}
	red := func(path string) redResponse {
		var out redResponse
		admin.must(200, "GET", path, nil).json(t, &out)
		return out
	}
	if got := red(base + "/red?by=status&app=" + app.ID.String()); got.Total == nil || got.Total.Requests != 10 || len(got.Groups) != 1 || got.Groups[0].Key != "500" {
		t.Fatalf("by status: %+v", got)
	}
	if got := red(base + "/red?app=" + idle.ID.String()); got.Total != nil || len(got.Groups) != 0 {
		t.Fatalf("an app without traffic: %+v", got)
	}
	if got := red(base + "/red"); len(got.Groups) != 1 || got.Groups[0].Key != "GET /orders/*" {
		t.Fatalf("by route: %+v", got.Groups)
	}
	if got := red(base + "/red?by=app"); len(got.Groups) != 1 || got.Groups[0].Key != app.ID.String() || got.Groups[0].Requests != 10 {
		t.Fatalf("by app: %+v", got.Groups)
	}
	// Values travel as parameters, never inside the SQL, and name only this environment's apps.
	for _, p := range asked.all() {
		if strings.Contains(p.Sql, app.ID.String()) || p.Params["apps"] == "" || strings.Contains(p.Params["apps"], foreign.ID.String()) {
			t.Fatalf("query scope: %s with %v", p.Sql, p.Params)
		}
	}

	type logsResponse struct {
		Lines []struct {
			Body, Severity, Cursor, Instance string
		}
		More      bool
		Levels    map[string]uint64
		Instances []string
		Fields    []string
	}
	search := func(path string) logsResponse {
		var out logsResponse
		admin.must(200, "GET", path, nil).json(t, &out)
		return out
	}
	all := search(base + "/logs")
	if len(all.Lines) != 3 || all.More || all.Levels["error"] != 1 || all.Levels["unknown"] != 1 || len(all.Instances) != 1 || all.Lines[0].Instance != "web-abc" {
		t.Fatalf("all lines: %+v", all)
	}
	if got := search(base + "/logs?level=error,unknown&q=boom"); len(got.Lines) != 1 || got.Lines[0].Severity != "error" || got.Levels["info"] != 0 {
		t.Fatalf("filtered: %+v", got)
	}
	if strings.Join(all.Fields, ",") != "level,msg,order" {
		t.Fatalf("fields of JSON lines: %v", all.Fields)
	}
	// Properties of a line: a JSON path, a number or a string, and a logfmt pair.
	for query, want := range map[string]int{
		"field=" + url.QueryEscape("order.id=42"):      1,
		"field=" + url.QueryEscape("order.region=eu"):  1,
		"field=" + url.QueryEscape("order.region!=eu"): 2,
		"field=" + url.QueryEscape("user=ana"):         1,
		"field=" + url.QueryEscape("user=bob"):         0,
		"field=" + url.QueryEscape(`msg=' OR 1=1 --`):  0,
	} {
		if got := search(base + "/logs?" + query); len(got.Lines) != want {
			t.Errorf("%s: %d lines, want %d", query, len(got.Lines), want)
		}
	}
	if r := admin.do("GET", base+"/logs?field="+url.QueryEscape("bad key=1"), nil); r.Status != 400 {
		t.Fatalf("a key with a space: %d", r.Status)
	}
	// Following: lines newer than the newest one shown, oldest first.
	newest := search(base + "/logs?limit=1")
	st.insert("otel_logs", logRow(app.ID.String(), at.Add(3*time.Second), "info", "later 1"), logRow(app.ID.String(), at.Add(4*time.Second), "info", "later 2"))
	if got := search(base + "/logs?after=" + newest.Lines[0].Cursor); len(got.Lines) != 2 || got.Lines[0].Body != "later 1" || got.More || got.Levels != nil {
		t.Fatalf("newer lines: %+v", got)
	}
	st.exec(st.database, "ALTER TABLE otel_logs DELETE WHERE Body LIKE 'later %' SETTINGS mutations_sync = 1")
	// A search is text, whatever it looks like.
	if got := search(base + "/logs?q=" + url.QueryEscape(`' OR 1=1 --`)); len(got.Lines) != 0 {
		t.Fatalf("a quote in the search matched lines: %+v", got)
	}
	first := search(base + "/logs?limit=2")
	if len(first.Lines) != 2 || !first.More {
		t.Fatalf("first page: %+v", first)
	}
	if second := search(base + "/logs?limit=2&before=" + first.Lines[1].Cursor); len(second.Lines) != 1 || second.More {
		t.Fatalf("second page: %+v", second)
	}
	if got := search(base + "/logs?app=" + idle.ID.String()); len(got.Lines) != 0 {
		t.Fatalf("another app's lines: %+v", got.Lines)
	}
	// Several searches by one person in one environment leave one audit record.
	searches := 0
	for _, ev := range admin.audit("&action=environment.logs_search") {
		if ev.Action == "environment.logs_search" {
			searches++
		}
	}
	if searches != 1 {
		t.Fatalf("%d audit records for the log searches, want 1", searches)
	}

	// The other project sees its own rows and none of this one's, and can't name this one's app.
	if got := search(other + "/observability/logs"); len(got.Lines) != 1 || got.Lines[0].Body != "another project's line" {
		t.Fatalf("the other project's lines: %+v", got.Lines)
	}
	if r := admin.do("GET", other+"/observability/logs?app="+app.ID.String(), nil); r.Status != 404 {
		t.Fatalf("an app of another environment: %d", r.Status)
	}
	if r := admin.do("GET", base+"/logs?before=yesterday", nil); r.Status != 400 {
		t.Fatalf("bad cursor: %d", r.Status)
	}

	// Traces: one row per trace, where it entered this environment, newest first.
	span := func(trace, id, parent, name, kind, app string, start time.Time, ms int, status string, attrs map[string]string) map[string]any {
		return map[string]any{
			"TraceId": trace, "SpanId": id, "ParentSpanId": parent, "SpanName": name, "SpanKind": kind, "ServiceName": app,
			"Timestamp": start.UTC().Format("2006-01-02 15:04:05.000000000"), "Duration": ms * 1_000_000, "StatusCode": status,
			"ResourceAttributes": map[string]string{"k8s.pod.name": "web-abc"}, "SpanAttributes": attrs,
		}
	}
	slow, fast := strings.Repeat("a", 32), strings.Repeat("b", 32)
	st.insert("otel_traces",
		span(slow, "s1", "", "GET /orders/*", "Server", app.ID.String(), at, 900, "Error", map[string]string{"http.request.method": "GET", "http.route": "/orders/*", "http.response.status_code": "503"}),
		span(slow, "s2", "s1", "SELECT orders", "Client", app.ID.String(), at.Add(10*time.Millisecond), 700, "Unset", map[string]string{"db.operation.name": "SELECT"}),
		span(slow, "s3", "s2", "GET /stock", "Server", foreign.ID.String(), at.Add(20*time.Millisecond), 100, "Unset", nil),
		span(fast, "f1", "", "GET /health", "Server", app.ID.String(), at.Add(time.Minute), 3, "Unset", map[string]string{"http.response.status_code": "200"}),
	)
	type tracesResponse struct {
		Traces []struct {
			TraceID, Name, Route, Status, Cursor string
			Error                                bool
			DurationMs                           float64
		}
		More bool
	}
	traces := func(path string) tracesResponse {
		var out tracesResponse
		admin.must(200, "GET", path, nil).json(t, &out)
		return out
	}
	if got := traces(base + "/traces"); len(got.Traces) != 2 || got.Traces[0].TraceID != fast || got.Traces[1].Route != "/orders/*" || !got.Traces[1].Error || got.Traces[1].DurationMs != 900 {
		t.Fatalf("traces: %+v", got)
	}
	for query, want := range map[string]int{"errors=true": 1, "minMs=500": 1, "q=health": 1, "q=nothing": 0, "app=" + idle.ID.String(): 0} {
		if got := traces(base + "/traces?" + query); len(got.Traces) != want {
			t.Errorf("traces?%s: %d, want %d", query, len(got.Traces), want)
		}
	}
	var trace struct {
		Spans []struct {
			SpanID, ParentID, Kind string
			Attributes             map[string]string
		}
	}
	admin.must(200, "GET", base+"/traces/"+slow, nil).json(t, &trace)
	if len(trace.Spans) != 2 || trace.Spans[1].ParentID != "s1" || trace.Spans[0].Attributes["http.response.status_code"] != "503" {
		t.Fatalf("a trace's spans, without the other project's: %+v", trace)
	}
	if got := search(base + "/logs?trace=" + slow); len(got.Lines) != 0 {
		t.Fatalf("logs of a trace that logged nothing: %+v", got.Lines)
	}
	if r := admin.do("GET", base+"/traces/not-a-trace", nil); r.Status != 400 {
		t.Fatalf("bad trace ID: %d", r.Status)
	}

	// Without app:observability, the view is closed, metrics included; app:read isn't enough.
	_, devID := e.signIn("dev@test.local", "user")
	e.addTeam(admin, "Readers", []uuid.UUID{c.Project.ID}, devID, "app:read")
	dev, _ := e.signIn("dev@test.local", "user")
	for _, path := range []string{"/status", "/red", "/logs", "/traces"} {
		if r := dev.do("GET", base+path, nil); r.Status != 403 || !strings.Contains(string(r.Body), "app:observability") {
			t.Fatalf("%s without app:observability: %d %s", path, r.Status, r.Body)
		}
	}

	// The Test button: both logins connect, and it says when data last arrived.
	var check struct {
		Read, Write loginCheck
		LastDataAt  *time.Time
	}
	admin.must(200, "POST", "/clusters/"+c.ID.String()+"/telemetry/test", nil).json(t, &check)
	if !check.Read.OK || !check.Write.OK || check.LastDataAt == nil || time.Since(*check.LastDataAt) > 10*time.Minute {
		t.Fatalf("connection check: %+v", check)
	}
	asWriter := 0
	for _, p := range asked.all() {
		if p.AsWriter {
			asWriter++
			if p.Sql != "SELECT 1" {
				t.Fatalf("the write login was asked to run %q", p.Sql)
			}
		}
	}
	if asWriter != 1 {
		t.Fatalf("%d queries as the write login, want the one connection check", asWriter)
	}

	// A table the collectors haven't made yet reads as empty; any other refusal by the
	// cluster's ClickHouse is passed on in words.
	st.exec(st.database, "DROP TABLE otel_metrics_histogram")
	if got := red(base + "/red"); got.Total != nil {
		t.Fatalf("a missing table: %+v", got)
	}
	st.exec(st.database, "CREATE TABLE otel_metrics_histogram (x UInt8) ENGINE = Memory")
	if r := admin.do("GET", base+"/red", nil); r.Status != 502 || !strings.Contains(string(r.Body), "ClickHouse refused") {
		t.Fatalf("a query ClickHouse refuses: %d %s", r.Status, r.Body)
	}
}

func TestClusterStoreSettingsReachTheClusterSealed(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.Telemetry.OBIImage, c.Telemetry.CollectorImage = "obi:test", "otelcol:test"
	})
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.connectAgent(c)
	path := "/clusters/" + c.ID.String() + "/telemetry"
	ctx := context.Background()

	settings := telemetryRequest{Telemetry: render.DefaultTelemetry()}
	settings.Enabled = true
	if r := admin.do("PUT", path, settings); r.Status != 400 {
		t.Fatalf("turned on without a store: %d", r.Status)
	}
	settings.Store = render.TelemetryStore{Address: "https://ch.example.test:8443/", Database: "obs_dev", WriteUser: "obs_writer", ReadUser: "obs_reader"}
	settings.Logs.RetentionDays = 3
	if r := admin.do("PUT", path, settings); r.Status != 400 || !strings.Contains(string(r.Body), "passwords") {
		t.Fatalf("turned on without passwords: %d %s", r.Status, r.Body)
	}
	settings.WritePassword, settings.ReadPassword = "w-secret-1", "r-secret-1"
	// An agent that can't run queries would leave a cluster nobody can read.
	if _, err := e.app.Exec(ctx, "UPDATE clusters SET agent_version = '0.13.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	if r := admin.do("PUT", path, settings); r.Status != 409 || !strings.Contains(string(r.Body), "0.14.0") {
		t.Fatalf("old agent: %d %s", r.Status, r.Body)
	}
	if _, err := e.app.Exec(ctx, "UPDATE clusters SET agent_version = '0.14.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}

	bundle := func() (map[string]int, string, map[string][]byte) { return e.clusterBundle(agent, c) }
	if kinds, _, _ := bundle(); kinds["DaemonSet"] != 0 {
		t.Fatal("a telemetry pod before observability was turned on")
	}
	admin.must(204, "PUT", path, settings)
	kinds, text, secrets := bundle()
	if kinds["DaemonSet"] != 1 || kinds["ConfigMap"] != 1 || kinds["Gateway"] != 1 {
		t.Fatalf("kinds: %v", kinds)
	}
	for _, want := range []string{"obi:test", "otelcol:test", `\"endpoint\": \"https://ch.example.test:8443\"`, `\"database\": \"obs_dev\"`, `\"username\": \"obs_writer\"`, `\"ttl\": \"72h\"`} {
		if !strings.Contains(text, want) {
			t.Errorf("bundle lacks %s", want)
		}
	}
	// Passwords travel sealed, never in a manifest, the audit log or an answer.
	if strings.Contains(text, "secret-1") {
		t.Fatal("a password is in a manifest")
	}
	want := map[string]string{"address": "https://ch.example.test:8443", "database": "obs_dev", "write-user": "obs_writer", "write-password": "w-secret-1", "read-user": "obs_reader", "read-password": "r-secret-1"}
	for name, value := range want {
		if got := string(secrets[render.TelemetryKeyPrefix+name]); got != value {
			t.Errorf("sealed %s = %q, want %q", name, got, value)
		}
	}
	events := admin.audit("&action=cluster.telemetry")
	if !hasEvent(events, "cluster.telemetry.update", "success") {
		t.Fatal("turning observability on wasn't audited")
	}
	for _, ev := range events {
		if strings.Contains(string(ev.Changes), "secret-1") {
			t.Fatal("a password is in the audit log")
		}
	}
	r := admin.must(200, "GET", "/clusters", nil)
	var listed struct{ Clusters []clusterView }
	r.json(t, &listed)
	if strings.Contains(string(r.Body), "secret-1") || !listed.Clusters[0].TelemetryPasswords || !listed.Clusters[0].Telemetry.Enabled || listed.Clusters[0].Telemetry.Store.Database != "obs_dev" {
		t.Fatalf("listed: %s", r.Body)
	}

	// Saving without passwords keeps them; a new one restarts the pods to pick it up.
	settings.WritePassword, settings.ReadPassword = "", ""
	settings.Traces.Percent = 25
	admin.must(204, "PUT", path, settings)
	_, kept, secrets := bundle()
	if string(secrets[render.TelemetryKeyPrefix+"read-password"]) != "r-secret-1" || !strings.Contains(kept, `\"arg\": \"0.25\"`) {
		t.Fatal("saving other settings lost the passwords or the change")
	}
	settings.ReadPassword = "r-secret-2"
	admin.must(204, "PUT", path, settings)
	_, rotated, secrets := bundle()
	if string(secrets[render.TelemetryKeyPrefix+"read-password"]) != "r-secret-2" || string(secrets[render.TelemetryKeyPrefix+"write-password"]) != "w-secret-1" {
		t.Fatalf("after a new read password: %q", secrets)
	}
	if rotated == kept {
		t.Fatal("a new password must change the pod, so it restarts and reads it")
	}

	settings.Enabled = false
	admin.must(204, "PUT", path, settings)
	if kinds, _, _ := bundle(); kinds["DaemonSet"] != 0 || kinds["Gateway"] != 1 {
		t.Fatalf("after turning it off: %v", kinds)
	}
}

// clusterBundle fetches the cluster's latest cluster-wide bundle as its agent would, and
// opens its sealed values.
func (e *env) clusterBundle(agent *fakeAgent, c *cluster) (kinds map[string]int, text string, secrets map[string][]byte) {
	t := e.t
	t.Helper()
	ctx := context.Background()
	var revision int64
	if err := e.app.QueryRow(ctx, "SELECT max(revision) FROM bundles WHERE cluster_id = $1 AND scope = 'cluster'", c.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	var payload *agentv1.BundlePayload
	var b *agentv1.Bundle
	// Notices of new revisions arrive on the same connection; skip them.
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_FetchBundle{FetchBundle: &agentv1.FetchBundle{Scope: "cluster", Revision: revision}}})
	for b == nil {
		b = agent.mustRead().GetBundle()
	}
	payload = &agentv1.BundlePayload{}
	if err := proto.Unmarshal(b.Payload, payload); err != nil {
		t.Fatal(err)
	}
	kinds = map[string]int{}
	for _, m := range payload.Manifests {
		var o struct{ Kind string }
		_ = json.Unmarshal(m, &o)
		kinds[o.Kind]++
		text += string(m)
	}
	if b.Secrets != nil {
		secrets = agent.openSecrets(b)
	}
	return kinds, text, secrets
}

func TestTelemetryDestinationsKeepTheirHeadersSecret(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.Telemetry.OBIImage, c.Telemetry.CollectorImage = "obi:test", "otelcol:test"
	})
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.connectAgent(c)
	path := "/clusters/" + c.ID.String() + "/telemetry"
	if _, err := e.app.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.14.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}

	type header = headerRequest
	type dest struct {
		ID       string                     `json:"id"`
		Name     string                     `json:"name"`
		Endpoint string                     `json:"endpoint"`
		Protocol string                     `json:"protocol"`
		Headers  []header                   `json:"headers"`
		Traces   bool                       `json:"traces"`
		Logs     *render.DestinationLogs    `json:"logs"`
		Metrics  *render.DestinationMetrics `json:"metrics"`
	}
	type request struct {
		render.Telemetry
		Destinations  []dest `json:"destinations"`
		WritePassword string `json:"writePassword"`
		ReadPassword  string `json:"readPassword"`
	}
	settings := request{Telemetry: render.DefaultTelemetry(), WritePassword: "w", ReadPassword: "r"}
	settings.Enabled = true
	settings.Store = render.TelemetryStore{Address: "https://ch.example.test:8443", Database: "obs_dev", WriteUser: "obs_writer", ReadUser: "obs_reader"}
	settings.Destinations = []dest{{Name: "Vendor", Endpoint: "https://otlp.vendor.test/", Protocol: "http",
		Headers: []header{{Name: "Authorization", Value: "Bearer key-1"}}, Traces: true, Logs: &render.DestinationLogs{MinLevel: "warn"}}}

	saved := func() render.TelemetryDestination {
		r := admin.must(200, "GET", "/clusters", nil)
		if strings.Contains(string(r.Body), "key-") {
			t.Fatalf("a header value was sent back: %s", r.Body)
		}
		var listed struct{ Clusters []clusterView }
		r.json(t, &listed)
		ds := listed.Clusters[0].Telemetry.Destinations
		if len(ds) != 1 {
			t.Fatalf("destinations: %+v", ds)
		}
		return ds[0]
	}

	admin.must(204, "PUT", path, settings)
	d := saved()
	if len(d.ID) != 8 || d.Endpoint != "https://otlp.vendor.test" || len(d.Headers) != 1 || d.Headers[0] != "Authorization" {
		t.Fatalf("saved: %+v", d)
	}
	_, text, secrets := e.clusterBundle(agent, c)
	sealed := render.TelemetryKeyPrefix + render.DestinationSealedName(d.ID, "Authorization")
	if string(secrets[sealed]) != "Bearer key-1" || strings.Contains(text, "key-1") || !strings.Contains(text, "otlp_http/"+d.ID) {
		t.Fatalf("sealed %q, in manifests: %v", secrets[sealed], strings.Contains(text, "key-1"))
	}

	// Saved again without the value, it is kept and the pod stays as it was.
	settings.Destinations[0].ID = d.ID
	settings.Destinations[0].Headers[0].Value = ""
	settings.WritePassword, settings.ReadPassword = "", ""
	admin.must(204, "PUT", path, settings)
	_, same, secrets := e.clusterBundle(agent, c)
	if string(secrets[sealed]) != "Bearer key-1" || same != text {
		t.Fatal("saving without the value lost it, or restarted the pod")
	}

	// A new header needs a value; a new value restarts the pod.
	settings.Destinations[0].Headers = append(settings.Destinations[0].Headers, header{Name: "X-Team"})
	if r := admin.do("PUT", path, settings); r.Status != 400 || !strings.Contains(string(r.Body), "X-Team") {
		t.Fatalf("a header without a value: %d %s", r.Status, r.Body)
	}
	settings.Destinations[0].Headers = []header{{Name: "Authorization", Value: "Bearer key-2"}}
	admin.must(204, "PUT", path, settings)
	_, rotated, secrets := e.clusterBundle(agent, c)
	if string(secrets[sealed]) != "Bearer key-2" || rotated == text {
		t.Fatal("a new value didn't reach the cluster or restart the pod")
	}

	// An ID the cluster never gave out is refused; a signal the cluster doesn't gather too.
	settings.Destinations[0].ID = "deadbeef"
	if r := admin.do("PUT", path, settings); r.Status != 400 {
		t.Fatalf("unknown destination: %d", r.Status)
	}
	settings.Destinations[0].ID = d.ID
	settings.Logs.On = false
	if r := admin.do("PUT", path, settings); r.Status != 400 || !strings.Contains(string(r.Body), "logs") {
		t.Fatalf("logs off: %d %s", r.Status, r.Body)
	}
	settings.Logs.On = true

	for _, ev := range admin.audit("&action=cluster.telemetry") {
		if strings.Contains(string(ev.Changes), "key-") {
			t.Fatal("a header value is in the audit log")
		}
	}

	// Removed, it takes its values with it.
	settings.Destinations = []dest{}
	admin.must(204, "PUT", path, settings)
	_, text, secrets = e.clusterBundle(agent, c)
	if strings.Contains(text, "otlp_http") || len(secrets[sealed]) != 0 {
		t.Fatal("a removed destination is still sent to")
	}
	cl, err := e.srv.q.GetCluster(context.Background(), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := e.srv.openStoreSecrets(cl); err != nil || len(s.Headers) != 0 || s.Write != "w" {
		t.Fatalf("stored secrets after removal: %+v %v", s, err)
	}
}
