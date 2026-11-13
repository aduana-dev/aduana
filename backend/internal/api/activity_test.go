package api

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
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
