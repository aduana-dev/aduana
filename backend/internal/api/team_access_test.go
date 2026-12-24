package api

import (
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Deleting a team takes away what it gave, at once, and leaves the projects alone.
func TestDeletingATeamRevokesItsAccess(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	member, memberID := e.addUser("member@test.local")
	outsider, _ := e.addUser("outsider@test.local")
	team := e.addTeam(admin, "Shop", []uuid.UUID{c.Project.ID}, memberID, "app:read", "app:deploy")
	// Access an environment sets for the team has to go too.
	admin.must(204, "PUT", c.envPath()+"/access/teams/"+team.String(), map[string]any{"permissions": []string{"app:read", "app:deploy"}})
	teamPath := "/teams/" + team.String()
	member.must(200, "GET", c.envPath()+"/apps", nil)

	if r := member.do("DELETE", teamPath, nil); r.Status != 403 {
		t.Fatalf("a member deleted the team: %d", r.Status)
	}
	if r := outsider.do("DELETE", teamPath, nil); r.Status != 404 {
		t.Fatalf("an outsider deleted the team: %d", r.Status)
	}
	member.must(200, "GET", c.envPath()+"/apps", nil)

	admin.must(204, "DELETE", teamPath, nil)
	if r := member.do("GET", c.envPath()+"/apps", nil); r.Status != 404 {
		t.Fatalf("access survived the team: %d", r.Status)
	}
	if r := member.do("POST", c.envPath()+"/apps/"+app.ID.String()+"/deploy", map[string]any{}); r.Status != 404 {
		t.Fatalf("deployed after the team was deleted: %d", r.Status)
	}
	var list struct{ Projects []store.Project }
	member.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 0 {
		t.Fatalf("former member still sees %+v", list.Projects)
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil)
	if !hasEvent(admin.audit("&action=team."), "team.delete", "success") {
		t.Fatal("team deletion was not audited")
	}
}

// New defaults are for people who join later. Changing them never widens what current
// members hold.
func TestTeamDefaultsOnlyApplyToNewMembers(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	first, firstID := e.addUser("first@test.local")
	second, secondID := e.addUser("second@test.local")
	team := e.addTeam(admin, "Shop", []uuid.UUID{c.Project.ID}, firstID, "app:read")
	path := "/teams/" + team.String()

	if r := first.do("PUT", path+"/defaults", teamDefaultsRequest{Permissions: []string{"secret:write"}}); r.Status != 403 {
		t.Fatalf("a member changed the defaults: %d", r.Status)
	}
	// A team can't hand out platform permissions.
	if r := admin.do("PUT", path+"/defaults", teamDefaultsRequest{Permissions: []string{"team:manage"}}); r.Status != 400 {
		t.Fatalf("a global permission as a team default: %d", r.Status)
	}
	admin.must(204, "PUT", path+"/defaults", teamDefaultsRequest{Permissions: []string{"app:read", "app:write"}})
	admin.must(204, "POST", path+"/members", memberRequest{UserID: secondID})

	create := func(c2 *client, name string) int {
		return c2.do("POST", c.envPath()+"/apps", createAppRequest{Name: name, Spec: render.AppSpec{Image: "nginx:1"}}).Status
	}
	if got := create(first, "one"); got != 403 {
		t.Fatalf("new defaults widened a current member: %d", got)
	}
	if got := create(second, "two"); got != 201 {
		t.Fatalf("a new member didn't get the defaults: %d", got)
	}
}

func TestDeletingATeamMappingEndsItsAccessAtTheNextSignIn(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	admin, _ := e.signInAdmin()
	var shop store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Shop"}).json(t, &shop)
	var team store.Team
	admin.must(201, "POST", "/teams", createTeamRequest{Name: "Engineers", DefaultPermissions: []string{"app:read"}}).json(t, &team)
	admin.must(204, "POST", "/projects/"+shop.ID.String()+"/teams", projectTeamRequest{TeamID: team.ID})
	var mapping store.OidcTeamMapping
	admin.must(201, "POST", "/oidc-mappings/teams", teamMappingRequest{"engineers", team.ID}).json(t, &mapping)
	path := "/oidc-mappings/teams/" + mapping.ID.String()

	claims := map[string]any{"sub": "u1", "email": "ada@corp.test", "groups": []string{"engineers", "everyone"}}
	projects := func() int {
		t.Helper()
		c := e.client()
		idp.signIn(c, claims)
		c.refresh()
		if r := c.do("DELETE", path, nil); r.Status != 403 {
			t.Fatalf("a user deleted a mapping: %d", r.Status)
		}
		var list struct{ Projects []store.Project }
		c.must(200, "GET", "/projects", nil).json(t, &list)
		return len(list.Projects)
	}
	if n := projects(); n != 1 {
		t.Fatalf("mapped member sees %d projects", n)
	}
	admin.must(204, "DELETE", path, nil)
	if n := projects(); n != 0 {
		t.Fatalf("access survived the mapping: %d projects", n)
	}
	if r := admin.do("DELETE", path, nil); r.Status != 404 {
		t.Fatalf("deleted the mapping twice: %d", r.Status)
	}
}
