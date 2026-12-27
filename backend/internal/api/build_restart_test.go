package api

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
)

// Restarting a build stops the old one, and whatever the old one still reports is ignored.
func TestRestartingARunningBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	old, _ := s.agent.readBuild()

	reader, readerID := e.addUser("reader@test.local")
	e.addTeam(admin, "Readers", []uuid.UUID{s.Project.ID}, readerID, "app:read")
	restart := s.appPath + "/builds/" + old.BuildId + "/restart"
	if r := reader.do("POST", restart, nil); r.Status != 403 {
		t.Fatalf("restarted without app:deploy: %d", r.Status)
	}
	other := e.createApp(admin, s.cluster, "other", render.AppSpec{Image: "nginx:1"})
	if r := admin.do("POST", s.envPath()+"/apps/"+other.ID.String()+"/builds/"+old.BuildId+"/restart", nil); r.Status != 404 {
		t.Fatalf("restarted through another app: %d", r.Status)
	}
	if n := len(e.builds(s.app)); n != 1 {
		t.Fatalf("refused restarts left %d builds", n)
	}

	admin.must(202, "POST", restart, nil)
	builds := e.builds(s.app)
	if len(builds) != 2 || builds[0].Status != "failed" || builds[1].Status != "queued" || builds[1].Commit != old.Commit {
		t.Fatalf("builds after a restart: %+v", builds)
	}
	for stopped := false; !stopped; {
		if m := s.agent.mustRead().GetStopBuild(); m != nil {
			stopped = m.BuildId == old.BuildId
		}
	}

	// The old build finishes anyway: its image must not ship.
	s.agent.finishBuild(old.BuildId, "sha256:"+strings.Repeat("b", 64))
	time.Sleep(200 * time.Millisecond)
	if e.deployedRevision(s.app) != nil || e.builds(s.app)[0].Status != "failed" {
		t.Fatal("a stopped build shipped")
	}

	e.tick()
	fresh, _ := s.agent.readBuild()
	if fresh.BuildId != builds[1].ID.String() || fresh.Commit != old.Commit {
		t.Fatalf("restarted build: %+v", fresh)
	}
	s.agent.finishBuild(fresh.BuildId, "sha256:"+strings.Repeat("c", 64))
	e.eventually("restarted build deployed", func() bool { return e.deployedRevision(s.app) != nil })
	// The agent's reports are handled in order, so by now the old build's was.
	if e.count("SELECT count(*) FROM apps WHERE id = $1 AND deployed_revision = 2", s.app) != 1 || e.builds(s.app)[0].Status != "failed" {
		t.Fatal("a stopped build shipped")
	}
	if e.count("SELECT count(*) FROM audit_events WHERE action = 'build.succeeded' AND target_id = $1", old.BuildId) != 0 {
		t.Fatal("the late result was recorded as a success")
	}
	if !hasEvent(admin.audit("&action=build."), "build.restart", "success") {
		t.Fatal("restart was not audited")
	}
}
