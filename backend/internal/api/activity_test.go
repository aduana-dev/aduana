package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// A project's activity lists its changes by name, without values only auditors may see.
func TestProjectActivity(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(204, "PUT", path, map[string]any{"spec": render.AppSpec{Image: "nginx:2", Variables: map[string]string{"TOKEN": "s3cret-value"}}})
	admin.must(204, "PUT", path, map[string]any{"spec": render.AppSpec{Image: "nginx:3", Variables: map[string]string{"TOKEN": "s3cret-value"}}})
	admin.must(204, "PUT", c.envPath()+"/layout", map[string]any{})

	var out struct {
		Events []activityItem `json:"events"`
	}
	r := admin.must(200, "GET", "/projects/"+c.Project.ID.String()+"/activity", nil)
	r.json(t, &out)
	if strings.Contains(string(r.Body), "s3cret-value") {
		t.Fatal("activity shows a variable value")
	}
	var updates []activityItem // Newest first
	for _, ev := range out.Events {
		if ev.Action == "canvas.layout_update" {
			t.Fatal("layout moves are listed")
		}
		if ev.Action == "app.update" {
			updates = append(updates, ev)
			if ev.TargetName != "web" || ev.EnvironmentName != "staging" {
				t.Fatalf("update not named: %+v", ev)
			}
		}
	}
	if len(updates) != 2 {
		t.Fatalf("want 2 updates, got %+v", out.Events)
	}

	type detail struct {
		Apps []struct {
			Name  string       `json:"name"`
			Items []changeItem `json:"items"`
		} `json:"apps"`
	}
	base := "/projects/" + c.Project.ID.String() + "/activity/"
	find := func(d detail, key string) *changeItem {
		for _, a := range d.Apps {
			for i := range a.Items {
				if a.Items[i].Key == key {
					return &a.Items[i]
				}
			}
		}
		return nil
	}

	// The latest edit alone changed only the image.
	var one detail
	admin.must(200, "GET", base+updates[0].ID.String()+"/changes", nil).json(t, &one)
	if img := find(one, "setting:image"); img == nil || img.From != "nginx:2" || img.To != "nginx:3" || find(one, "var:TOKEN") != nil {
		t.Fatalf("latest edit: %+v", one)
	}
	// The run of both edits: the image from the first revision, and the new variable.
	var run detail
	admin.must(200, "GET", base+updates[0].ID.String()+"/changes?since="+updates[1].ID.String(), nil).json(t, &run)
	if img := find(run, "setting:image"); img == nil || img.From != "nginx:1" || img.To != "nginx:3" || find(run, "var:TOKEN") == nil {
		t.Fatalf("run of edits: %+v", run)
	}
	// Events from another project aren't found through this one.
	other, _, _ := strings.Cut(strings.TrimPrefix(e.createProjectEnv(admin, c, "Other"), "/projects/"), "/")
	admin.must(404, "GET", "/projects/"+other+"/activity/"+updates[0].ID.String()+"/changes", nil)
}

// TestActivityChangesEnforceEnvironmentAccess guards the environment boundary on the
// change-detail endpoint. Its route carries no {environmentID}, so the route guard only
// confirms AppRead somewhere in the project; the handler itself must refuse an event whose
// environment the viewer may not read. Before the fix, a user with AppRead limited to
// staging could read production apps' settings and variable values through this endpoint.
func TestActivityChangesEnforceEnvironmentAccess(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin) // Project "Shop" with a "staging" environment.

	var prod store.Environment
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments",
		createEnvironmentRequest{Name: "production", ClusterID: c.ID}).json(t, &prod)
	prodPath := "/projects/" + c.Project.ID.String() + "/environments/" + prod.ID.String()

	// A production app whose update records a variable value only production viewers should see.
	var prodApp store.App
	admin.must(201, "POST", prodPath+"/apps", createAppRequest{Name: "api", Spec: render.AppSpec{Image: "nginx:1"}}).json(t, &prodApp)
	admin.must(204, "PUT", prodPath+"/apps/"+prodApp.ID.String(),
		map[string]any{"spec": render.AppSpec{Image: "nginx:2", Variables: map[string]string{"TOKEN": "prod-only-value"}}})

	// A staging app update, as a positive control the limited user may read.
	stagingApp := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", c.envPath()+"/apps/"+stagingApp.ID.String(),
		map[string]any{"spec": render.AppSpec{Image: "nginx:2"}})

	// A user who may read apps only in staging, on a team that works on the project.
	dev, devID := e.signIn("stager@test.local", "user")
	e.addTeam(admin, "Stagers", []uuid.UUID{c.Project.ID}, devID, "app:read@staging")

	eventIn := func(env string) uuid.UUID {
		var out struct {
			Events []activityItem `json:"events"`
		}
		admin.must(200, "GET", "/projects/"+c.Project.ID.String()+"/activity", nil).json(t, &out)
		for _, ev := range out.Events {
			if ev.Action == "app.update" && ev.EnvironmentName == env {
				return ev.ID
			}
		}
		t.Fatalf("no app.update event in %s", env)
		return uuid.Nil
	}
	base := "/projects/" + c.Project.ID.String() + "/activity/"
	prodEvent, stagingEvent := eventIn("production"), eventIn("staging")

	// The limited user is refused the production event, and its value never reaches them.
	r := dev.do("GET", base+prodEvent.String()+"/changes", nil)
	if r.Status != 404 {
		t.Fatalf("staging-only user read a production event's changes: %d %s", r.Status, r.Body)
	}
	if strings.Contains(string(r.Body), "prod-only-value") {
		t.Fatal("production variable value leaked to a staging-only user")
	}

	// They still read their own environment's events, and an admin reads production's: the
	// 404 is the environment boundary, not a broken endpoint.
	dev.must(200, "GET", base+stagingEvent.String()+"/changes", nil)
	if body := admin.must(200, "GET", base+prodEvent.String()+"/changes", nil).Body; !strings.Contains(string(body), "prod-only-value") {
		t.Fatalf("admin didn't see the production change detail: %s", body)
	}
}
