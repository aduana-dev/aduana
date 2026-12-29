// Command aduana-agent runs inside a cluster and applies what the platform signs. It only
// ever dials out; nothing connects to it.
package main

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/klog/v2"

	"aduana/agent/internal/apply"
	"aduana/agent/internal/build"
	"aduana/agent/internal/bundle"
	"aduana/agent/internal/capacity"
	"aduana/agent/internal/gateway"
	"aduana/agent/internal/identity"
	"aduana/agent/internal/kube"
	"aduana/agent/internal/logs"
	"aduana/agent/internal/netpol"
	"aduana/agent/internal/status"
	"aduana/agent/internal/telemetry"
	"aduana/agent/internal/telemetrystatus"
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
)

const (
	version    = "0.23.0"
	maxMessage = 32 << 20
	maxBackoff = 60 * time.Second
	// An unreachable registry must not hold up the rest of a bundle for long.
	resolveTimeout = 10 * time.Second
	fetchRetry     = 30 * time.Second
)

// What the agent reports about itself. The instruments are made here, before telemetry
// is set up, and start recording once it is.
var (
	isConnected atomic.Bool
	isLeading   atomic.Bool
	tel         = newTelemetry(isConnected.Load, isLeading.Load)
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("aduana-agent stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// First, so that every line is JSON, including what is wrong with the settings.
	flush, err := obs.Setup(ctx, "aduana-agent", version)
	if err != nil {
		return err
	}
	defer func() {
		// What is still buffered goes out even when ctx has ended.
		end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := flush(end); err != nil {
			slog.WarnContext(ctx, "telemetry: flushing", "error", err)
		}
	}()
	// The Kubernetes client logs through klog, in a format of its own: leader election,
	// failed watches. This sends those lines through slog instead.
	klog.SetSlogLogger(slog.Default())
	platform := strings.TrimRight(os.Getenv("ADUANA_PLATFORM_URL"), "/")
	if platform == "" {
		return errors.New("ADUANA_PLATFORM_URL is required")
	}

	k, err := kube.InCluster()
	if err != nil {
		return err
	}
	// Several replicas may run for availability; only the lease holder does anything.
	return lead(ctx, k.Typed, func(ctx context.Context) error { return serve(ctx, platform, k) })
}

// serve is the agent's work while it leads: enroll if needed, then stay connected.
func serve(ctx context.Context, platform string, k *kube.Client) error {
	isLeading.Store(true)
	defer isLeading.Store(false)
	var id *bundle.Identity
	retry(ctx, func() error {
		var err error
		id, err = identity.Load(ctx, k.Typed, platform, os.Getenv("ADUANA_ENROLLMENT_TOKEN"), version)
		return err
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	state, err := identity.LoadState(ctx, k.Typed)
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "identity ready", "cluster", id.ClusterID)

	a := &agent{platform: platform, id: id, kube: k, state: state, watcher: status.NewWatcher(), policies: netpol.NewReporter(), queries: make(chan struct{}, maxQueries)}
	go status.Run(ctx, k.Typed, a.watcher, a.sendStatus)
	go netpol.Run(ctx, k.Typed, a.policies, a.sendPolicies)
	go capacity.Run(ctx, k.Typed, a.sendUsage)
	go gateway.Run(ctx, func(ctx context.Context) (*unstructured.Unstructured, error) {
		return k.Get(ctx, apply.Gateway, gateway.Namespace, gateway.Name)
	}, a.sendGatewayStatus)
	go telemetrystatus.Run(ctx, k.Typed, a.sendTelemetryStatus)
	retry(ctx, func() error { return a.session(ctx) })
	return ctx.Err()
}

// retry runs fn until ctx ends or fn succeeds, backing off with jitter so that many
// agents don't return at once after a platform restart.
func retry(ctx context.Context, fn func() error) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := fn()
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		wait := backoff/2 + rand.N(backoff/2+1)
		slog.WarnContext(ctx, "retrying", "error", err, "after", wait.Round(time.Millisecond).String())
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

type agent struct {
	platform string
	id       *bundle.Identity
	kube     *kube.Client
	state    *identity.State
	watcher  *status.Watcher
	policies *netpol.Reporter

	mu      sync.Mutex
	conn    *websocket.Conn
	pending map[string]int64 // Requested bundles, by scope
	// traces is the trace each requested bundle belongs to, by scope, as the platform named
	// it when it announced the revision. Applying the bundle continues it.
	traces map[string]string

	queries chan struct{} // Limits how many telemetry queries run at once

	logStreams map[string]context.CancelFunc
	builds     map[string]context.CancelFunc // Builds running now, by id
	scans      map[string]bool               // Scans followed now, by id
}

func (a *agent) send(ctx context.Context, m *agentv1.AgentMessage) error {
	a.mu.Lock()
	c := a.conn
	a.mu.Unlock()
	if c == nil {
		return errors.New("not connected")
	}
	// Whatever is sent from inside a trace names it, so the platform records the result
	// in the trace of the request that started the work.
	if m.Traceparent == "" {
		m.Traceparent = obs.Inject(ctx)
	}
	raw, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return c.Write(ctx, websocket.MessageBinary, raw)
}

func (a *agent) sendStatus(batch []*agentv1.WorkloadStatus) error {
	return a.send(context.Background(), &agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{
		StatusUpdate: &agentv1.StatusUpdate{Workloads: batch},
	}})
}

func (a *agent) sendPolicies(report *agentv1.NetworkPolicyReport) error {
	return a.send(context.Background(), &agentv1.AgentMessage{Message: &agentv1.AgentMessage_NetworkPolicies{NetworkPolicies: report}})
}

func (a *agent) sendUsage(u *agentv1.ClusterUsage) error {
	return a.send(context.Background(), &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ClusterUsage{ClusterUsage: u}})
}

