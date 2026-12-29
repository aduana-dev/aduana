package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/outbound"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// Live logs travel over the agent's connection, which only one replica holds. A viewer on
// any other replica is served by forwarding: that replica asks the holder, found in
// agent_owners, to stream the lines on to it.

const (
	peerHeader   = "X-Aduana-Peer"
	peerLogsPath = "/peer/v1/logs"
	logTailLines = 200
)

var errUnreachable = errors.New("this environment's cluster isn't connected right now")

type logLine struct {
	Instance string `json:"instance"`
	Text     string `json:"text"`
	Time     string `json:"time"`
}

// claimAgent records that this replica holds the cluster's agent connection.
func (s *Server) claimAgent(ctx context.Context, cluster, conn uuid.UUID) {
	if s.cfg.PeerURL == "" {
		return
	}
	if err := s.q.SetAgentOwner(ctx, store.SetAgentOwnerParams{ClusterID: cluster, PeerUrl: s.cfg.PeerURL, ConnID: conn}); err != nil {
		slog.WarnContext(ctx, "agent: recording owner", "cluster", cluster, "error", err)
	}
}

// releaseAgent forgets the claim, unless the agent has already reconnected elsewhere.
func (s *Server) releaseAgent(ctx context.Context, cluster, conn uuid.UUID) {
	if s.cfg.PeerURL == "" {
		return
	}
	if err := s.q.ClearAgentOwner(context.WithoutCancel(ctx), store.ClearAgentOwnerParams{ClusterID: cluster, ConnID: conn}); err != nil {
		slog.WarnContext(ctx, "agent: clearing owner", "cluster", cluster, "error", err)
	}
}

// watchLogs streams an app's logs until ctx ends. The channel closes when the stream does.
func (s *Server) watchLogs(ctx context.Context, cluster, app uuid.UUID) (<-chan logLine, error) {
	if s.hub.holds(cluster) {
		return s.watchLocalLogs(ctx, cluster, app)
	}
	if s.cfg.PeerURL == "" {
		return nil, errUnreachable
	}
	return s.watchPeerLogs(ctx, cluster, app)
}

func (s *Server) watchLocalLogs(ctx context.Context, cluster, app uuid.UUID) (<-chan logLine, error) {
	stream := uuid.NewString()
	chunks, closeStream := s.hub.openLogs(stream)
	start := &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StreamLogs{StreamLogs: &agentv1.StreamLogs{StreamId: stream, AppId: app.String(), TailLines: logTailLines}}}
	if err := s.hub.send(ctx, cluster, start); err != nil {
		closeStream()
		return nil, errUnreachable
	}
	out := make(chan logLine, 256)
	go func() {
		defer close(out)
		defer closeStream()
		defer func() {
			stop := &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StopLogs{StopLogs: &agentv1.StopLogs{StreamId: stream}}}
			_ = s.hub.send(context.WithoutCancel(ctx), cluster, stop) // Gone already means stopped.
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.done:
				return
			case c := <-chunks:
				select {
				// Masked here, so lines forwarded to another replica are masked too.
				case out <- logLine{Instance: c.Instance, Text: s.maskLog(ctx, c.Text), Time: c.Time}:
				default: // A slow viewer loses lines rather than holding up the agent.
				}
			}
		}
	}()
	return out, nil
}

func (s *Server) watchPeerLogs(ctx context.Context, cluster, app uuid.UUID) (<-chan logLine, error) {
	owner, err := s.q.GetAgentOwner(ctx, cluster)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errUnreachable
	}
	if err != nil {
		return nil, err
	}
	query := url.Values{"cluster": {cluster.String()}, "app": {app.String()}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, owner+peerLogsPath+"?"+query, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(peerHeader, s.keys.PeerToken(peerRequest(http.MethodGet, peerLogsPath, query), time.Now()))
	resp, err := peerClient.Do(req)
	if err != nil {
		slog.WarnContext(ctx, "logs: forwarding failed", "cluster", cluster, "peer", owner, "error", err)
		return nil, errUnreachable
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		slog.WarnContext(ctx, "logs: peer refused", "cluster", cluster, "peer", owner, "status", resp.StatusCode)
		return nil, errUnreachable
	}
	out := make(chan logLine, 256)
	go func() {
		defer close(out)
		defer resp.Body.Close()
		lines := bufio.NewScanner(resp.Body)
		lines.Buffer(make([]byte, 64<<10), maxAgentMessage)
		for lines.Scan() {
			var l logLine
			if len(lines.Bytes()) == 0 || json.Unmarshal(lines.Bytes(), &l) != nil {
				continue // A keep-alive.
			}
			select {
			case out <- l:
			default: // As on the holder, a slow viewer loses lines.
			}
		}
	}()
	return out, nil
}

// peerClient has no overall timeout, because a log stream lasts as long as someone watches.
var peerClient = &http.Client{Transport: outbound.Transport(&http.Transport{
	Proxy: nil, ResponseHeaderTimeout: 15 * time.Second, IdleConnTimeout: time.Minute,
}, outbound.Replica)}

func peerRequest(method, path, query string) string {
	return method + " " + path + "?" + query
}

// PeerHandler serves other replicas. It is listened on apart from the public API and only
// answers requests signed with a key derived from the master key.
func (s *Server) PeerHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+peerLogsPath, s.peerLogs)
	mux.HandleFunc("POST "+peerQueryPath, s.peerTelemetryQuery)
	return mux
}

// peerLogs streams logs from an agent connected here, as JSON lines. It never forwards
// again, so a stale owner record can't make replicas call each other in a loop.
func (s *Server) peerLogs(w http.ResponseWriter, r *http.Request) {
	if !s.keys.CheckPeerToken(r.Header.Get(peerHeader), peerRequest(r.Method, r.URL.Path, r.URL.RawQuery), time.Now()) {
		http.Error(w, "not authorized", http.StatusUnauthorized)
		return
	}
	cluster, err1 := uuid.Parse(r.URL.Query().Get("cluster"))
	app, err2 := uuid.Parse(r.URL.Query().Get("app"))
	if errors.Join(err1, err2) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	ctx := r.Context()
	if !s.hub.holds(cluster) {
		http.Error(w, "agent is not connected here", http.StatusNotFound)
		return
	}
	lines, err := s.watchLocalLogs(ctx, cluster, app)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	keepAlive := time.NewTicker(25 * time.Second)
	defer keepAlive.Stop()
	enc := json.NewEncoder(w)
	for {
		select {
		case <-ctx.Done():
			return
		case l, ok := <-lines:
			if !ok {
				return
			}
			if enc.Encode(l) != nil {
				return
			}
		case <-keepAlive.C:
			fmt.Fprint(w, "\n")
		}
		flusher.Flush()
	}
}
