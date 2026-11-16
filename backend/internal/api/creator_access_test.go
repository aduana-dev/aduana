package api

import (
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/store"
)

// Someone with the user role can use the projects they create, and pick a cluster for
// an environment without seeing cluster details.
func TestCreatorGetsAccessToOwnProject(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	user, _ := e.addUser("builder@test.local")

	var mine store.Project
	user.must(201, "POST", "/projects", nameRequest{"Mine"}).json(t, &mine)

	var list struct{ Projects []store.Project }
	user.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 1 || list.Projects[0].ID != mine.ID {
		t.Fatalf("creator sees %+v", list.Projects)
	}

	// Another person's project stays hidden.
	if r := user.do("GET", "/projects/"+c.Project.ID.String()+"/environments", nil); r.Status != 404 {
		t.Fatalf("creator reached someone else's project: %d", r.Status)
	}
	if r := user.do("GET", "/clusters", nil); r.Status != 403 {
		t.Fatalf("cluster details shown without cluster:read: %d", r.Status)
	}

	var clusters struct {
		Clusters []struct {
			ID   uuid.UUID `json:"id"`
			Name string    `json:"name"`
		} `json:"clusters"`
	}
	user.must(200, "GET", "/projects/"+mine.ID.String()+"/clusters", nil).json(t, &clusters)
	if len(clusters.Clusters) != 1 || clusters.Clusters[0].ID != c.ID {
		t.Fatalf("cluster picker shows %+v", clusters.Clusters)
	}
	user.must(201, "POST", "/projects/"+mine.ID.String()+"/environments", createEnvironmentRequest{Name: "dev", ClusterID: c.ID})
	if r := user.do("POST", "/projects/"+c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "dev", ClusterID: c.ID}); r.Status != 404 {
		t.Fatalf("created an environment in someone else's project: %d", r.Status)
	}
}

// Someone whose environment:manage is limited to qa can only create qa.
func TestEnvironmentManageLimitedByName(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	user, userID := e.addUser("ops@test.local")
	e.addTeam(admin, "Ops", []uuid.UUID{c.Project.ID}, userID, "environment:manage@qa")
	base := "/projects/" + c.Project.ID.String() + "/environments"
	if r := user.do("POST", base, createEnvironmentRequest{Name: "production", ClusterID: c.ID}); r.Status != 403 {
		t.Fatalf("created an environment outside the limit: %d", r.Status)
	}
	user.must(201, "POST", base, createEnvironmentRequest{Name: "qa", ClusterID: c.ID})
}