func (a *agent) sendGatewayStatus(g *agentv1.GatewayStatus) error {
	return a.send(context.Background(), &agentv1.AgentMessage{Message: &agentv1.AgentMessage_GatewayStatus{GatewayStatus: g}})
}

func (a *agent) sendTelemetryStatus(t *agentv1.TelemetryStatus) error {
	return a.send(context.Background(), &agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryStatus{TelemetryStatus: t}})
}

func connectURL(platform string) (string, error) {
	u, err := url.Parse(platform + "/api/v1/agent/connect")
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", errors.New("ADUANA_PLATFORM_URL must be http or https")
	}
	return u.String(), nil
}

// session is one connection, from dial to disconnect. It always returns an error, so that
// retry reconnects.
func (a *agent) session(ctx context.Context) error {
	target, err := connectURL(a.platform)
	if err != nil {
		return err
	}
	ws, _, err := websocket.Dial(ctx, target, nil)
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxMessage)

	a.mu.Lock()
	a.conn, a.pending, a.traces = ws, map[string]int64{}, map[string]string{}
	a.mu.Unlock()
	isConnected.Store(true)
	tel.sessions.Add(ctx, 1)
	defer func() {
		isConnected.Store(false)
		a.mu.Lock()
		a.conn = nil
		a.mu.Unlock()
	}()

	// Applying runs apart from reading, so pings keep flowing during a long apply.
	type received struct {
		bundle *agentv1.Bundle
		trace  string
	}
	work := make(chan received, 16)
	defer close(work)
	go func() {
		for r := range work {
			a.handleBundle(ctx, r.bundle, r.trace)
		}
	}()

	for {
		_, raw, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		var msg agentv1.ServerMessage
		if err := proto.Unmarshal(raw, &msg); err != nil {
			return err
		}
		switch m := msg.Message.(type) {
		case *agentv1.ServerMessage_Challenge:
			err = a.sendHello(ctx, m.Challenge.Nonce)
		case *agentv1.ServerMessage_Welcome:
			slog.InfoContext(ctx, "connected", "platform", a.platform)
			a.watcher.Reset()
			a.policies.Reset()
			for _, d := range m.Welcome.Desired {
				if err = a.fetch(ctx, d.Scope, d.Revision, ""); err != nil {
					break
				}
			}
		case *agentv1.ServerMessage_RevisionAvailable:
			err = a.fetch(ctx, m.RevisionAvailable.Scope, m.RevisionAvailable.Revision, msg.Traceparent)
		case *agentv1.ServerMessage_Bundle:
			work <- received{m.Bundle, msg.Traceparent}
		case *agentv1.ServerMessage_StreamLogs:
			a.startLogs(ctx, m.StreamLogs)
		case *agentv1.ServerMessage_StopLogs:
			a.stopLogs(m.StopLogs.StreamId)
		case *agentv1.ServerMessage_StartBuild:
			a.handleBuild(ctx, m.StartBuild, msg.Traceparent)
		case *agentv1.ServerMessage_StartRebase:
			a.handleRebase(ctx, m.StartRebase, msg.Traceparent)
		case *agentv1.ServerMessage_StopBuild:
			a.stopBuild(ctx, m.StopBuild.BuildId)
		case *agentv1.ServerMessage_TelemetryQuery:
			a.handleQuery(ctx, m.TelemetryQuery, msg.Traceparent)
		case *agentv1.ServerMessage_StartScan:
			a.handleScan(ctx, m.StartScan, msg.Traceparent)
		case *agentv1.ServerMessage_FetchFailed:
			slog.WarnContext(ctx, "bundle unavailable", "scope", m.FetchFailed.Scope, "reason", m.FetchFailed.Reason)
			// The backend may be briefly unable to serve it. Try again rather than wait for a reconnect.
			scope, revision := m.FetchFailed.Scope, m.FetchFailed.Revision
			time.AfterFunc(fetchRetry, func() {
				if err := a.fetch(ctx, scope, revision, ""); err != nil {
					slog.WarnContext(ctx, "retrying bundle", "error", err)
				}
			})
		}
		if err != nil {
			return err
		}
	}
}

