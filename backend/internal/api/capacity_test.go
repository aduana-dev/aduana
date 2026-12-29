package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

// These keep the two changes the capacity benchmark led to (docs: operator/deployment/sizing).

// A busy app's CPU and memory readings change every few seconds. Telling canvases about
// each one made every canvas on a cluster read its apps again at the same moment.
func TestUsageAloneDoesNotWakeCanvases(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	events, stop := e.srv.hub.subscribe(c.Env.ID)
	defer stop()
	woken := func(within time.Duration) bool {
		select {
		case <-events:
			return true
		case <-time.After(within):
			return false
		}
	}
	report := func(ready int32, phase string, cpu int64, restarts int32) {
		mem := cpu << 20
		agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{
			Workloads: []*agentv1.WorkloadStatus{{AppId: app.ID.String(), Desired: 1, Ready: ready, Updated: 1, Phase: phase, CpuMillicores: &cpu, MemoryBytes: &mem,
				Instances: []*agentv1.Instance{{Name: "web-1", State: "ready", Restarts: restarts}}}},
		}}})
	}
	stored := func() (cpu int64) {
		if err := e.app.QueryRow(context.Background(), "SELECT cpu_millicores FROM workload_status WHERE app_id = $1", app.ID).Scan(&cpu); err != nil {
			t.Fatal(err)
		}
		return cpu
	}

	report(1, "healthy", 10, 0)
	if !woken(3 * time.Second) {
		t.Fatal("the app's first status didn't reach the canvas")
	}
	report(1, "healthy", 25, 0)
	if woken(700 * time.Millisecond) {
		t.Fatal("a usage reading alone woke the canvas")
	}
	if got := stored(); got != 25 {
		t.Fatalf("the usage reading wasn't stored: cpu is %d", got)
	}
	// Anything a canvas shows as state still arrives at once: the phase, and an instance's restarts.
	report(0, "degraded", 25, 0)
	if !woken(3 * time.Second) {
		t.Fatal("a change of phase didn't reach the canvas")
	}
	report(0, "degraded", 25, 1)
	if !woken(3 * time.Second) {
		t.Fatal("an instance's restart didn't reach the canvas")
	}
}

