package bench

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	agentv1 "aduana/proto/agent/v1"
)

// These follow the real agent (agent/internal/status): it sends the workloads that changed
// every two seconds, and every workload's usage changes when metrics-server publishes,
// every fifteen.
const (
	agentFlushEvery   = 2 * time.Second
	agentMetricsEvery = 15 * time.Second
	agentReportEvery  = time.Minute
	// telemetryAnswerAfter stands in for ClickHouse: a fixed, small time per query.
	telemetryAnswerAfter = 50 * time.Millisecond
	// Per metrics round, this share of workloads restarts or recovers, so canvases see
	// more than usage numbers move.
	agentFlapShare = 0.005
	agentVersion   = "0.20.0"
)

// emptyAnswer is ClickHouse's JSONCompact for a query that matched nothing.
var emptyAnswer = []byte(`{"meta":[],"data":[],"rows":0}`)

// Tracker remembers when each environment's status last left an agent, so a canvas can
// tell how long the news took to arrive.
type Tracker struct {
	mu   sync.Mutex
	sent map[string]time.Time
}

func NewTracker() *Tracker { return &Tracker{sent: map[string]time.Time{}} }

func (t *Tracker) Sent(env string, at time.Time) {
	t.mu.Lock()
	t.sent[env] = at
	t.mu.Unlock()
}

func (t *Tracker) Last(env string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sent[env]
}

type workload struct {
	id       string
	name     string
	env      string
	cpu, mem int64
	restarts int32
	degraded bool
	dirty    bool
	// flapped says the next report changes the app's state, not only its usage. Canvases
	// are only told of those, so only those are timed.
	flapped bool
}

// Agent stands in for one cluster's aduana-agent. It speaks the real protocol: the signed
// handshake, bundle fetches with their signature checked, apply results, status, usage,
// logs and telemetry answers. It runs nothing.
type Agent struct {
	ClusterID string
	Name      string

	base     string
	signing  ed25519.PrivateKey
	sealPub  *[32]byte
	platform ed25519.PublicKey
	tracker  *Tracker

	mu        sync.Mutex
	workloads []*workload
	applied   map[string]int64 // The revision applied per scope; only applied environments' apps report
	connected bool
	applies   uint64
	drops     uint64

	wmu sync.Mutex // One writer at a time on the connection
	ws  *websocket.Conn
}

func NewAgent(base, name string, tracker *Tracker) (*Agent, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sealPub, _, err := box.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Agent{Name: name, base: base, signing: priv, sealPub: sealPub, tracker: tracker, applied: map[string]int64{}}, nil
}

// Enroll spends the cluster's install token, as the real agent does on first start.
func (a *Agent) Enroll(ctx context.Context, c *caller, token string) error {
	b64 := base64.StdEncoding.EncodeToString
	var out struct {
		ClusterID   string `json:"clusterId"`
		PlatformKey string `json:"platformKey"`
	}
	err := c.do(ctx, "POST", "/agent/enroll", map[string]string{
		"token": token, "signingKey": b64(a.signing.Public().(ed25519.PublicKey)), "sealingKey": b64(a.sealPub[:]), "agentVersion": agentVersion,
	}, &out)
	if err != nil {
		return err
	}
	a.ClusterID = out.ClusterID
	a.platform, err = base64.StdEncoding.DecodeString(out.PlatformKey)
	return err
}

// AddApp tells the agent about an app on its cluster. It reports the app once the app's
// environment has been applied.
func (a *Agent) AddApp(env, id, name string) {
	a.mu.Lock()
	a.workloads = append(a.workloads, &workload{id: id, name: name, env: env, cpu: 20 + mrand.Int64N(180), mem: (60 + mrand.Int64N(240)) << 20})
	a.mu.Unlock()
}

func (a *Agent) Connected() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.connected
}

// Drops is how many times the agent has lost its connection so far.
func (a *Agent) Drops() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.drops
}

// Applies is how many bundles the agent has applied so far.
func (a *Agent) Applies() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.applies
}

