package api

import (
	"testing"

	"aduana/backend/internal/render"
)

func TestVariablesSecretsReferencesAndSealing(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	db := e.createApp(admin, c, "db", render.AppSpec{Image: "postgres:17"})
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	pathDB, pathWeb := c.envPath()+"/apps/"+db.ID.String(), c.envPath()+"/apps/"+web.ID.String()

	// One batch: a plain variable and two secrets, one sealed from the start.
	admin.must(204, "PATCH", pathDB+"/variables", variablesRequest{Set: []variableChange{
		{Name: "PGUSER", Value: "shop"},
		{Name: "PGPASSWORD", Value: "hunter2", Secret: true},
		{Name: "ROOT_KEY", Value: "k", Secret: true, Sealed: true},
	}})
	var revealed struct {
		Values map[string]string `json:"values"`
	}
	admin.must(200, "GET", pathDB+"/secrets/values", nil).json(t, &revealed)
	if revealed.Values["PGPASSWORD"] != "hunter2" {
		t.Fatalf("reveal: %v", revealed.Values)
	}
	if _, ok := revealed.Values["ROOT_KEY"]; ok {
		t.Fatal("a sealed secret was revealed")
	}

	// Sealing is one-way.
	admin.must(204, "POST", pathDB+"/secrets/PGPASSWORD/seal", nil)
	admin.must(409, "GET", pathDB+"/secrets/values?name=PGPASSWORD", nil)

	// A secret can't be overwritten as a plain variable, which would expose it.
	admin.must(400, "PATCH", pathDB+"/variables", variablesRequest{Set: []variableChange{{Name: "PGPASSWORD", Value: "x"}}})

	// References are checked when they're typed.
	admin.must(204, "PATCH", pathWeb+"/variables", variablesRequest{Set: []variableChange{
		{Name: "DATABASE_URL", Value: "postgres://${{ db.PGUSER }}:${{ db.PGPASSWORD }}@db/shop"},
	}})
	admin.must(400, "PATCH", pathWeb+"/variables", variablesRequest{Set: []variableChange{{Name: "X", Value: "${{ db.NOPE }}"}}})
	admin.must(400, "PATCH", pathWeb+"/variables", variablesRequest{Set: []variableChange{{Name: "X", Value: "${{ ghost.A }}"}}})
	admin.must(400, "PATCH", pathWeb+"/variables", variablesRequest{Set: []variableChange{{Name: "X", Value: "${{ db.PGUSER }}", Secret: true}}})

	// Deleting a secret and a variable together.
	admin.must(204, "PATCH", pathDB+"/variables", variablesRequest{Delete: []string{"ROOT_KEY", "PGUSER"}})
	// web still references db.PGUSER, which is gone; saving web again says so.
	admin.must(400, "PATCH", pathWeb+"/variables", variablesRequest{Set: []variableChange{{Name: "OTHER", Value: "1"}}})
}