// The projects list read every app of the installation for every caller, and every MCP
// tool call asked for it only to find a project by name.
func TestProjectsListReadsOnlyWhatItNeeds(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	otherPath := e.createProjectEnv(admin, c, "Billing")
	other := uuid.MustParse(strings.Split(otherPath, "/")[2])
	admin.must(201, "POST", otherPath+"/apps", createAppRequest{Name: "ledger", Spec: render.AppSpec{Image: "nginx:1"}})

	ctx := context.Background()
	rows, err := e.srv.q.ProjectsOverview(ctx, []uuid.UUID{c.Project.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ProjectID != c.Project.ID || *rows[0].AppName != "web" {
		t.Fatalf("asked for one project's apps, got %+v", rows)
	}
	activity, err := e.srv.q.ProjectsLastActivity(ctx, []uuid.UUID{other})
	if err != nil {
		t.Fatal(err)
	}
	if len(activity) != 1 || activity[0].ProjectID != other {
		t.Fatalf("asked for one project's activity, got %+v", activity)
	}

	type listed struct {
		Projects []struct {
			Name         string `json:"name"`
			Environments []struct {
				Apps []struct{ Name string } `json:"apps"`
			} `json:"environments"`
		} `json:"projects"`
	}
	var full, names listed
	admin.must(200, "GET", "/projects", nil).json(t, &full)
	admin.must(200, "GET", "/projects?overview=false", nil).json(t, &names)
	if len(full.Projects) != 2 || len(names.Projects) != 2 {
		t.Fatalf("listed %d and %d projects, want 2 and 2", len(full.Projects), len(names.Projects))
	}
	for i := range full.Projects {
		if len(full.Projects[i].Environments) != 1 || len(full.Projects[i].Environments[0].Apps) != 1 {
			t.Errorf("%s: the full list should hold its environment and app: %+v", full.Projects[i].Name, full.Projects[i])
		}
		if len(names.Projects[i].Environments) != 0 {
			t.Errorf("%s: overview=false still read its environments", names.Projects[i].Name)
		}
	}

	// Someone who sees one project gets that one, with its apps.
	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Shop team", []uuid.UUID{c.Project.ID}, devID, "app:read")
	var mine listed
	dev.must(200, "GET", "/projects", nil).json(t, &mine)
	if len(mine.Projects) != 1 || mine.Projects[0].Name != "Shop" || len(mine.Projects[0].Environments) != 1 {
		t.Fatalf("a member of one project's team sees %+v", mine.Projects)
	}
}

// Storing a status report can take seconds under load. While the connection's read loop did
// that itself, the cluster's telemetry answers, its log lines and the keep-alive's answer
// all waited behind it.
func TestSlowStatusDoesNotHoldUpTheAgentsOtherMessages(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	status := func(ready int32, phase string) *agentv1.AgentMessage {
		return &agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{
			Workloads: []*agentv1.WorkloadStatus{{AppId: app.ID.String(), Desired: 1, Ready: ready, Updated: 1, Phase: phase}},
		}}}
	}

	// Nothing can be written to the table, so the report's handler waits, as it would
	// behind a busy database.
	lock, err := e.super.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, "LOCK TABLE workload_status IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	agent.send(status(0, "progressing"))
	agent.send(status(1, "healthy"))
	time.Sleep(300 * time.Millisecond) // The first report is in its handler by now

	answer, done := e.srv.hub.openQuery("q-1")
	defer done()
	lines, closeLogs := e.srv.hub.openLogs("s-1")
	defer closeLogs()
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryResult{TelemetryResult: &agentv1.TelemetryResult{QueryId: "q-1", Ok: true}}})
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: &agentv1.LogChunk{StreamId: "s-1", Text: "hello"}}})
	select {
	case <-answer:
	case <-time.After(3 * time.Second):
		t.Fatal("a telemetry answer waited behind a status report that was still being stored")
	}
	select {
	case <-lines:
	case <-time.After(3 * time.Second):
		t.Fatal("a log line waited behind a status report that was still being stored")
	}

	// The reports themselves are still stored in the order they were sent.
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	e.eventually("both reports stored, the later one last", func() bool {
		var phase string
		_ = e.app.QueryRow(ctx, "SELECT phase FROM workload_status WHERE app_id = $1", app.ID).Scan(&phase)
		return phase == "healthy"
	})
	time.Sleep(200 * time.Millisecond)
	var phase string
	if err := e.app.QueryRow(ctx, "SELECT phase FROM workload_status WHERE app_id = $1", app.ID).Scan(&phase); err != nil || phase != "healthy" {
		t.Fatalf("the reports were stored out of order: phase is %q (%v)", phase, err)
	}
}

// Messages to an agent are sent on behalf of HTTP requests. The WebSocket library closes a
// connection when the context of a write on it ends, so a request cancelled at the wrong
// moment disconnected its cluster's agent.
func TestACancelledRequestDoesNotDisconnectTheAgent(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	stop := func(id string) *agentv1.ServerMessage {
		return &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StopLogs{StopLogs: &agentv1.StopLogs{StreamId: id}}}
	}
	// Whether a write with an ended context closed the connection was a matter of timing,
	// so once proves nothing.
	for range 50 {
		if err := e.srv.hub.send(gone, c.ID, stop("from a request that ended")); err == nil {
			t.Fatal("a message was sent for a request that had already ended")
		}
	}
	if err := e.srv.hub.send(context.Background(), c.ID, stop("still here")); err != nil {
		t.Fatalf("the agent's connection didn't survive: %v", err)
	}
	m, err := agent.read()
	if err != nil {
		t.Fatalf("the agent's connection didn't survive: %v", err)
	}
	if got := m.GetStopLogs().GetStreamId(); got != "still here" {
		t.Fatalf("the agent received %q", got)
	}

	// A request that ends while its message is being written doesn't end the write either.
	live, end := context.WithCancel(context.Background())
	sent := make(chan error, 1)
	go func() { sent <- e.srv.hub.send(live, c.ID, stop("mid-write")) }()
	end()
	if err := <-sent; err != nil && err != context.Canceled {
		t.Fatalf("sending: %v", err)
	}
	if err := e.srv.hub.send(context.Background(), c.ID, stop("after")); err != nil {
		t.Fatalf("the agent's connection didn't survive a request ending mid-write: %v", err)
	}
}
