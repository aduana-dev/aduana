package api

import (
	"testing"

	"aduana/backend/internal/render"
)

type projectListing struct {
	Projects []struct {
		Name         string `json:"name"`
		Favorite     bool   `json:"favorite"`
		Environments []struct {
			Name   string `json:"name"`
			Online int    `json:"online"`
			Apps   []struct {
				Name  string `json:"name"`
				Image string `json:"image"`
				State string `json:"state"`
			} `json:"apps"`
		} `json:"environments"`
	} `json:"projects"`
}

// The projects list carries each environment's apps, and stars belong to one person.
func TestProjectsListAppsAndFavorites(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	projectPath := "/projects/" + c.Project.ID.String()

	var out projectListing
	admin.must(200, "GET", "/projects", nil).json(t, &out)
	if len(out.Projects) != 1 || len(out.Projects[0].Environments) != 1 {
		t.Fatalf("unexpected listing: %+v", out)
	}
	env := out.Projects[0].Environments[0]
	if env.Name != "staging" || len(env.Apps) != 1 || env.Apps[0].Name != "web" || env.Apps[0].Image != "nginx:1" || env.Apps[0].State != "new" || env.Online != 0 {
		t.Fatalf("unexpected environment: %+v", env)
	}
	if out.Projects[0].Favorite {
		t.Fatal("starred before anyone starred it")
	}

	admin.must(204, "PUT", projectPath+"/favorite", nil)
	admin.must(204, "PUT", projectPath+"/favorite", nil) // Starring twice is fine
	out = projectListing{}
	admin.must(200, "GET", "/projects", nil).json(t, &out)
	if !out.Projects[0].Favorite {
		t.Fatal("star didn't stick")
	}
	out = projectListing{}
	dev.must(200, "GET", "/projects", nil).json(t, &out)
	if len(out.Projects) == 1 && out.Projects[0].Favorite {
		t.Fatal("one person's star shows for another")
	}

	admin.must(204, "DELETE", projectPath+"/favorite", nil)
	out = projectListing{}
	admin.must(200, "GET", "/projects", nil).json(t, &out)
	if out.Projects[0].Favorite {
		t.Fatal("unstar didn't stick")
	}
}
