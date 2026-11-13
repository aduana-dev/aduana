package api

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func TestShutdownAndStart(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Instances: render.Instances{Min: 3, Max: 3}})
	path := c.envPath() + "/apps/" + app.ID.String()
	h := &rolloutHarness{t: t, e: e, admin: admin, agent: agent, c: c, app: app, appPath: path}
	admin.must(409, "POST", path+"/stop", nil) // Never deployed
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	h.nextBundle()

	admin.must(202, "POST", path+"/stop", nil)
	objs := h.nextBundle()
	if got := objs["Deployment/web"]["spec"].(map[string]any)["replicas"]; got != float64(0) {
		t.Fatalf("stopped replicas = %v", got)
	}
	if h.view().StoppedAt == nil {
		t.Fatal("not shown as stopped")
	}
	admin.must(409, "POST", path+"/stop", nil)

	// A deploy while stopped applies the new settings at zero instances.
	h.setSpec(func(s *render.AppSpec) { s.Image = "nginx:2" })
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	objs = h.nextBundle()
	if got := objs["Deployment/web"]["spec"].(map[string]any)["replicas"]; got != float64(0) || imageOf(objs["Deployment/web"]) != "nginx:2" {
		t.Fatalf("deploy while stopped: replicas %v image %s", got, imageOf(objs["Deployment/web"]))
	}

	admin.must(202, "POST", path+"/start", nil)
	objs = h.nextBundle()
	if got := objs["Deployment/web"]["spec"].(map[string]any)["replicas"]; got != float64(3) {
		t.Fatalf("started replicas = %v", got)
	}
	if h.view().StoppedAt != nil {
		t.Fatal("still shown as stopped")
	}
	for _, action := range []string{"app.stop", "app.start"} {
		if !hasEvent(admin.audit("&action="+action), action, "success") {
			t.Errorf("no %s record", action)
		}
	}
	var out struct {
		Deployments []struct{ Message string } `json:"deployments"`
	}
	admin.must(200, "GET", path+"/deployments", nil).json(t, &out)
	var messages []string
	for _, d := range out.Deployments {
		messages = append(messages, d.Message)
	}
	if !strings.Contains(strings.Join(messages, ","), "Shutdown") {
		t.Errorf("history: %v", messages)
	}
}
