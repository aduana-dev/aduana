package api

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

type heldList struct {
	Held []heldView `json:"held"`
}

func (e *env) heldNow(c *client, envPath string) []heldView {
	e.t.Helper()
	var list heldList
	c.must(200, "GET", envPath+"/changes", nil).json(e.t, &list)
	return list.Held
}

func pinned(app, digit string) string {
	return "ghcr.io/acme/" + app + "@sha256:" + strings.Repeat(digit, 64)
}

// Pressing Deploy once is enough: everything asked for goes out together when the last scan
// passes, and what was changed on other apps since isn't swept along.
func TestAHeldDeployShipsExactlyWhatWasAskedFor(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, _ := gateSetup(t, e, admin, pinned("api", "1"))
	web := e.createApp(admin, c, "web", render.AppSpec{Image: pinned("web", "2")})
	other := e.createApp(admin, c, "other", render.AppSpec{Image: pinned("other", "3")})
	gateOff(admin, c.envPath()+"/apps/"+other.ID.String())
	admin.must(202, "POST", c.envPath()+"/apps/"+other.ID.String()+"/deploy", nil)
	e.trivyReports(cleanReport)

	if names := held(t, admin.do("POST", c.envPath()+"/deploy", map[string]any{"message": "first release"})); len(names) != 2 {
		t.Fatalf("waits for %v", names)
	}
	list := e.heldNow(admin, c.envPath())
	if len(list) != 1 || list[0].Status != "waiting" || len(list[0].Apps) != 2 || list[0].RequestedBy == nil || *list[0].RequestedBy != adminEmail {
		t.Fatalf("held: %+v", list)
	}
	admin.must(204, "PUT", c.envPath()+"/apps/"+other.ID.String(), updateAppRequest{Spec: render.AppSpec{Image: pinned("other", "3"), Variables: map[string]string{"LATER": "1"}}})

	e.scanAs(agent, nil)
	if n := e.count("SELECT count(*) FROM deployments WHERE message = 'first release'"); n != 0 {
		t.Fatal("deployed part of it before every scan was done")
	}
	e.scanAs(agent, nil)
	if n := e.count("SELECT count(*) FROM deployments WHERE message = 'first release'"); n != 2 {
		t.Fatalf("deployments: %d", n)
	}
	if app, _ := e.appState(web.ID); app.DeployedRevision == nil {
		t.Fatal("web isn't deployed")
	}
	if app, _ := e.appState(other.ID); *app.DeployedRevision == app.LatestRevision {
		t.Fatal("shipped a change saved after the deploy was asked for")
	}
	if len(e.heldNow(admin, c.envPath())) != 0 {
		t.Fatal("still held")
	}
	if !hasEvent(admin.audit("&action=deploy.hold"), "deploy.hold", "success") || !hasEvent(admin.audit("&action=deploy.release"), "deploy.release", "success") {
		t.Fatal("not audited")
	}
}

func TestAHeldDeployIsCancelledWhenItsAppChanges(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, appPath := gateSetup(t, e, admin, pinned("api", "1"))
	e.trivyReports(cleanReport)
	held(t, admin.do("POST", appPath+"/deploy", nil))
	admin.must(204, "PUT", appPath, updateAppRequest{Spec: render.AppSpec{Image: pinned("api", "1"), Variables: map[string]string{"A": "1"}}})
	if len(e.heldNow(admin, c.envPath())) != 0 {
		t.Fatal("shown as waiting, although it won't go out")
	}
	e.scanAs(agent, nil)
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatal("deployed something nobody asked for")
	}
	if n := e.count("SELECT count(*) FROM held_deploys WHERE status = 'cancelled'"); n != 1 {
		t.Fatal("not cancelled")
	}
	// The image is scanned now, so the next one goes straight out.
	admin.must(202, "POST", appPath+"/deploy", nil)
	if n := e.count("SELECT count(*) FROM deployments"); n != 1 {
		t.Fatalf("deployments: %d", n)
	}
}

func TestAHeldDeployTheGateBlocksSaysWhy(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, appPath := gateSetup(t, e, admin, pinned("api", "1"))
	e.trivyReports(testReport)
	held(t, admin.do("POST", appPath+"/deploy", nil))
	e.scanAs(agent, nil)
	list := e.heldNow(admin, c.envPath())
	if len(list) != 1 || list[0].Status != "blocked" || !strings.Contains(list[0].Reason, "CVE-2021-23337") {
		t.Fatalf("held: %+v", list)
	}
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatal("deployed a blocked image")
	}
	e.srv.releaseHeldDeploys(context.Background())
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'deploy.release'"); n != 1 {
		t.Fatalf("release events: %d, want one", n)
	}
}

