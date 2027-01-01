package api

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/render"
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
)

// captured is the telemetry a test's backend produced, kept in memory.
type captured struct {
	t       *testing.T
	spans   *tracetest.SpanRecorder
	metrics *sdkmetric.ManualReader
}

// captureTelemetry turns tracing and metrics on for the test, as an OTLP endpoint does in
// production. Call it before newEnv: the server takes its tracer and instruments when it
// is made.
func captureTelemetry(t *testing.T) *captured {
	t.Helper()
	c := &captured{t: t, spans: tracetest.NewSpanRecorder(), metrics: sdkmetric.NewManualReader()}
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(c.spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(c.metrics)))
	// Back to recording nothing, as without an OTLP endpoint. Putting back the provider
	// that was there before wouldn't do that: once a real one has been set, the first
	// default keeps handing work to it.
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})
	return c
}

// span waits for an ended span with this name. Spans end after the response is written,
// so a test can ask a moment too early.
func (c *captured) span(name string) sdktrace.ReadOnlySpan {
	c.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		for _, s := range c.spans.Ended() {
			if s.Name() == name {
				return s
			}
		}
		if time.Now().After(deadline) {
			var names []string
			for _, s := range c.spans.Ended() {
				names = append(names, s.Name())
			}
			c.t.Fatalf("no span named %q; got %v", name, names)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (c *captured) named(name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range c.spans.Ended() {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

func attr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.Emit()
		}
	}
	return ""
}

// points returns every data point of a metric as its attributes, with the count or sum.
func (c *captured) points(name string) []map[string]string {
	c.t.Helper()
	var rm metricdata.ResourceMetrics
	if err := c.metrics.Collect(context.Background(), &rm); err != nil {
		c.t.Fatal(err)
	}
	set := func(attrs attribute.Set) map[string]string {
		out := map[string]string{}
		for _, kv := range attrs.ToSlice() {
			out[string(kv.Key)] = kv.Value.Emit()
		}
		return out
	}
	var out []map[string]string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					out = append(out, set(p.Attributes))
				}
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					out = append(out, set(p.Attributes))
				}
			}
		}
	}
	return out
}

func hasPoint(points []map[string]string, want map[string]string) bool {
	for _, p := range points {
		match := true
		for k, v := range want {
			match = match && p[k] == v
		}
		if match {
			return true
		}
	}
	return false
}

// traceOf is the trace a traceparent value names.
func traceOf(t *testing.T, traceparent string) trace.TraceID {
	t.Helper()
	sc := trace.SpanContextFromContext(obs.Extract(context.Background(), traceparent))
	if !sc.IsValid() {
		t.Fatalf("%q isn't a trace", traceparent)
	}
	return sc.TraceID()
}

func TestRequestsAreTracedByRoute(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	var p struct {
		ID string `json:"id"`
	}
	admin.must(201, "POST", "/projects", nameRequest{"traced"}).json(t, &p)
	admin.must(200, "GET", "/projects/"+p.ID+"/environments", nil)

	s := tel.span("GET /api/v1/projects/{projectID}/environments")
	if attr(s, "http.route") != "/api/v1/projects/{projectID}/environments" || attr(s, "http.response.status_code") != "200" ||
		attr(s, "url.path") != "/api/v1/projects/"+p.ID+"/environments" || attr(s, "user.id") == "" || attr(s, "aduana.request.id") == "" {
		t.Errorf("span attributes: %v", s.Attributes())
	}
	if s.SpanKind() != trace.SpanKindServer {
		t.Errorf("kind: %v", s.SpanKind())
	}
	// The duration is recorded by route, never by a path that holds an ID.
	points := tel.points("http.server.request.duration")
	if !hasPoint(points, map[string]string{"http.route": "/api/v1/projects/{projectID}/environments", "http.request.method": "GET", "http.response.status_code": "200"}) {
		t.Errorf("no duration for the route: %v", points)
	}
	for _, pt := range points {
		if strings.Contains(pt["http.route"], p.ID) {
			t.Errorf("a route holds an ID: %v", pt)
		}
	}
	// What was changed is counted where it is recorded.
	if !hasPoint(tel.points("aduana.audit.events"), map[string]string{"aduana.action": "project.create", "aduana.outcome": "success"}) {
		t.Errorf("the project's creation wasn't counted: %v", tel.points("aduana.audit.events"))
	}
}

