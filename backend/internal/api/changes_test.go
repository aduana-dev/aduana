package api

import (
	"testing"

	"aduana/backend/internal/render"
)

type changesView struct {
	Apps []struct {
		Name  string       `json:"name"`
		New   bool         `json:"new"`
		Items []changeItem `json:"items"`
	} `json:"apps"`
}

func TestChangesAreListedAndCanBeDiscarded(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Variables: map[string]string{"MODE": "a", "KEEP": "k"}})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(204, "PATCH", path+"/variables", variablesRequest{Set: []variableChange{{Name: "TOKEN", Value: "one", Secret: true}}})

	var list changesView
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	if len(list.Apps) != 1 || !list.Apps[0].New {
		t.Fatalf("new app: %+v", list)
	}
	// Picking items of a new app has nothing to go back to.
	admin.must(409, "POST", path+"/discard", discardRequest{Keys: []string{"var:MODE"}})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{"message": "first"})

	// Three changes: a variable, a new secret value, and a setting.
	admin.must(204, "PATCH", path+"/variables", variablesRequest{
		Set:    []variableChange{{Name: "MODE", Value: "b"}, {Name: "TOKEN", Value: "two", Secret: true}},
		Delete: []string{"KEEP"},
	})
	admin.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "nginx:2", Variables: map[string]string{"MODE": "b"}}})
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	keys := map[string]changeItem{}
	for _, it := range list.Apps[0].Items {
		keys[it.Key] = it
	}
	if keys["var:MODE"].From != "a" || keys["var:MODE"].To != "b" || keys["var:KEEP"].Op != "remove" ||
		keys["secret:TOKEN"].Op != "change" || keys["setting:image"].To != "nginx:2" || len(keys) != 4 {
		t.Fatalf("items: %+v", keys)
	}
	for _, it := range keys {
		if it.From == "one" || it.To == "two" {
			t.Fatal("a secret value appeared in the change list")
		}
	}

	// Discard one item, then the rest.
	admin.must(204, "POST", path+"/discard", discardRequest{Keys: []string{"var:MODE"}})
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	if len(list.Apps[0].Items) != 3 {
		t.Fatalf("after one discard: %+v", list.Apps[0].Items)
	}
	admin.must(204, "POST", path+"/discard", nil)
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	if len(list.Apps) != 0 {
		t.Fatalf("after discarding all: %+v", list)
	}
	var revealed struct {
		Values map[string]string `json:"values"`
	}
	admin.must(200, "GET", path+"/secrets/values", nil).json(t, &revealed)
	if revealed.Values["TOKEN"] != "one" {
		t.Fatalf("secret after discard: %v", revealed.Values)
	}

	// Setting the secret again after a discard doesn't reuse a discarded version.
	admin.must(204, "PATCH", path+"/variables", variablesRequest{Set: []variableChange{{Name: "TOKEN", Value: "three", Secret: true}}})
	admin.must(200, "GET", path+"/secrets/values", nil).json(t, &revealed)
	if revealed.Values["TOKEN"] != "three" {
		t.Fatalf("secret after re-set: %v", revealed.Values)
	}
}
