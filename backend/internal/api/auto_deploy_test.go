package api

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// fakeTags stands in for the registry.
type fakeTags struct {
	mu    sync.Mutex
	tags  []string
	calls int
	auth  imagewatch.Auth // What the last request signed in with
}

func (f *fakeTags) set(tags ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags = tags
}

func (f *fakeTags) list(_ context.Context, repo string, auth imagewatch.Auth) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.auth = auth
	return slices.Clone(f.tags), nil
}

// pollNow checks every watched image, as if their interval had passed.
func (e *env) pollNow() {
	e.t.Helper()
	if _, err := e.app.Exec(context.Background(), "UPDATE app_auto_deploy SET last_checked_at = NULL"); err != nil {
		e.t.Fatal(err)
	}
	e.srv.pollImages(audit.WithActor(context.Background(), audit.System))
}

func (e *env) appState(id uuid.UUID) (store.App, render.AppSpec) {
	e.t.Helper()
	ctx := context.Background()
	var envID uuid.UUID
	if err := e.app.QueryRow(ctx, "SELECT environment_id FROM apps WHERE id = $1", id).Scan(&envID); err != nil {
		e.t.Fatal(err)
	}
	app, err := e.srv.q.GetApp(ctx, store.GetAppParams{ID: id, EnvironmentID: envID})
	if err != nil {
		e.t.Fatal(err)
	}
	spec, err := latestSpec(ctx, e.srv.q, id, app.LatestRevision)
	if err != nil {
		e.t.Fatal(err)
	}
	return app, spec
}

var semverMinor = &autoDeployRequest{Enabled: true, Policy: "semver", SemverLevel: "minor"}

