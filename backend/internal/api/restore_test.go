package api

import (
	"encoding/json"
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func TestDeletedAppCanBeRestored(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	path := c.envPath() + "/apps/" + app.ID.String()
	h := &rolloutHarness{t: t, e: e, admin: admin, agent: agent, c: c, app: app, appPath: path}
	admin.must(204, "PUT", path+"/secrets/API_KEY", secretRequest{"s3cret"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	h.nextBundle()

	admin.must(204, "DELETE", path, nil)
	if objs := h.nextBundle(); objs["Deployment/web"] != nil {
		t.Fatal("deleted app still in the cluster")
	}
	var deleted struct {
		Apps []struct {
			AppID string `json:"appId"`
			Name  string `json:"name"`
		} `json:"apps"`
	}
	admin.must(200, "GET", c.envPath()+"/deleted-apps", nil).json(t, &deleted)
	if len(deleted.Apps) != 1 || deleted.Apps[0].Name != "web" {
		t.Fatalf("deleted apps: %+v", deleted)
	}

	// Its route is free meanwhile; another app taking it blocks the restore.
	other := e.createApp(admin, c, "other", render.AppSpec{Image: "nginx:1", Port: 8080, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	if r := admin.do("POST", c.envPath()+"/deleted-apps/"+app.ID.String()+"/restore", nil); r.Status != 409 || !strings.Contains(string(r.Body), "web.apps.test") {
		t.Fatalf("restore over a taken route: %d %s", r.Status, r.Body)
	}
	admin.must(204, "DELETE", c.envPath()+"/apps/"+other.ID.String(), nil)

	admin.must(200, "POST", c.envPath()+"/deleted-apps/"+app.ID.String()+"/restore", nil)
	objs := h.nextBundle()
	if imageOf(objs["Deployment/web"]) != "nginx:1" {
		t.Fatal("restored app not deployed again")
	}
	var values map[string]any
	admin.must(200, "GET", path+"/secrets/values", nil).json(t, &values)
	raw, _ := json.Marshal(values)
	if !strings.Contains(string(raw), "s3cret") {
		t.Fatalf("secret not restored: %s", raw)
	}
	var history struct {
		Deployments []json.RawMessage `json:"deployments"`
	}
	admin.must(200, "GET", path+"/deployments", nil).json(t, &history)
	if len(history.Deployments) == 0 {
		t.Fatal("deploy history not restored")
	}
	// Restoring twice isn't possible.
	admin.must(409, "POST", c.envPath()+"/deleted-apps/"+app.ID.String()+"/restore", nil)
	if !hasEvent(admin.audit("&action=app.restore"), "app.restore", "success") {
		t.Fatal("no audit record")
	}
}
