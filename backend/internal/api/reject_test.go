package api

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
)

// requestDeploy asks for a deploy of a new app in an environment that needs approval.
func requestDeploy(e *env, admin, dev *client, c *cluster) (app uuid.UUID, requestPath string) {
	e.t.Helper()
	a := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	dev.must(202, "POST", c.envPath()+"/apps/"+a.ID.String()+"/deploy", map[string]any{})
	return a.ID, c.envPath() + "/requests/" + admin.requests(c.envPath())[0].ID.String()
}

func TestRejectedRequestNeverDeploys(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	app, path := requestDeploy(e, admin, dev, c)

	if r := dev.do("POST", path+"/reject", nil); r.Status != 403 {
		t.Fatalf("developer rejected a request: %d", r.Status)
	}
	// A request is only reachable through its own environment.
	other := e.createProjectEnv(admin, c, "Other")
	id := admin.requests(c.envPath())[0].ID.String()
	for _, action := range []string{"approve", "reject"} {
		if r := admin.do("POST", other+"/requests/"+id+"/"+action, map[string]any{}); r.Status != 404 {
			t.Fatalf("%s through another environment: %d", action, r.Status)
		}
	}

	admin.must(204, "POST", path+"/reject", nil)
	if len(admin.requests(c.envPath())) != 0 {
		t.Fatal("rejected request is still open")
	}
	for _, action := range []string{"approve", "reject"} {
		if r := admin.do("POST", path+"/"+action, map[string]any{}); r.Status != 409 {
			t.Fatalf("%s after a rejection: %d", action, r.Status)
		}
	}
	if e.deployedRevision(app) != nil {
		t.Fatal("rejected change shipped")
	}
	if !hasEvent(admin.audit("&action=deploy."), "deploy.reject", "success") {
		t.Fatal("rejection was not audited")
	}

	// A rejection doesn't block the same change from being asked for again.
	dev.must(202, "POST", c.envPath()+"/apps/"+app.String()+"/deploy", map[string]any{})
	again := c.envPath() + "/requests/" + admin.requests(c.envPath())[0].ID.String()
	admin.must(202, "POST", again+"/approve", map[string]any{})
	if e.deployedRevision(app) == nil {
		t.Fatal("approving the new request didn't deploy")
	}
}

// decideAtOnce sends both decisions while the request's row is locked, so that neither can
// finish before the other has started.
func decideAtOnce(e *env, a, b *client, pathA, pathB string) (int, int) {
	e.t.Helper()
	ctx := context.Background()
	tx, err := e.owner.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT 1 FROM deploy_requests FOR UPDATE"); err != nil {
		e.t.Fatal(err)
	}
	first, second := make(chan int, 1), make(chan int, 1)
	go func() { first <- a.do("POST", pathA, map[string]any{}).Status }()
	go func() { second <- b.do("POST", pathB, map[string]any{}).Status }()
	e.eventually("both decisions waiting", func() bool {
		var n int
		if err := e.super.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname = $1 AND wait_event_type = 'Lock'", e.dbName).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		return n == 2
	})
	if err := tx.Rollback(ctx); err != nil {
		e.t.Fatal(err)
	}
	return <-first, <-second
}

func TestApproveAndRejectAtOnceDecideOnlyOnce(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	platform, _ := e.addUser("platform@test.local", "Platform")
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	app, path := requestDeploy(e, admin, dev, c)

	approved, rejected := decideAtOnce(e, admin, platform, path+"/approve", path+"/reject")
	var status string
	if err := e.app.QueryRow(context.Background(), "SELECT status FROM deploy_requests").Scan(&status); err != nil {
		t.Fatal(err)
	}
	deployed := e.deployedRevision(app) != nil
	switch {
	case approved == 202 && rejected == 409 && status == "approved" && deployed:
	case approved == 409 && rejected == 204 && status == "rejected" && !deployed:
	default:
		t.Fatalf("approve %d, reject %d, status %s, deployed %v", approved, rejected, status, deployed)
	}
}

func TestTwoApprovalsAtOnceDeployOnce(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	platform, _ := e.addUser("platform@test.local", "Platform")
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	_, path := requestDeploy(e, admin, dev, c)

	a, b := decideAtOnce(e, admin, platform, path+"/approve", path+"/approve")
	if a+b != 202+409 {
		t.Fatalf("want one approval to win, got %d and %d", a, b)
	}
	if n := e.count("SELECT count(*) FROM deployments"); n != 1 {
		t.Fatalf("one request deployed %d times", n)
	}
}