func TestAutoDeployOffersNewTagsAsPendingChanges(t *testing.T) {
	e := newEnv(t)
	tags := &fakeTags{}
	e.srv.listTags = tags.list
	tags.set("1.4.1", "1.4.2", "1.9.0", "2.0.0", "latest")
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)

	// The policy must fit the image, and repo apps can't have one.
	admin.must(400, "POST", c.envPath()+"/apps", createAppRequest{Name: "bad", Spec: render.AppSpec{Image: "ghcr.io/acme/web:latest"}, AutoDeploy: semverMinor})
	admin.must(400, "POST", c.envPath()+"/apps", createAppRequest{Name: "bad", Spec: render.AppSpec{Image: "ghcr.io/acme/web:1.0.0"},
		AutoDeploy: &autoDeployRequest{Enabled: true, Policy: "numeric", TagFilter: "(unclosed"}})
	admin.must(400, "POST", c.envPath()+"/apps", createAppRequest{Name: "bad", Repo: &repoRequest{Repo: "https://git.test/x.git"}, AutoDeploy: semverMinor})

	var web store.App
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: render.AppSpec{Image: "ghcr.io/acme/web:1.4.2"}, AutoDeploy: semverMinor}).json(t, &web)
	path := c.envPath() + "/apps/" + web.ID.String()

	var check autoDeployCheck
	admin.must(200, "GET", path+"/auto-deploy/check?policy=semver&semverLevel=minor", nil).json(t, &check)
	if check.Current != "1.4.2" || check.Picked != "1.9.0" || !slices.Equal(check.Matching, []string{"1.9.0", "1.4.2", "1.4.1"}) {
		t.Fatalf("check: %+v", check)
	}

	// Nothing happens before the first deploy.
	e.pollNow()
	if app, _ := e.appState(web.ID); app.LatestRevision != 1 {
		t.Fatalf("an undeployed app got revision %d", app.LatestRevision)
	}
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})

	e.pollNow()
	app, spec := e.appState(web.ID)
	if spec.Image != "ghcr.io/acme/web:1.9.0" || *app.DeployedRevision != 1 {
		t.Fatalf("after a check: image %s, deployed %d", spec.Image, *app.DeployedRevision)
	}
	var list changesView
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	if len(list.Apps) != 1 || len(list.Apps[0].Items) != 1 {
		t.Fatalf("changes: %+v", list)
	}

	// A discarded tag isn't offered again.
	admin.must(204, "POST", path+"/discard", discardRequest{})
	e.pollNow()
	if _, spec := e.appState(web.ID); spec.Image != "ghcr.io/acme/web:1.4.2" {
		t.Fatalf("the discarded tag came back: %s", spec.Image)
	}

	var apps struct {
		AutoDeploy map[string]autoDeployView `json:"autoDeploy"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &apps)
	if v := apps.AutoDeploy[web.ID.String()]; v.Policy != "semver" || v.LastOfferedTag == nil || *v.LastOfferedTag != "1.9.0" || v.LastCheckedAt == nil {
		t.Fatalf("view: %+v", v)
	}
	if !hasEvent(admin.audit(""), "app.auto_deploy.update", "success") {
		t.Fatal("update not audited")
	}

	// Turning it off stops it.
	admin.must(204, "PUT", path+"/auto-deploy", autoDeployRequest{})
	tags.set("1.4.2", "1.9.5")
	e.pollNow()
	if _, spec := e.appState(web.ID); spec.Image != "ghcr.io/acme/web:1.4.2" {
		t.Fatalf("followed tags while off: %s", spec.Image)
	}
}

func TestAutoDeployRightAway(t *testing.T) {
	e := newEnv(t)
	tags := &fakeTags{}
	e.srv.listTags = tags.list
	tags.set("1.0.0")
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	now := autoDeployRequest{Enabled: true, Policy: "numeric", TagFilter: `^build-(\d+)$`, DeployNow: true}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:build-9"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(204, "PUT", path+"/auto-deploy", now)
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})

	// A newer tag ships without a click.
	tags.set("build-9", "build-10", "latest")
	e.pollNow()
	app, spec := e.appState(web.ID)
	if spec.Image != "ghcr.io/acme/web:build-10" || *app.DeployedRevision != app.LatestRevision {
		t.Fatalf("not deployed: image %s, deployed %d of %d", spec.Image, *app.DeployedRevision, app.LatestRevision)
	}

	// With other edits pending, the new tag waits beside them.
	admin.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "ghcr.io/acme/web:build-10", Variables: map[string]string{"A": "1"}}})
	tags.set("build-10", "build-11")
	e.pollNow()
	app, spec = e.appState(web.ID)
	if spec.Image != "ghcr.io/acme/web:build-11" || spec.Variables["A"] != "1" || *app.DeployedRevision == app.LatestRevision {
		t.Fatalf("shipped unfinished edits: image %s, deployed %d of %d", spec.Image, *app.DeployedRevision, app.LatestRevision)
	}
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})

	// With approval on, it asks instead.
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	tags.set("build-11", "build-12")
	e.pollNow()
	var reqs struct {
		Requests []store.ListDeployRequestsRow `json:"requests"`
	}
	admin.must(200, "GET", c.envPath()+"/requests", nil).json(t, &reqs)
	if len(reqs.Requests) != 1 {
		t.Fatalf("requests: %+v", reqs.Requests)
	}
	if app, _ := e.appState(web.ID); *app.DeployedRevision == app.LatestRevision {
		t.Fatal("deployed without approval")
	}
}

func TestAutoDeployRightAwayNeedsDeployPermission(t *testing.T) {
	e := newEnv(t)
	e.srv.listTags = (&fakeTags{}).list
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1.0.0"})
	path := c.envPath() + "/apps/" + web.ID.String()

	var g store.Group
	admin.must(201, "POST", "/groups", nameRequest{"Writers"}).json(t, &g)
	admin.must(204, "PUT", "/groups/"+g.ID.String()+"/permissions", permissionsRequest{[]string{"project:read", "app:read", "app:write"}})
	user, userID := e.addUser("writer@test.local")
	admin.must(204, "POST", "/groups/"+g.ID.String()+"/members", memberRequest{userID})

	user.must(403, "PUT", path+"/auto-deploy", autoDeployRequest{Enabled: true, Policy: "semver", DeployNow: true})
	user.must(204, "PUT", path+"/auto-deploy", autoDeployRequest{Enabled: true, Policy: "semver"})
	admin.must(204, "PUT", path+"/auto-deploy", autoDeployRequest{Enabled: true, Policy: "semver", DeployNow: true})

	// A copy made by someone who can't deploy adds new tags as pending changes.
	var dup store.App
	user.must(201, "POST", path+"/duplicate", map[string]string{"name": "web-copy"}).json(t, &dup)
	d, err := e.srv.q.GetAutoDeploy(context.Background(), dup.ID)
	if err != nil || d.DeployNow || d.Policy != "semver" {
		t.Fatalf("copy: %+v %v", d, err)
	}

	// Restoring a deleted app brings its policy back.
	admin.must(204, "DELETE", path, nil)
	admin.must(200, "POST", c.envPath()+"/deleted-apps/"+web.ID.String()+"/restore", nil)
	if d, err := e.srv.q.GetAutoDeploy(context.Background(), web.ID); err != nil || !d.DeployNow {
		t.Fatalf("restored: %+v %v", d, err)
	}
}
