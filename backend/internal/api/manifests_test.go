package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
)

// Platform people and admins may read the objects aduana sent for an app; a developer
// can't, whatever their team gives them.
func TestManifestsAreForPlatformRoles(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80})
	e.createApp(admin, c, "worker", render.AppSpec{Image: "busybox:1"})
	path := c.envPath() + "/apps/" + app.ID.String() + "/manifests"

	var before manifestsView
	admin.must(200, "GET", path, nil).json(t, &before)
	if before.Revision != nil || len(before.Objects) != 0 {
		t.Fatalf("never deployed: %+v", before)
	}
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})

	platform, _ := e.addUser("platform@test.local", "Platform")
	var got manifestsView
	platform.must(200, "GET", path, nil).json(t, &got)
	kinds := []string{}
	for _, o := range got.Objects {
		kinds = append(kinds, o["kind"].(string))
		if name := o["metadata"].(map[string]any)["name"].(string); strings.HasPrefix(name, "worker") {
			t.Fatalf("another app's object: %s", name)
		}
	}
	if got.Revision == nil || !strings.Contains(strings.Join(kinds, ","), "Deployment") {
		t.Fatalf("manifests: %v %+v", kinds, got.Revision)
	}

	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "shop", []uuid.UUID{c.Project.ID}, devID, "app:read", "app:write", "app:deploy")
	if r := dev.do("GET", path, nil); r.Status != 403 {
		t.Fatalf("a developer read manifests: %d", r.Status)
	}
}
