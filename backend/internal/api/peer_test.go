package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aduana/backend/internal/config"
	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

// replica starts a second backend on the same database and master key, as another pod would.
func (e *env) replica(peerURL string) *httptest.Server {
	cfg := e.srv.cfg
	cfg.PeerURL = peerURL
	srv := New(cfg, e.app, e.rec, e.jobs, e.srv.keys)
	ts := httptest.NewServer(srv.Handler())
	e.t.Cleanup(func() {
		close(srv.done)
		ts.CloseClientConnections()
		ts.Close()
	})
	return ts
}

func TestLogsAreForwardedFromTheReplicaHoldingTheAgent(t *testing.T) {
	e := newEnv(t)
	peerA := httptest.NewServer(e.srv.PeerHandler())
	t.Cleanup(peerA.Close)
	e.srv.cfg.PeerURL = peerA.URL // Replica A holds the agent.
	b := e.replica("http://replica-b.invalid")

	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})

	// The viewer lands on replica B, which has no agent connection.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", b.URL+"/api/v1"+c.envPath()+"/apps/"+app.ID.String()+"/logs", nil)
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	start := agent.mustRead().GetStreamLogs()
	if start == nil || start.AppId != app.ID.String() {
		t.Fatalf("start: %v", start)
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: &agentv1.LogChunk{StreamId: start.StreamId, Instance: "p1", Text: "hello via A\n"}}})
	buf := make([]byte, 256)
	n, _ := res.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "hello via A") {
		t.Fatalf("got %q", buf[:n])
	}
	cancel()
	if m := agent.mustRead(); m.GetStopLogs() == nil {
		t.Fatalf("viewer left but the agent wasn't told: %v", m)
	}
}

func TestPeerEndpointNeedsASignedRequest(t *testing.T) {
	e := newEnv(t)
	peer := httptest.NewServer(e.srv.PeerHandler())
	t.Cleanup(peer.Close)
	query := "cluster=00000000-0000-0000-0000-000000000001&app=00000000-0000-0000-0000-000000000002"
	get := func(token string) int {
		req, _ := http.NewRequest("GET", peer.URL+peerLogsPath+"?"+query, nil)
		if token != "" {
			req.Header.Set(peerHeader, token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if s := get(""); s != 401 {
		t.Fatalf("unsigned: %d", s)
	}
	if s := get(e.srv.keys.PeerToken(peerRequest("GET", peerLogsPath, query), time.Now().Add(-2*time.Minute))); s != 401 {
		t.Fatalf("stale: %d", s)
	}
	if s := get(e.srv.keys.PeerToken(peerRequest("GET", peerLogsPath, "cluster=x"), time.Now())); s != 401 {
		t.Fatalf("other request: %d", s)
	}
	if s := get(e.srv.keys.PeerToken(peerRequest("GET", peerLogsPath, query), time.Now())); s != 404 {
		t.Fatalf("signed, agent elsewhere: %d", s)
	}
}

func TestOwnerIsClearedWhenTheAgentLeaves(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.PeerURL = "http://replica-a.invalid" })
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e.eventually("owner recorded", func() bool {
		owner, err := e.srv.q.GetAgentOwner(ctx, c.ID)
		return err == nil && owner == "http://replica-a.invalid"
	})
	agent.ws.CloseNow()
	e.eventually("owner cleared", func() bool {
		_, err := e.srv.q.GetAgentOwner(ctx, c.ID)
		return err != nil
	})
}
