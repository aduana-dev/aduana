package api

import (
	"encoding/json"
	"testing"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

func TestDuplicateCopiesSettingsButNotRoutesOrSecrets(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	src := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Instances: render.Instances{Min: 3, Max: 3},
		Variables: map[string]string{"MODE": "prod"}, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}},
		Deploy: render.DeploySpec{Strategy: render.StrategyRecreate}})
	path := c.envPath() + "/apps/" + src.ID.String()
	admin.must(204, "PUT", path+"/secrets/API_KEY", secretRequest{"s3cret"})

	var copied store.App
	admin.must(201, "POST", path+"/duplicate", duplicateRequest{Name: "web-copy"}).json(t, &copied)
	var out struct {
		Apps []appView `json:"apps"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &out)
	var spec render.AppSpec
	for _, a := range out.Apps {
		if a.ID == copied.ID {
			if err := json.Unmarshal(a.Spec, &spec); err != nil {
				t.Fatal(err)
			}
			if a.DeployedRevision != nil {
				t.Fatal("the copy was deployed")
			}
		}
	}
	if spec.Image != "nginx:1" || spec.Instances.Min != 3 || spec.Variables["MODE"] != "prod" || spec.Deploy.Strategy != render.StrategyRecreate {
		t.Fatalf("settings not copied: %+v", spec)
	}
	if len(spec.Routes) != 0 {
		t.Fatalf("routes copied: %v", spec.Routes)
	}
	var secrets struct {
		Secrets []json.RawMessage `json:"secrets"`
	}
	admin.must(200, "GET", c.envPath()+"/apps/"+copied.ID.String()+"/secrets", nil).json(t, &secrets)
	if len(secrets.Secrets) != 0 {
		t.Fatal("secrets copied")
	}
	if r := admin.do("POST", path+"/duplicate", duplicateRequest{Name: "web-copy"}); r.Status != 409 {
		t.Fatalf("taken name: %d", r.Status)
	}
	if !hasEvent(admin.audit("&action=app.duplicate"), "app.duplicate", "success") {
		t.Fatal("no audit record")
	}

	// Discarding the copy before it was ever deployed removes it.
	admin.must(204, "POST", c.envPath()+"/apps/"+copied.ID.String()+"/discard", nil)
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &out)
	for _, a := range out.Apps {
		if a.ID == copied.ID {
			t.Fatal("discarded copy still listed")
		}
	}
}