// The caller chooses the method, so telemetry names only the standard ones.
func TestOtherMethodsAreRecordedAsOne(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	for _, method := range []string{"MADEUP", "get", "DELETE"} {
		req, _ := http.NewRequest(method, e.http.URL+"/api/v1/auth/me", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	// Durations and spans are recorded after the response is written.
	deadline := time.Now().Add(3 * time.Second)
	for len(tel.spans.Ended()) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)

	seen := map[string]bool{}
	for _, p := range tel.points("http.server.request.duration") {
		seen[p["http.request.method"]] = true
	}
	if !maps.Equal(seen, map[string]bool{"_OTHER": true, "DELETE": true}) {
		t.Errorf("methods measured: %v", seen)
	}
	for _, s := range tel.spans.Ended() {
		if got := attr(s, "http.request.method"); got != "_OTHER" && got != "DELETE" {
			t.Errorf("span %q has method %q", s.Name(), got)
		}
		if strings.Contains(s.Name(), "MADEUP") || strings.Contains(s.Name(), "get") {
			t.Errorf("a span is named after a made-up method: %q", s.Name())
		}
	}
}

// A sign-in code travels in the query string, so no span may hold one.
func TestSpansNeverHoldTheQueryString(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := plain.Get(e.http.URL + "/api/v1/auth/oidc/callback?code=sign-in-code-123&state=abc")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	tel.span("GET /api/v1/auth/oidc/callback")
	for _, s := range tel.spans.Ended() {
		for _, kv := range s.Attributes() {
			if strings.Contains(kv.Value.Emit(), "sign-in-code-123") {
				t.Errorf("span %q holds the query string in %s", s.Name(), kv.Key)
			}
		}
		if strings.Contains(s.Name(), "sign-in-code-123") {
			t.Errorf("a span's name holds the query string: %q", s.Name())
		}
	}
}

// Anyone can reach the API, so a trace a caller sends along is linked, not continued:
// otherwise callers could choose trace IDs, and that every request of theirs is sampled.
func TestACallersTraceIsLinkedNotContinued(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	const theirs = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	req, _ := http.NewRequest("GET", e.http.URL+"/api/v1/auth/me", nil)
	req.Header.Set("traceparent", theirs)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	s := tel.span("GET /api/v1/auth/me")
	if s.SpanContext().TraceID() == traceOf(t, theirs) || s.Parent().IsValid() {
		t.Fatal("the caller's trace was continued")
	}
	if len(s.Links()) != 1 || s.Links()[0].SpanContext.TraceID() != traceOf(t, theirs) {
		t.Errorf("links: %v", s.Links())
	}
}

// Health checks and streams make no spans: a probe every few seconds is noise, and a
// stream's span would stay open for as long as someone watches.
func TestHealthChecksAndStreamsAreNotTraced(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	for _, accept := range []string{"", "text/event-stream"} {
		path := "/healthz"
		if accept != "" {
			path = "/api/v1/auth/me"
		}
		req, _ := http.NewRequest("GET", e.http.URL+path, nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	time.Sleep(50 * time.Millisecond)
	if got := tel.spans.Ended(); len(got) != 0 {
		t.Errorf("spans: %v", got[0].Name())
	}
	if hasPoint(tel.points("http.server.request.duration"), map[string]string{"http.route": "/healthz"}) {
		t.Error("health checks are in the request durations")
	}
}

// A deploy is one trace: the request, the nudge to the agent, the bundle it fetches and
// the result it reports.
func TestADeployIsOneTrace(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80})
	admin.must(202, "POST", c.envPath()+"/apps/"+app.ID.String()+"/deploy", map[string]any{})
	request := tel.span("POST /api/v1/projects/{projectID}/environments/{environmentID}/apps/{appID}/deploy")
	want := request.SpanContext().TraceID()

	// The nudge names the request's trace, whichever replica sends it.
	var nudge *agentv1.ServerMessage
	for nudge.GetRevisionAvailable() == nil || nudge.GetRevisionAvailable().Scope != c.Env.ID.String() {
		nudge = agent.mustRead()
	}
	if traceOf(t, nudge.Traceparent) != want {
		t.Fatalf("the nudge is in trace %s, the request in %s", traceOf(t, nudge.Traceparent), want)
	}

	// The agent asks for the bundle within that trace, and the bundle comes back in it.
	agent.send(&agentv1.AgentMessage{Traceparent: nudge.Traceparent, Message: &agentv1.AgentMessage_FetchBundle{
		FetchBundle: &agentv1.FetchBundle{Scope: nudge.GetRevisionAvailable().Scope, Revision: nudge.GetRevisionAvailable().Revision},
	}})
	var bundle *agentv1.ServerMessage
	for bundle.GetBundle() == nil {
		bundle = agent.mustRead()
	}
	if traceOf(t, bundle.Traceparent) != want {
		t.Fatal("the bundle isn't in the request's trace")
	}
	if served := tel.span("agent fetch_bundle"); served.SpanContext().TraceID() != want {
		t.Error("serving the bundle isn't in the request's trace")
	}

	// The agent reports within the trace of what it applied.
	agent.send(&agentv1.AgentMessage{Traceparent: bundle.Traceparent, Message: &agentv1.AgentMessage_ApplyResult{
		ApplyResult: &agentv1.ApplyResult{Scope: nudge.GetRevisionAvailable().Scope, Revision: nudge.GetRevisionAvailable().Revision, Ok: true},
	}})
	applied := tel.span("agent apply_result")
	if applied.SpanContext().TraceID() != want || attr(applied, "aduana.cluster.id") != c.ID.String() {
		t.Errorf("the result is in trace %s, with %v", applied.SpanContext().TraceID(), applied.Attributes())
	}
	if !hasPoint(tel.points("aduana.agent.messages"), map[string]string{"aduana.agent.message": "apply_result"}) ||
		!hasPoint(tel.points("aduana.agent.message.duration"), map[string]string{"aduana.agent.message": "fetch_bundle"}) {
		t.Errorf("agent messages weren't measured: %v", tel.points("aduana.agent.messages"))
	}
}

// A build waits in a queue between the request that asks for it and the worker that
// sends it. The trace crosses the queue, and the deploy after the build is in it too.
func TestABuildStaysInTheTraceThatQueuedIt(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	request := tel.span("POST /api/v1/projects/{projectID}/environments/{environmentID}/deploy")
	want := request.SpanContext().TraceID()

	var kept string
	if err := e.app.QueryRow(context.Background(), "SELECT trace_context FROM builds").Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if traceOf(t, kept) != want {
		t.Fatal("the queued build doesn't remember the request's trace")
	}

	e.tick() // The worker, which has no trace of its own
	var start *agentv1.ServerMessage
	for start.GetStartBuild() == nil {
		start = s.agent.mustRead()
	}
	if traceOf(t, start.Traceparent) != want {
		t.Fatal("the build was sent outside the request's trace")
	}
	if sent := tel.span("build dispatch"); sent.SpanContext().TraceID() != want || attr(sent, "aduana.build.kind") != "build" {
		t.Errorf("dispatch span: %v", sent.Attributes())
	}

	p := &agentv1.BuildPayload{}
	if err := proto.Unmarshal(start.GetStartBuild().Payload, p); err != nil {
		t.Fatal(err)
	}
	s.agent.send(&agentv1.AgentMessage{Traceparent: start.Traceparent, Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{
		BuildId: p.BuildId, Phase: "succeeded", Digest: "sha256:" + strings.Repeat("b", 64), Log: "done\n",
	}}})
	var nudge *agentv1.ServerMessage
	for nudge.GetRevisionAvailable() == nil {
		nudge = s.agent.mustRead()
	}
	if traceOf(t, nudge.Traceparent) != want {
		t.Error("the deploy after the build isn't in the request's trace")
	}
	if !hasPoint(tel.points("aduana.build.duration"), map[string]string{"aduana.build.kind": "build", "aduana.outcome": "succeeded"}) {
		t.Errorf("the build's duration wasn't recorded: %v", tel.points("aduana.build.duration"))
	}
	if !hasPoint(tel.points("aduana.audit.events"), map[string]string{"aduana.action": "build.succeeded"}) {
		t.Error("the build's end wasn't counted")
	}
}