// Run keeps the agent connected until ctx ends. A dropped connection is counted and
// dialed again, as the real agent does.
func (a *Agent) Run(ctx context.Context) {
	for ctx.Err() == nil {
		err := a.session(ctx)
		a.mu.Lock()
		a.connected = false
		if ctx.Err() == nil {
			a.drops++
		}
		a.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		_ = err
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (a *Agent) send(ctx context.Context, m *agentv1.AgentMessage) error {
	raw, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	a.wmu.Lock()
	defer a.wmu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return a.ws.Write(ctx, websocket.MessageBinary, raw)
}

func (a *Agent) read(ctx context.Context) (*agentv1.ServerMessage, error) {
	_, raw, err := a.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	m := &agentv1.ServerMessage{}
	return m, proto.Unmarshal(raw, m)
}

func (a *Agent) session(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	dialCtx, stop := context.WithTimeout(ctx, 10*time.Second)
	ws, _, err := websocket.Dial(dialCtx, "ws"+strings.TrimPrefix(a.base, "http")+"/api/v1/agent/connect", nil)
	stop()
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(64 << 20)
	a.ws = ws

	m, err := a.read(ctx)
	if err != nil {
		return err
	}
	nonce := m.GetChallenge().GetNonce()
	sig := ed25519.Sign(a.signing, append(append([]byte("aduana-agent-hello-v1"), nonce...), a.ClusterID...))
	var applied []*agentv1.AppliedRevision
	a.mu.Lock()
	for scope, revision := range a.applied {
		applied = append(applied, &agentv1.AppliedRevision{Scope: scope, Revision: revision})
	}
	a.mu.Unlock()
	err = a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_Hello{Hello: &agentv1.Hello{
		ClusterId: a.ClusterID, Signature: sig, AgentVersion: agentVersion, KubernetesVersion: "v1.33.0", Applied: applied,
		Capabilities: &agentv1.Capabilities{GatewayApi: true, CertManager: true},
	}}})
	if err != nil {
		return err
	}
	if m, err = a.read(ctx); err != nil {
		return err
	}
	welcome := m.GetWelcome()
	if welcome == nil {
		return fmt.Errorf("expected welcome, got %T", m.Message)
	}
	a.mu.Lock()
	a.connected = true
	// A new connection reports everything again, as an agent that just started does.
	for _, w := range a.workloads {
		w.dirty = true
	}
	a.mu.Unlock()
	for _, d := range welcome.Desired {
		if err := a.fetch(ctx, d.Scope, d.Revision); err != nil {
			return err
		}
	}

	go a.every(ctx, agentFlushEvery, func() error { return a.flush(ctx) })
	go a.every(ctx, agentMetricsEvery, func() error { a.newMetrics(); return nil })
	go a.every(ctx, agentReportEvery, func() error { return a.report(ctx) })

	logs := map[string]context.CancelFunc{}
	for {
		m, err := a.read(ctx)
		if err != nil {
			return err
		}
		switch v := m.Message.(type) {
		case *agentv1.ServerMessage_RevisionAvailable:
			err = a.fetch(ctx, v.RevisionAvailable.Scope, v.RevisionAvailable.Revision)
		case *agentv1.ServerMessage_Bundle:
			err = a.apply(ctx, v.Bundle)
		case *agentv1.ServerMessage_TelemetryQuery:
			go a.answer(ctx, v.TelemetryQuery)
		case *agentv1.ServerMessage_StreamLogs:
			logCtx, stop := context.WithCancel(ctx)
			logs[v.StreamLogs.StreamId] = stop
			go a.streamLogs(ctx, logCtx, v.StreamLogs)
		case *agentv1.ServerMessage_StopLogs:
			if stop := logs[v.StopLogs.StreamId]; stop != nil {
				stop()
				delete(logs, v.StopLogs.StreamId)
			}
		}
		if err != nil {
			return err
		}
	}
}

// every runs fn on a ticker that starts at a random point of its period, so ten agents
// don't all report in the same instant.
func (a *Agent) every(ctx context.Context, period time.Duration, fn func() error) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Duration(mrand.Int64N(int64(period)))):
	}
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		if err := fn(); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// fetch asks for a bundle, unless the agent already applied that revision: a reconnect
// costs the real agent no fetches either.
func (a *Agent) fetch(ctx context.Context, scope string, revision int64) error {
	a.mu.Lock()
	have, ok := a.applied[scope]
	a.mu.Unlock()
	if ok && revision <= have {
		return nil
	}
	return a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_FetchBundle{FetchBundle: &agentv1.FetchBundle{Scope: scope, Revision: revision}}})
}

// apply checks the bundle's signature as the real agent does, then reports it applied.
func (a *Agent) apply(ctx context.Context, b *agentv1.Bundle) error {
	sum := sha256.Sum256(b.Payload)
	if !ed25519.Verify(a.platform, append([]byte("aduana-bundle-v1"), sum[:]...), b.Signature) {
		return errors.New("bundle signature did not verify")
	}
	p := &agentv1.BundlePayload{}
	if err := proto.Unmarshal(b.Payload, p); err != nil {
		return err
	}
	err := a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{Scope: p.Scope, Revision: p.Revision, Ok: true}}})
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.applies++
	a.applied[p.Scope] = p.Revision
	for _, w := range a.workloads {
		if w.env == p.Scope {
			w.dirty = true
		}
	}
	a.mu.Unlock()
	return nil
}

func (a *Agent) newMetrics() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.workloads {
		w.cpu = max(1, w.cpu+mrand.Int64N(21)-10)
		w.mem = max(16<<20, w.mem+(mrand.Int64N(9)-4)<<20)
		if mrand.Float64() < agentFlapShare {
			w.degraded = !w.degraded
			if w.degraded {
				w.restarts++
			}
			w.flapped = true
		}
		w.dirty = true
	}
}