func TestCancellingAHeldDeploy(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, appPath := gateSetup(t, e, admin, pinned("api", "1"))
	e.trivyReports(cleanReport)
	held(t, admin.do("POST", appPath+"/deploy", nil))
	path := c.envPath() + "/held-deploys/" + e.heldNow(admin, c.envPath())[0].ID.String()
	reader, readerID := e.addUser("reader@test.local")
	e.addTeam(admin, "Readers", []uuid.UUID{c.Project.ID}, readerID, "app:read", "app:write")
	reader.must(403, "DELETE", path, nil)
	admin.must(204, "DELETE", path, nil)
	admin.must(409, "DELETE", path, nil)
	e.scanAs(agent, nil)
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatal("deployed after it was cancelled")
	}
}

// Someone who lost the right to deploy while the image was scanned doesn't deploy it.
func TestAHeldDeployNeedsItsPermissionWhenItGoesOut(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, appPath := gateSetup(t, e, admin, pinned("api", "1"))
	e.trivyReports(cleanReport)
	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Devs", []uuid.UUID{c.Project.ID}, devID, "app:read", "app:deploy")
	held(t, dev.do("POST", appPath+"/deploy", nil))
	if _, err := e.app.Exec(context.Background(), "DELETE FROM team_members WHERE user_id = $1", devID); err != nil {
		t.Fatal(err)
	}
	e.scanAs(agent, nil)
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatal("deployed for someone who can't")
	}
	if n := e.count("SELECT count(*) FROM held_deploys WHERE status = 'cancelled'"); n != 1 {
		t.Fatal("still waiting")
	}
}

func TestAHeldDeployIsRequestedWhereDeploysNeedApproval(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, _ := gateSetup(t, e, admin, pinned("api", "1"))
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	e.trivyReports(cleanReport)
	held(t, admin.do("POST", c.envPath()+"/deploy", map[string]any{"message": "please"}))
	requests := func() []store.ListDeployRequestsRow {
		var r struct {
			Requests []store.ListDeployRequestsRow `json:"requests"`
		}
		admin.must(200, "GET", c.envPath()+"/requests", nil).json(t, &r)
		return r.Requests
	}
	if len(requests()) != 0 {
		t.Fatal("asked for approval before the scan")
	}
	e.scanAs(agent, nil)
	reqs := requests()
	if len(reqs) != 1 || e.count("SELECT count(*) FROM deployments") != 0 {
		t.Fatalf("after the scan: %+v", reqs)
	}
	admin.must(202, "POST", c.envPath()+"/requests/"+reqs[0].ID.String()+"/approve", nil)
	if n := e.count("SELECT count(*) FROM deployments WHERE message = 'please'"); n != 1 {
		t.Fatalf("deployments: %d", n)
	}
}

// A tag auto-deploy ships right away is always new, so it always needs a scan first.
func TestAutoDeployRightAwayGoesOutAfterTheScan(t *testing.T) {
	e := newEnv(t, withScanning)
	tags := &fakeTags{}
	e.srv.listTags = tags.list
	digests := map[string]string{"1.0.0": "a", "1.1.0": "b", "1.2.0": "c"}
	e.srv.imageDigest = func(_ context.Context, image string, _ imagewatch.Auth) (string, error) {
		return "sha256:" + strings.Repeat(digests[image[strings.LastIndex(image, ":")+1:]], 64), nil
	}
	admin, _ := e.signInAdmin()
	c, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api:1.0.0")
	admin.must(204, "PUT", appPath+"/auto-deploy", autoDeployRequest{Enabled: true, Policy: "semver", SemverLevel: "minor", DeployNow: true})
	id := uuid.MustParse(appPath[strings.LastIndex(appPath, "/")+1:])
	e.trivyReports(cleanReport)
	held(t, admin.do("POST", appPath+"/deploy", nil))
	e.scanAs(agent, nil)

	tags.set("1.0.0", "1.1.0")
	e.pollNow()
	if list := e.heldNow(admin, c.envPath()); len(list) != 1 || list[0].RequestedBy != nil {
		t.Fatalf("held: %+v", list)
	}
	e.trivyReports(testReport)
	e.scanAs(agent, nil)
	if app, _ := e.appState(id); *app.DeployedRevision == app.LatestRevision {
		t.Fatal("deployed a tag the gate blocks")
	}
	// The next tag has the fix. The blocked one waiting doesn't stand in its way.
	tags.set("1.0.0", "1.1.0", "1.2.0")
	e.pollNow()
	e.trivyReports(cleanReport)
	e.scanAs(agent, nil)
	if app, spec := e.appState(id); *app.DeployedRevision != app.LatestRevision || spec.Image != "ghcr.io/acme/api:1.2.0" {
		t.Fatalf("image %s, deployed %d of %d", spec.Image, *app.DeployedRevision, app.LatestRevision)
	}
}

// A first build starts at once, although an image beside it has to be scanned.
func TestAHeldDeployStillStartsFirstBuilds(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	e.createApp(admin, s.cluster, "db", render.AppSpec{Image: pinned("db", "4")})
	res := s.deploy(admin)
	if res.Status != deployScanning || len(res.Building) != 1 || len(e.builds(s.app)) != 1 {
		t.Fatalf("deploy: %+v, %d builds", res, len(e.builds(s.app)))
	}
}
