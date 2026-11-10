package api

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func TestReferencedAppCantBeDeleted(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	db := e.createApp(admin, c, "db", render.AppSpec{Image: "postgres:17", Variables: map[string]string{"PGUSER": "shop"}})
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	pathDB, pathWeb := c.envPath()+"/apps/"+db.ID.String(), c.envPath()+"/apps/"+web.ID.String()
	admin.must(204, "PATCH", pathWeb+"/variables", variablesRequest{Set: []variableChange{{Name: "USER", Value: "${{ db.PGUSER }}"}}})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})

	res := admin.must(409, "DELETE", pathDB, nil)
	if !strings.Contains(string(res.Body), "web (USER uses db.PGUSER)") {
		t.Fatalf("message: %s", res.Body)
	}
	// Removing the reference isn't enough while the running version still uses it.
	admin.must(204, "PATCH", pathWeb+"/variables", variablesRequest{Delete: []string{"USER"}})
	admin.must(409, "DELETE", pathDB, nil)
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	admin.must(204, "DELETE", pathDB, nil)
}