func (w *workload) status() *agentv1.WorkloadStatus {
	s := &agentv1.WorkloadStatus{AppId: w.id, Desired: 2, Ready: 2, Updated: 2, Restarts: w.restarts, Phase: "healthy",
		CpuMillicores: &w.cpu, MemoryBytes: &w.mem, CpuRequestMillicores: 200, MemoryLimitBytes: 512 << 20,
		Instances: []*agentv1.Instance{{Name: w.name + "-7c9d8b6f5-x2k4p", State: "ready"}, {Name: w.name + "-7c9d8b6f5-m8q7z", State: "ready", Restarts: w.restarts}}}
	if w.degraded {
		s.Ready, s.Phase, s.Reason, s.Message = 1, "degraded", "CrashLoopBackOff", "back-off restarting failed container"
		s.Instances[1].State, s.Instances[1].Reason = "failed", "CrashLoopBackOff"
	}
	return s
}

func (a *Agent) flush(ctx context.Context) error {
	a.mu.Lock()
	var batch []*agentv1.WorkloadStatus
	envs := map[string]bool{}
	for _, w := range a.workloads {
		if _, ok := a.applied[w.env]; ok && w.dirty {
			batch = append(batch, w.status())
			if w.flapped {
				envs[w.env] = true
			}
			w.dirty, w.flapped = false, false
		}
	}
	a.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	now := time.Now()
	for env := range envs {
		a.tracker.Sent(env, now)
	}
	return a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{Workloads: batch}}})
}

// report is what the real agent sends every minute about the cluster as a whole.
func (a *Agent) report(ctx context.Context) error {
	a.mu.Lock()
	pods := int32(len(a.workloads) * 2)
	a.mu.Unlock()
	cpu, mem := int64(pods)*150, int64(pods)*(200<<20)
	msgs := []*agentv1.AgentMessage{
		{Message: &agentv1.AgentMessage_ClusterUsage{ClusterUsage: &agentv1.ClusterUsage{Nodes: 12, ReadyNodes: 12, Pods: pods,
			CpuAllocatableMillicores: 12 * 16000, MemoryAllocatableBytes: 12 * (64 << 30),
			CpuRequestedMillicores: int64(pods) * 200, MemoryRequestedBytes: int64(pods) * (256 << 20), CpuUsedMillicores: &cpu, MemoryUsedBytes: &mem}}},
		{Message: &agentv1.AgentMessage_GatewayStatus{GatewayStatus: &agentv1.GatewayStatus{Found: true, Programmed: true, Reason: "Programmed",
			Addresses: []*agentv1.GatewayAddress{{Type: "IPAddress", Value: "203.0.113.10"}}}}},
		{Message: &agentv1.AgentMessage_TelemetryStatus{TelemetryStatus: &agentv1.TelemetryStatus{Found: true, Desired: 12, Ready: 12, Updated: 12, Available: 12}}},
	}
	for _, m := range msgs {
		if err := a.send(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

func (a *Agent) answer(ctx context.Context, q *agentv1.TelemetryQuery) {
	sum := sha256.Sum256(q.Payload)
	p := &agentv1.TelemetryQueryPayload{}
	res := &agentv1.TelemetryResult{}
	if !ed25519.Verify(a.platform, append([]byte("aduana-query-v1"), sum[:]...), q.Signature) || proto.Unmarshal(q.Payload, p) != nil || p.ClusterId != a.ClusterID {
		res.QueryId, res.Error = p.QueryId, "refused"
	} else {
		select {
		case <-ctx.Done():
			return
		case <-time.After(telemetryAnswerAfter):
		}
		res.QueryId, res.Ok, res.Body = p.QueryId, true, emptyAnswer
	}
	_ = a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryResult{TelemetryResult: res}})
}

// streamLogs sends recent lines at once and then a few a second, like a chatty app, until
// stream ends. Lines are written under the connection's context, never the stream's: the
// WebSocket library closes the whole connection when the context of a write is cancelled,
// so a viewer leaving would otherwise take the agent down with it.
func (a *Agent) streamLogs(ctx, stream context.Context, req *agentv1.StreamLogs) {
	line := func(i int) error {
		if err := stream.Err(); err != nil {
			return err
		}
		now := time.Now().UTC()
		return a.send(ctx, &agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: &agentv1.LogChunk{
			StreamId: req.StreamId, Instance: "bench-7c9d8b6f5-x2k4p", Time: now.Format(time.RFC3339Nano),
			Text: fmt.Sprintf(`{"level":"info","msg":"handled request","path":"/orders/%d","status":200,"ms":%d}`, i, 3+i%40),
		}}})
	}
	for i := range 20 {
		if line(i) != nil {
			return
		}
	}
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for i := 20; ; i++ {
		select {
		case <-stream.Done():
			return
		case <-t.C:
			if line(i) != nil {
				return
			}
		}
	}
}
