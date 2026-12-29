package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/store"
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
)

const agentChannel = "aduana_agent"

// agentEvent crosses replicas through Postgres, because the replica that handled a
// deploy may not be the one holding that agent's connection.
type agentEvent struct {
	Cluster  uuid.UUID `json:"c"`
	Env      uuid.UUID `json:"e,omitempty"` // Set alone: tells canvases on this Environment to refresh
	Revoke   bool      `json:"x,omitempty"`
	Scope    string    `json:"s,omitempty"`
	Revision int64     `json:"r,omitempty"`
	// StopBuild names a build someone stopped, for the agent running it to cancel.
	StopBuild string `json:"b,omitempty"`
	// Trace is the trace of whoever made the new revision, as a traceparent value, so the
	// agent applies it within that trace. notifyAgent fills it in.
	Trace string `json:"t,omitempty"`
}

// notifyAgent queues an event. It is delivered when the surrounding transaction commits,
// so an agent is never told about a bundle that was rolled back.
func notifyAgent(ctx context.Context, q *store.Queries, ev agentEvent) error {
	if ev.Scope != "" {
		ev.Trace = obs.Inject(ctx)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return q.NotifyAgent(ctx, string(raw))
}

type agentConn struct {
	ws     *websocket.Conn
	cancel context.CancelFunc
}

// hub tracks the agents connected to this replica.
type hub struct {
	mu    sync.Mutex
	conns map[uuid.UUID]*agentConn
	subs  map[uuid.UUID]map[chan struct{}]struct{}
	logs  map[string]chan *agentv1.LogChunk
	// queries are the telemetry queries waiting for their agent's answer, by query ID.
	queries map[string]chan *agentv1.TelemetryResult
}

func newHub() *hub {
	return &hub{conns: map[uuid.UUID]*agentConn{}, subs: map[uuid.UUID]map[chan struct{}]struct{}{}, logs: map[string]chan *agentv1.LogChunk{}, queries: map[string]chan *agentv1.TelemetryResult{}}
}

// subscribe returns a channel that fires when an Environment changes.
func (h *hub) subscribe(env uuid.UUID) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[env] == nil {
		h.subs[env] = map[chan struct{}]struct{}{}
	}
	h.subs[env][ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs[env], ch)
		if len(h.subs[env]) == 0 {
			delete(h.subs, env)
		}
	}
}

// register makes c the connection for a cluster, closing any older one.
func (h *hub) register(id uuid.UUID, c *agentConn) {
	h.mu.Lock()
	old := h.conns[id]
	h.conns[id] = c
	h.mu.Unlock()
	if old != nil {
		old.cancel()
	}
}

// openLogs registers a viewer. Agents stream to the replica that holds their connection;
// viewers on other replicas reach it through watchPeerLogs.
func (h *hub) openLogs(id string) (<-chan *agentv1.LogChunk, func()) {
	ch := make(chan *agentv1.LogChunk, 256)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs[id] = ch
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.logs, id)
	}
}

// openQuery registers a telemetry query that is about to be sent, and returns where its
// answer will arrive.
func (h *hub) openQuery(id string) (<-chan *agentv1.TelemetryResult, func()) {
	ch := make(chan *agentv1.TelemetryResult, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queries[id] = ch
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.queries, id)
	}
}

// deliverQuery hands an agent's answer to whoever asked. An answer nobody waits for any
// more, because the asker gave up, is dropped.
func (h *hub) deliverQuery(r *agentv1.TelemetryResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case h.queries[r.QueryId] <- r:
	default:
	}
}

// deliverLogs drops lines for a slow viewer rather than holding up the agent's connection.
func (h *hub) deliverLogs(c *agentv1.LogChunk) {
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case h.logs[c.StreamId] <- c:
	default:
	}
}

// holds reports whether the cluster's agent is connected to this replica.
func (h *hub) holds(id uuid.UUID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id] != nil
}

func (h *hub) connected() []uuid.UUID {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]uuid.UUID, 0, len(h.conns))
	for id := range h.conns {
		ids = append(ids, id)
	}
	return ids
}

// send writes a message to a cluster's agent. Callers pass the context of whatever asked,
// often an HTTP request, and that context only decides whether the write starts. Once it
// has, it runs to sendMessage's own limit: the WebSocket library closes the whole
// connection when the context of a write ends, so a person closing a tab at the wrong
// moment would otherwise disconnect their cluster's agent.
func (h *hub) send(ctx context.Context, id uuid.UUID, m *agentv1.ServerMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h.mu.Lock()
	c := h.conns[id]
	h.mu.Unlock()
	if c == nil {
		return errors.New("agent is not connected here")
	}
	return sendMessage(context.WithoutCancel(ctx), c.ws, m)
}

func (h *hub) unregister(id uuid.UUID, c *agentConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[id] == c {
		delete(h.conns, id)
	}
}

func (h *hub) deliver(ctx context.Context, ev agentEvent) {
	if ev.Env != uuid.Nil {
		h.mu.Lock()
		for ch := range h.subs[ev.Env] {
			select {
			case ch <- struct{}{}:
			default: // Already due a refresh.
			}
		}
		h.mu.Unlock()
		return
	}
	h.mu.Lock()
	c := h.conns[ev.Cluster]
	h.mu.Unlock()
	if c == nil {
		return
	}
	if ev.Revoke {
		c.cancel()
		return
	}
	if ev.StopBuild != "" {
		msg := &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StopBuild{StopBuild: &agentv1.StopBuild{BuildId: ev.StopBuild}}}
		if err := sendMessage(ctx, c.ws, msg); err != nil {
			slog.WarnContext(ctx, "agent: stopping a build failed", "cluster", ev.Cluster, "build", ev.StopBuild, "error", err)
		}
		return
	}
	msg := &agentv1.ServerMessage{Traceparent: ev.Trace, Message: &agentv1.ServerMessage_RevisionAvailable{
		RevisionAvailable: &agentv1.RevisionAvailable{Scope: ev.Scope, Revision: ev.Revision},
	}}
	if err := sendMessage(ctx, c.ws, msg); err != nil {
		slog.WarnContext(ctx, "agent: nudge failed", "cluster", ev.Cluster, "error", err)
	}
}

func sendMessage(ctx context.Context, ws *websocket.Conn, m *agentv1.ServerMessage) error {
	// Whatever is sent from inside a trace carries it, so the agent's work joins it.
	if m.Traceparent == "" {
		m.Traceparent = obs.Inject(ctx)
	}
	raw, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return ws.Write(ctx, websocket.MessageBinary, raw)
}

// listen delivers agent events until ctx ends, reconnecting if Postgres goes away.
func (h *hub) listen(ctx context.Context, pool *pgxpool.Pool) {
	for ctx.Err() == nil {
		if err := h.listenOnce(ctx, pool); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "agent: event listener stopped", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (h *hub) listenOnce(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN "+agentChannel); err != nil {
		return err
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var ev agentEvent
		if err := json.Unmarshal([]byte(n.Payload), &ev); err != nil {
			slog.ErrorContext(ctx, "agent: bad event", "error", err)
			continue
		}
		h.deliver(ctx, ev)
	}
}