// Without telemetry nothing is added to what agents are sent.
func TestNothingIsSentAlongWithoutTelemetry(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80})
	admin.must(202, "POST", c.envPath()+"/apps/"+app.ID.String()+"/deploy", map[string]any{})
	var nudge *agentv1.ServerMessage
	for nudge.GetRevisionAvailable() == nil || nudge.GetRevisionAvailable().Scope != c.Env.ID.String() {
		nudge = agent.mustRead()
	}
	if nudge.Traceparent != "" {
		t.Errorf("traceparent: %q", nudge.Traceparent)
	}
}

// A worker's round is timed, and counts as failed when it logged an error.
func TestWorkerRoundsAreMeasured(t *testing.T) {
	tel := captureTelemetry(t)
	e := newEnv(t)
	captureLogs(t, slog.LevelInfo)
	e.srv.tick(context.Background(), "quiet", func(context.Context) {})
	e.srv.tick(context.Background(), "broken", func(ctx context.Context) { slog.ErrorContext(ctx, "this round failed") })
	durations := tel.points("aduana.worker.duration")
	if !hasPoint(durations, map[string]string{"aduana.worker": "quiet"}) || !hasPoint(durations, map[string]string{"aduana.worker": "broken"}) {
		t.Errorf("durations: %v", durations)
	}
	failed := tel.points("aduana.worker.errors")
	if !hasPoint(failed, map[string]string{"aduana.worker": "broken"}) || hasPoint(failed, map[string]string{"aduana.worker": "quiet"}) {
		t.Errorf("errors: %v", failed)
	}
	// An idle round makes no trace.
	if len(tel.spans.Ended()) != 0 {
		t.Errorf("spans from idle rounds: %d", len(tel.spans.Ended()))
	}
}
