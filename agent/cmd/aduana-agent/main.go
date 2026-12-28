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
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/name"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"aduana/agent/internal/apply"
	"aduana/agent/internal/build"
	"aduana/agent/internal/bundle"
	"aduana/agent/internal/capacity"
	"aduana/agent/internal/gateway"
	"aduana/agent/internal/telemetrystatus"
	"aduana/agent/internal/identity"
	"aduana/agent/internal/kube"
	"aduana/agent/internal/logs"
	"aduana/agent/internal/netpol"
	"aduana/agent/internal/status"
	"aduana/agent/internal/telemetry"
	agentv1 "aduana/proto/agent/v1"
)

const (
	version    = "0.20.0"
	maxMessage = 32 << 20
	maxBackoff = 60 * time.Second
	// An unreachable registry must not hold up the rest of a bundle for long.
	resolveTimeout = 10 * time.Second
	fetchRetry     = 30 * time.Second
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("aduana-agent stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	platform := strings.TrimRight(os.Getenv("ADUANA_PLATFORM_URL"), "/")
	if platform == "" {
		return errors.New("ADUANA_PLATFORM_URL is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	k, err := kube.InCluster()
	if err != nil {
		return err
	}
	// Several replicas may run for availability; only the lease holder does anything.
	return lead(ctx, k.Typed, func(ctx context.Context) error { return serve(ctx, platform, k) })
}

// serve is the agent's work while it leads: enroll if needed, then stay connected.
func serve(ctx context.Context, platform string, k *kube.Client) error {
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
	slog.Info("identity ready", "cluster", id.ClusterID)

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
		slog.Warn("retrying", "error", err, "after", wait.Round(time.Millisecond))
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

	queries chan struct{} // Limits how many telemetry queries run at once

	logStreams map[string]context.CancelFunc
	builds     map[string]context.CancelFunc // Builds running now, by id
}

func (a *agent) send(ctx context.Context, m *agentv1.AgentMessage) error {
	a.mu.Lock()
	c := a.conn
	a.mu.Unlock()
	if c == nil {
		return errors.New("not connected")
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
	a.conn, a.pending = ws, map[string]int64{}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.conn = nil
		a.mu.Unlock()
	}()

	// Applying runs apart from reading, so pings keep flowing during a long apply.
	work := make(chan *agentv1.Bundle, 16)
	defer close(work)
	go func() {
		for b := range work {
			a.handleBundle(ctx, b)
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
			slog.Info("connected", "platform", a.platform)
			a.watcher.Reset()
			a.policies.Reset()
			for _, d := range m.Welcome.Desired {
				if err = a.fetch(ctx, d.Scope, d.Revision); err != nil {
					break
				}
			}
		case *agentv1.ServerMessage_RevisionAvailable:
			err = a.fetch(ctx, m.RevisionAvailable.Scope, m.RevisionAvailable.Revision)
		case *agentv1.ServerMessage_Bundle:
			work <- m.Bundle
		case *agentv1.ServerMessage_StreamLogs:
			a.startLogs(ctx, m.StreamLogs)
		case *agentv1.ServerMessage_StopLogs:
			a.stopLogs(m.StopLogs.StreamId)
		case *agentv1.ServerMessage_StartBuild:
			a.handleBuild(ctx, m.StartBuild)
		case *agentv1.ServerMessage_StartRebase:
			a.handleRebase(ctx, m.StartRebase)
		case *agentv1.ServerMessage_StopBuild:
			a.stopBuild(ctx, m.StopBuild.BuildId)
		case *agentv1.ServerMessage_TelemetryQuery:
			a.handleQuery(ctx, m.TelemetryQuery)
		case *agentv1.ServerMessage_StartScan:
			a.handleScan(ctx, m.StartScan)
		case *agentv1.ServerMessage_FetchFailed:
			slog.Warn("bundle unavailable", "scope", m.FetchFailed.Scope, "reason", m.FetchFailed.Reason)
			// The backend may be briefly unable to serve it. Try again rather than wait for a reconnect.
			scope, revision := m.FetchFailed.Scope, m.FetchFailed.Revision
			time.AfterFunc(fetchRetry, func() {
				if err := a.fetch(ctx, scope, revision); err != nil {
					slog.Warn("retrying bundle", "error", err)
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

func (a *agent) fetch(ctx context.Context, scope string, revision int64) error {
	if revision <= a.state.Applied(scope) {
		return nil
	}
	a.mu.Lock()
	a.pending[scope] = revision
	a.mu.Unlock()
	return a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_FetchBundle{
		FetchBundle: &agentv1.FetchBundle{Scope: scope, Revision: revision},
	}})
}

func (a *agent) handleBundle(ctx context.Context, b *agentv1.Bundle) {
	// Read the scope to find what was requested. Nothing here is trusted until Verify
	// has checked the signature and that it matches that request.
	var head agentv1.BundlePayload
	if err := proto.Unmarshal(b.Payload, &head); err != nil {
		slog.Error("refusing bundle", "error", err)
		return
	}
	a.mu.Lock()
	want, asked := a.pending[head.Scope]
	a.mu.Unlock()
	if !asked {
		slog.Error("refusing bundle nobody asked for", "scope", head.Scope)
		return
	}
	// A newer bundle was requested since. Bundles are cumulative, so it covers this one.
	if head.Revision < want {
		slog.Info("skipping superseded bundle", "scope", head.Scope, "revision", head.Revision, "latest", want)
		return
	}
	v, err := bundle.Verify(a.id, b, head.Scope, want, a.state.Applied(head.Scope))
	if err != nil {
		slog.Error("refusing bundle", "scope", head.Scope, "revision", head.Revision, "error", err)
		a.report(ctx, &agentv1.ApplyResult{Scope: head.Scope, Revision: head.Revision, Errors: []*agentv1.ResourceError{
			{Kind: "Bundle", Name: head.Scope, Message: err.Error()},
		}})
		return
	}
	res := apply.Run(ctx, a.kube, v, resolveImage)
	if res.Ok {
		if err := a.state.Record(ctx, head.Scope, head.Revision); err != nil {
			slog.Error("recording revision", "error", err)
		}
	}
	slog.Info("bundle processed", "scope", res.Scope, "revision", res.Revision, "ok", res.Ok, "errors", len(res.Errors))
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

func (a *agent) handleBuild(ctx context.Context, b *agentv1.StartBuild) {
	p, secrets, err := bundle.VerifyBuild(a.id, b)
	if err != nil {
		slog.Error("refusing build", "error", err)
		return
	}
	slog.Info("starting build", "build", p.BuildId, "commit", p.Commit)
	a.runBuild(ctx, p.BuildId, func(buildCtx context.Context, report func(*agentv1.BuildUpdate)) {
		build.Run(buildCtx, a.kube.Typed, p, secrets, report, func(r *agentv1.ScanResult) {
			slog.Info("scan finished", "build", p.BuildId, "phase", r.Phase, "message", r.Message)
			if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ScanResult{ScanResult: r}}); err != nil {
				slog.Warn("reporting scan", "error", err)
			}
		})
	})
}

func (a *agent) handleRebase(ctx context.Context, m *agentv1.StartRebase) {
	p, secrets, err := bundle.VerifyRebase(a.id, m)
	if err != nil {
		slog.Error("refusing base image update", "error", err)
		return
	}
	slog.Info("starting base image update", "build", p.BuildId, "base", p.BaseImage)
	a.runBuild(ctx, p.BuildId, func(buildCtx context.Context, report func(*agentv1.BuildUpdate)) {
		build.Rebase(buildCtx, a.kube.Typed, p, secrets, report)
	})
}

// runBuild follows a build in the background, in a way stopBuild can end.
func (a *agent) runBuild(ctx context.Context, id string, start func(context.Context, func(*agentv1.BuildUpdate))) {
	buildCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.builds == nil {
		a.builds = map[string]context.CancelFunc{}
	}
	a.builds[id] = cancel
	a.mu.Unlock()
	go func() {
		defer func() {
			a.mu.Lock()
			delete(a.builds, id)
			a.mu.Unlock()
			cancel()
		}()
		start(buildCtx, func(u *agentv1.BuildUpdate) {
			if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: u}}); err != nil {
				slog.Warn("reporting build", "error", err)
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
		slog.Warn("stopping build", "build", id, "error", err)
		return
	}
	slog.Info("stopped build", "build", id)
}

// maxQueries is how many telemetry queries run at once. More wait their turn, so a busy
// Observability view can't crowd out deploys on the one connection.
const maxQueries = 8

// handleQuery runs one of the platform's queries against the cluster's telemetry store
// and sends the answer back.
func (a *agent) handleQuery(ctx context.Context, m *agentv1.TelemetryQuery) {
	p, err := bundle.VerifyQuery(a.id, m, time.Now())
	if err != nil {
		slog.Error("refusing telemetry query", "error", err)
		return
	}
	go func() {
		select {
		case a.queries <- struct{}{}:
			defer func() { <-a.queries }()
		case <-ctx.Done():
			return
		}
		res := telemetry.Run(ctx, a.kube.Typed, p)
		if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryResult{TelemetryResult: res}}); err != nil {
			slog.Warn("answering telemetry query", "error", err)
		}
	}()
}

func (a *agent) handleScan(ctx context.Context, m *agentv1.StartScan) {
	p, secrets, err := bundle.VerifyScan(a.id, m)
	if err != nil {
		slog.Error("refusing scan", "error", err)
		return
	}
	slog.Info("starting scan", "scan", p.ScanId, "image", p.Image)
	go func() {
		r := build.RunScan(ctx, a.kube.Typed, p, secrets)
		slog.Info("scan finished", "scan", p.ScanId, "phase", r.Phase, "message", r.Message)
		if err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ScanResult{ScanResult: r}}); err != nil {
			slog.Warn("reporting scan", "error", err)
		}
	}()
}

func (a *agent) report(ctx context.Context, res *agentv1.ApplyResult) {
	err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: res}})
	if err != nil {
		slog.Warn("reporting result", "error", err)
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
