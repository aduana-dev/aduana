package api

import (
	"testing"

	"aduana/backend/internal/render"
)

func TestRestartRedeploysTheLiveRevision(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(409, "POST", path+"/restart", nil) // Nothing running yet
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{"message": "first"})

	// A pending change stays pending: the restart uses the live revision.
	admin.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "nginx:2"}})
	admin.must(202, "POST", path+"/restart", nil)
	var list changesView
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	if len(list.Apps) != 1 || len(list.Apps[0].Items) != 1 {
		t.Fatalf("the restart deployed pending changes: %+v", list)
	}
	if !hasEvent(admin.audit(""), "app.restart", "success") {
		t.Fatal("restart not audited")
	}
}