func (a *agent) sendHello(ctx context.Context, nonce []byte) error {
	applied := []*agentv1.AppliedRevision{}
	for scope, revision := range a.state.All() {
		applied = append(applied, &agentv1.AppliedRevision{Scope: scope, Revision: revision})
	}
	return a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_Hello{Hello: &agentv1.Hello{
		ClusterId: a.id.ClusterID, Signature: a.id.SignHello(nonce), AgentVersion: version,
		KubernetesVersion: a.kube.Version(), Applied: applied,
		Capabilities: &agentv1.Capabilities{
			GatewayApi:  a.kube.HasGroup("gateway.networking.k8s.io/v1"),
			CertManager: a.kube.HasGroup("cert-manager.io/v1"),
		},
	}}})
}

// fetch asks for a bundle. traceparent is the trace the platform announced the revision
// in, or "" when the agent found out by itself, as it does on connecting.
func (a *agent) fetch(ctx context.Context, scope string, revision int64, traceparent string) error {
	if revision <= a.state.Applied(scope) {
		return nil
	}
	a.mu.Lock()
	a.pending[scope] = revision
	if traceparent != "" {
		a.traces[scope] = traceparent
	}
	a.mu.Unlock()
	return a.send(ctx, &agentv1.AgentMessage{Traceparent: traceparent, Message: &agentv1.AgentMessage_FetchBundle{
		FetchBundle: &agentv1.FetchBundle{Scope: scope, Revision: revision},
	}})
}

// handleBundle verifies and applies a bundle. traceparent is the trace the platform sent
// it in. A platform that sent none, or an agent that asked on its own, falls back on the
// trace the revision was announced in.
func (a *agent) handleBundle(ctx context.Context, b *agentv1.Bundle, traceparent string) {
	// Read the scope to find what was requested. Nothing here is trusted until Verify
	// has checked the signature and that it matches that request.
	var head agentv1.BundlePayload
	if err := proto.Unmarshal(b.Payload, &head); err != nil {
		slog.ErrorContext(ctx, "refusing bundle", "error", err)
		return
	}
	a.mu.Lock()
	want, asked := a.pending[head.Scope]
	if traceparent == "" {
		traceparent = a.traces[head.Scope]
	}
	a.mu.Unlock()
	kind := "environment"
	if head.Scope == "cluster" {
		kind = "cluster"
	}
	started := time.Now()
	ctx, span := tel.work(ctx, traceparent, "apply bundle", attribute.String("aduana.bundle.scope", head.Scope), attribute.Int64("aduana.bundle.revision", head.Revision))
	applied := false
	defer func() {
		finish(span, applied)
		tel.applyDuration.Record(ctx, since(started), metric.WithAttributes(attribute.String("aduana.bundle.kind", kind), outcome(applied)))
	}()
	if !asked {
		slog.ErrorContext(ctx, "refusing bundle nobody asked for", "scope", head.Scope)
		return
	}
	// A newer bundle was requested since. Bundles are cumulative, so it covers this one.
	if head.Revision < want {
		slog.InfoContext(ctx, "skipping superseded bundle", "scope", head.Scope, "revision", head.Revision, "latest", want)
		return
	}
	v, err := bundle.Verify(a.id, b, head.Scope, want, a.state.Applied(head.Scope))
	if err != nil {
		slog.ErrorContext(ctx, "refusing bundle", "scope", head.Scope, "revision", head.Revision, "error", err)
		a.report(ctx, &agentv1.ApplyResult{Scope: head.Scope, Revision: head.Revision, Errors: []*agentv1.ResourceError{
			{Kind: "Bundle", Name: head.Scope, Message: err.Error()},
		}})
		return
	}
	res := apply.Run(ctx, a.kube, v, resolveImage)
	applied = res.Ok
	span.SetAttributes(attribute.Int("aduana.bundle.errors", len(res.Errors)))
	if res.Ok {
		if err := a.state.Record(ctx, head.Scope, head.Revision); err != nil {
			slog.ErrorContext(ctx, "recording revision", "error", err)
		}
	}
	slog.InfoContext(ctx, "bundle processed", "scope", res.Scope, "revision", res.Revision, "ok", res.Ok, "errors", len(res.Errors))
	a.report(ctx, res)
	// The server clears an app's errors when a deploy starts. Report every workload again,
	// so a problem the deploy didn't change shows up again rather than staying hidden.
	a.watcher.Reset()
}

