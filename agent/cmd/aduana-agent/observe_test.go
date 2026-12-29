package main

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"k8s.io/client-go/kubernetes/fake"

	"aduana/agent/internal/bundle"
	"aduana/agent/internal/identity"
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
)

// The platform names the trace a new revision belongs to when it announces it. The agent
// asks for the bundle, applies it and reports the result within that trace, so a deploy
// reads as one trace from the request to the cluster.
func TestApplyingABundleContinuesThePlatformsTrace(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	before := tel
	tel = newTelemetry(isConnected.Load, isLeading.Load)
	t.Cleanup(func() { tel = before })

	// A stand-in platform that keeps what the agent sends.
	got := make(chan *agentv1.AgentMessage, 4)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for {
			_, raw, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			m := &agentv1.AgentMessage{}
			if proto.Unmarshal(raw, m) == nil {
				got <- m
			}
		}
	}))
	defer platform.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(platform.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()

	state, err := identity.LoadState(ctx, fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}
	platformKey, _, _ := ed25519.GenerateKey(nil)
	a := &agent{id: &bundle.Identity{ClusterID: "cluster-1", PlatformKey: platformKey}, state: state, conn: ws,
		pending: map[string]int64{}, traces: map[string]string{}}
	next := func() *agentv1.AgentMessage {
		t.Helper()
		select {
		case m := <-got:
			return m
		case <-ctx.Done():
			t.Fatal("the agent sent nothing")
			return nil
		}
	}

	const announced = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	theirs := trace.SpanContextFromContext(obs.Extract(ctx, announced))
	if err := a.fetch(ctx, "env-1", 7, announced); err != nil {
		t.Fatal(err)
	}
	if m := next(); m.GetFetchBundle() == nil || m.Traceparent != announced {
		t.Fatalf("the request for the bundle doesn't name the trace: %v", m)
	}

	// The bundle isn't signed by the platform, so the agent refuses it. A refusal is
	// reported like any result, which is all this test needs.
	payload, _ := proto.Marshal(&agentv1.BundlePayload{Scope: "env-1", Revision: 7, ClusterId: "cluster-1"})
	a.handleBundle(ctx, &agentv1.Bundle{Payload: payload, Signature: []byte("not a signature")}, "")
	result := next()
	if result.GetApplyResult() == nil || result.GetApplyResult().Ok {
		t.Fatalf("result: %v", result)
	}
	reported := trace.SpanContextFromContext(obs.Extract(ctx, result.Traceparent))
	if reported.TraceID() != theirs.TraceID() {
		t.Fatalf("the result is in trace %s, the platform's is %s", reported.TraceID(), theirs.TraceID())
	}

	var applied sdktrace.ReadOnlySpan
	for _, s := range spans.Ended() {
		if s.Name() == "apply bundle" {
			applied = s
		}
	}
	if applied == nil {
		t.Fatal("no span for applying the bundle")
	}
	// The apply continues the platform's span, and the result names the apply.
	if applied.Parent().SpanID() != theirs.SpanID() || reported.SpanID() != applied.SpanContext().SpanID() {
		t.Errorf("parent %s, want %s; result names %s, want %s", applied.Parent().SpanID(), theirs.SpanID(), reported.SpanID(), applied.SpanContext().SpanID())
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	timed := false
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == "aduana.agent.bundle.apply.duration" {
				for _, p := range h.DataPoints {
					kind, _ := p.Attributes.Value("aduana.bundle.kind")
					how, _ := p.Attributes.Value("aduana.outcome")
					timed = timed || (kind.AsString() == "environment" && how.AsString() == "failed")
				}
			}
		}
	}
	if !timed {
		t.Error("the apply wasn't timed as a failed environment bundle")
	}
}