func (a *agent) startLogs(ctx context.Context, m *agentv1.StreamLogs) {
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.logStreams == nil {
		a.logStreams = map[string]context.CancelFunc{}
	}
	a.logStreams[m.StreamId] = cancel
	a.mu.Unlock()
	go logs.Follow(ctx, a.kube.Typed, m.AppId, m.TailLines, func(instance, ts, text string) {
		chunk := &agentv1.LogChunk{StreamId: m.StreamId, Instance: instance, Text: text, Time: ts}
		if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: chunk}}); err != nil {
			a.stopLogs(m.StreamId)
		}
	})
}

func (a *agent) stopLogs(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if cancel := a.logStreams[id]; cancel != nil {
		cancel()
		delete(a.logStreams, id)
	}
}

func (a *agent) handleBuild(ctx context.Context, b *agentv1.StartBuild, traceparent string) {
	p, secrets, err := bundle.VerifyBuild(a.id, b)
	if err != nil {
		slog.ErrorContext(ctx, "refusing build", "error", err)
		return
	}
	slog.InfoContext(ctx, "starting build", "build", p.BuildId, "commit", p.Commit)
	a.runBuild(ctx, p.BuildId, "build", traceparent, func(buildCtx context.Context, report func(*agentv1.BuildUpdate)) {
		// The scan's result is named with the build's trace, which buildCtx carries, and
		// sent over the connection's context: a build someone stopped still reports.
		within := obs.Inject(buildCtx)
		build.Run(buildCtx, a.kube.Typed, p, secrets, report, func(r *agentv1.ScanResult) {
			slog.InfoContext(buildCtx, "scan finished", "build", p.BuildId, "phase", r.Phase, "message", r.Message)
			if err := a.send(ctx, &agentv1.AgentMessage{Traceparent: within, Message: &agentv1.AgentMessage_ScanResult{ScanResult: r}}); err != nil {
				slog.WarnContext(buildCtx, "reporting scan", "error", err)
			}
		})
	})
}

func (a *agent) handleRebase(ctx context.Context, m *agentv1.StartRebase, traceparent string) {
	p, secrets, err := bundle.VerifyRebase(a.id, m)
	if err != nil {
		slog.ErrorContext(ctx, "refusing base image update", "error", err)
		return
	}
	slog.InfoContext(ctx, "starting base image update", "build", p.BuildId, "base", p.BaseImage)
	a.runBuild(ctx, p.BuildId, "rebase", traceparent, func(buildCtx context.Context, report func(*agentv1.BuildUpdate)) {
		build.Rebase(buildCtx, a.kube.Typed, p, secrets, report)
	})
}

// runBuild follows a build in the background, in a way stopBuild can end. kind is build
// or rebase, and traceparent the trace the platform sent it in.
func (a *agent) runBuild(ctx context.Context, id, kind, traceparent string, start func(context.Context, func(*agentv1.BuildUpdate))) {
	buildCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.builds == nil {
		a.builds = map[string]context.CancelFunc{}
	}
	a.builds[id] = cancel
	a.mu.Unlock()
	go func() {
		started := time.Now()
		buildCtx, span := tel.work(buildCtx, traceparent, kind, attribute.String("aduana.build.id", id))
		within := obs.Inject(buildCtx)
		tel.buildsRunning.Add(ctx, 1)
		succeeded := false
		defer func() {
			a.mu.Lock()
			delete(a.builds, id)
			a.mu.Unlock()
			cancel()
			tel.buildsRunning.Add(ctx, -1)
			finish(span, succeeded)
			tel.buildDuration.Record(ctx, since(started), metric.WithAttributes(attribute.String("aduana.build.kind", kind), outcome(succeeded)))
		}()
		start(buildCtx, func(u *agentv1.BuildUpdate) {
			if u.Phase == "succeeded" {
				succeeded = true
			}
			// Sent over the connection's context, so a stopped build still reports, and
			// named with the build's trace, so the platform deploys within it.
			if err := a.send(ctx, &agentv1.AgentMessage{Traceparent: within, Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: u}}); err != nil {
				slog.WarnContext(buildCtx, "reporting build", "error", err)
			}
		})
	}()
}

// stopBuild cancels a build someone stopped. Following it ends first, so no new Job is
// created, then its Job is deleted, which also covers a build started before the agent
// last reconnected.
func (a *agent) stopBuild(ctx context.Context, id string) {
	a.mu.Lock()
	cancel := a.builds[id]
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if err := build.Stop(ctx, a.kube.Typed, id); err != nil {
		slog.WarnContext(ctx, "stopping build", "build", id, "error", err)
		return
	}
	slog.InfoContext(ctx, "stopped build", "build", id)
}

// maxQueries is how many telemetry queries run at once. More wait their turn, so a busy
// Observability view can't crowd out deploys on the one connection.
const maxQueries = 8

// handleQuery runs one of the platform's queries against the cluster's telemetry store
// and sends the answer back.
func (a *agent) handleQuery(ctx context.Context, m *agentv1.TelemetryQuery, traceparent string) {
	p, err := bundle.VerifyQuery(a.id, m, time.Now())
	if err != nil {
		slog.ErrorContext(ctx, "refusing telemetry query", "error", err)
		return
	}
	go func() {
		select {
		case a.queries <- struct{}{}:
			defer func() { <-a.queries }()
		case <-ctx.Done():
			return
		}
		// The platform asks these all day for its alerts, outside any trace. Those are only
		// timed: there is a span only when someone's request waits for the answer.
		started := time.Now()
		ctx := ctx
		span := trace.SpanFromContext(ctx)
		if traceparent != "" {
			ctx, span = tel.work(ctx, traceparent, "telemetry query")
		}
		res := telemetry.Run(ctx, a.kube.Typed, p)
		finish(span, res.Ok)
		tel.queryDuration.Record(ctx, since(started), metric.WithAttributes(outcome(res.Ok)))
		if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryResult{TelemetryResult: res}}); err != nil {
			slog.WarnContext(ctx, "answering telemetry query", "error", err)
		}
	}()
}

func (a *agent) handleScan(ctx context.Context, m *agentv1.StartScan, traceparent string) {
	p, secrets, err := bundle.VerifyScan(a.id, m)
	if err != nil {
		slog.ErrorContext(ctx, "refusing scan", "error", err)
		return
	}
	if !a.followScan(p.ScanId) {
		return
	}
	slog.InfoContext(ctx, "starting scan", "scan", p.ScanId, "image", p.Image)
	go func() {
		defer a.scanDone(p.ScanId)
		started := time.Now()
		ctx, span := tel.work(ctx, traceparent, "scan", attribute.String("aduana.scan.id", p.ScanId))
		r := build.RunScan(ctx, a.kube.Typed, p, secrets)
		// An agent that is stopping has no result to give: the scan's Job runs on, and the
		// platform sends the scan to the agent that leads next, which follows it.
		if ctx.Err() != nil {
			slog.InfoContext(ctx, "leaving a scan to the next agent", "scan", p.ScanId)
			finish(span, false)
			return
		}
		ok := r.Phase == "succeeded"
		tel.scanDuration.Record(ctx, since(started), metric.WithAttributes(outcome(ok)))
		slog.InfoContext(ctx, "scan finished", "scan", p.ScanId, "phase", r.Phase, "message", r.Message)
		// Sent before the span ends, so the result names it.
		if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ScanResult{ScanResult: r}}); err != nil {
			slog.WarnContext(ctx, "reporting scan", "error", err)
		}
		finish(span, ok)
	}()
}

// followScan notes that a scan is being followed and says whether it's new. The platform
// sends the scans it has no answer to whenever the agent connects, and after a short
// disconnection those are still being followed here.
func (a *agent) followScan(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.scans[id] {
		return false
	}
	if a.scans == nil {
		a.scans = map[string]bool{}
	}
	a.scans[id] = true
	return true
}

func (a *agent) scanDone(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.scans, id)
}

func (a *agent) report(ctx context.Context, res *agentv1.ApplyResult) {
	err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: res}})
	if err != nil {
		slog.WarnContext(ctx, "reporting result", "error", err)
	}
}

// resolveImage pins a reference to a digest. The agent does this because only the cluster
// is sure to reach the registry.
func resolveImage(ctx context.Context, image string) (string, error) {
	if strings.Contains(image, "@sha256:") {
		return image, nil
	}
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	digest, err := crane.Digest(image, crane.WithContext(ctx))
	if err != nil {
		return "", err
	}
	ref, err := name.ParseReference(image)
	if err != nil {
		return "", err
	}
	return ref.Context().Name() + "@" + digest, nil
}
