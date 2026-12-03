package api

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

func (e *env) effectiveOf(id uuid.UUID) *authz.Effective {
	e.t.Helper()
	eff, err := authz.Load(context.Background(), e.srv.q, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return eff
}

// An environment's access for a team replaces each member's own permissions from it
// there, a person's replaces everything their teams give them, and a team that doesn't
// work on the project reaches only the environments that name it.
func TestEnvironmentAccessReplacesWhatTeamsGive(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	project := c.Project.ID
	var qa store.Environment
	admin.must(201, "POST", "/projects/"+project.String()+"/environments", createEnvironmentRequest{Name: "qa", ClusterID: c.ID}).json(t, &qa)
	stagingPath, qaPath := c.envPath(), "/projects/"+project.String()+"/environments/"+qa.ID.String()

	dev, devID := e.addUser("dev@test.local")
	shop := e.addTeam(admin, "shop", []uuid.UUID{project}, devID, "app:read", "app:write", "app:deploy", "project:teams")
	if eff := e.effectiveOf(devID); !eff.CanIn(authz.AppDeploy, project, "qa") || !eff.CanIn(authz.AppDeploy, project, "staging") {
		t.Fatal("the team's permissions should reach both environments")
	}

	// The team's access in qa: read only, for every member.
	admin.must(204, "PUT", qaPath+"/access/teams/"+shop.String(), environmentAccessRequest{Permissions: []string{"app:read"}})
	eff := e.effectiveOf(devID)
	if eff.CanIn(authz.AppDeploy, project, "qa") || !eff.CanIn(authz.AppRead, project, "qa") || !eff.CanIn(authz.AppDeploy, project, "staging") {
		t.Fatal("qa's access for the team should replace its permissions there, and only there")
	}
	if eff.CanIn(authz.AppDeploy, project, "qa-pr-4") {
		t.Fatal("a PR environment should follow its base environment's access")
	}
	if !eff.CanIn(authz.ProjectTeams, project, "qa") {
		t.Fatal("project-wide permissions don't depend on an environment")
	}
	var me struct {
		Access authz.Access `json:"access"`
	}
	dev.must(200, "GET", "/auth/me", nil).json(t, &me)
	if i := slices.IndexFunc(me.Access.Projects, func(p authz.ProjectAccess) bool { return p.ID == project }); i < 0 ||
		!slices.Equal(me.Access.Projects[i].Environments["qa"], []authz.Permission{authz.AppRead}) {
		t.Fatalf("the UI should learn what qa gives: %+v", me.Access.Projects)
	}

	// Their own access in staging: nothing, whatever the team gives.
	admin.must(204, "PUT", stagingPath+"/access/users/"+devID.String(), environmentAccessRequest{Permissions: []string{}})
	if r := dev.do("GET", stagingPath+"/apps", nil); r.Status != 403 {
		t.Fatalf("someone with no access to staging listed its apps: %d", r.Status)
	}
	var envs struct {
		Environments []struct {
			Name string `json:"name"`
		} `json:"environments"`
	}
	dev.must(200, "GET", "/projects/"+project.String()+"/environments", nil).json(t, &envs)
	if len(envs.Environments) != 1 || envs.Environments[0].Name != "qa" {
		t.Fatalf("environments: %+v", envs.Environments)
	}
	dev.must(200, "GET", qaPath+"/apps", nil)

	// Managing access can't raise your own: dev holds only app:read in qa.
	if r := dev.do("PUT", qaPath+"/access/users/"+devID.String(), environmentAccessRequest{Permissions: []string{"app:deploy"}}); r.Status != 403 {
		t.Fatalf("gave themselves a permission they don't hold: %d %s", r.Status, r.Body)
	}
	dev.must(204, "PUT", qaPath+"/access/users/"+devID.String(), environmentAccessRequest{Permissions: []string{"app:read"}})
	for _, bad := range []string{"project:delete", "cluster:manage", "made:up"} {
		if r := admin.do("PUT", qaPath+"/access/users/"+devID.String(), environmentAccessRequest{Permissions: []string{bad}}); r.Status != 400 {
			t.Errorf("%s set for an environment: %d", bad, r.Status)
		}
	}

	// A team that doesn't work on the project reaches only the environment that names it.
	ops, opsID := e.addUser("ops@test.local")
	opsTeam := e.addTeam(admin, "ops", nil, opsID, "app:read", "app:deploy")
	if r := ops.do("GET", qaPath+"/apps", nil); r.Status != 404 {
		t.Fatalf("a team off the project saw it: %d", r.Status)
	}
	admin.must(204, "PUT", qaPath+"/access/teams/"+opsTeam.String(), environmentAccessRequest{Permissions: []string{"app:read", "app:deploy"}})
	ops.must(200, "GET", qaPath+"/apps", nil)
	if r := ops.do("GET", stagingPath+"/apps", nil); r.Status != 403 {
		t.Fatalf("a team named only by qa reached staging: %d", r.Status)
	}
	var view environmentAccessView
	dev.must(200, "GET", qaPath+"/access", nil).json(t, &view)
	if len(view.Teams) != 2 || len(view.Users) != 1 || view.Users[0].ID != devID {
		t.Fatalf("access: %+v", view)
	}
	for _, tm := range view.Teams {
		if tm.ID == opsTeam && (tm.OnProject || len(tm.Permissions) != 2) || tm.ID == shop && (!tm.OnProject || len(tm.Permissions) != 1) {
			t.Fatalf("team access: %+v", tm)
		}
	}

	// Taking a team off the project takes its environments' access away too.
	admin.must(204, "POST", "/projects/"+project.String()+"/teams", projectTeamRequest{TeamID: opsTeam})
	admin.must(204, "DELETE", "/projects/"+project.String()+"/teams/"+opsTeam.String(), nil)
	if r := ops.do("GET", qaPath+"/apps", nil); r.Status != 404 {
		t.Fatalf("a team taken off the project kept qa: %d", r.Status)
	}

	// Removing access brings the team's permissions back.
	admin.must(204, "DELETE", qaPath+"/access/teams/"+shop.String(), nil)
	admin.must(204, "DELETE", qaPath+"/access/users/"+devID.String(), nil)
	if !e.effectiveOf(devID).CanIn(authz.AppDeploy, project, "qa") {
		t.Fatal("removing qa's access should bring the team's permissions back")
	}
	admin.must(404, "DELETE", qaPath+"/access/teams/"+shop.String(), nil)
	events := admin.audit("")
	if !hasEvent(events, "environment.access_set", "success") || !hasEvent(events, "environment.access_remove", "success") {
		t.Fatal("access changes not audited")
	}
}

// Webhooks belong to an environment, and managing them is an environment permission.
func TestWebhooksBelongToAnEnvironment(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	var qa store.Environment
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "qa", ClusterID: c.ID}).json(t, &qa)
	qaPath := "/projects/" + c.Project.ID.String() + "/environments/" + qa.ID.String()
	var hook webhookView
	admin.must(201, "POST", c.envPath()+"/webhooks", webhookRequest{Name: "ci", URL: "https://ci.test/hook", Events: webhookEvents}).json(t, &hook)

	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "shop", []uuid.UUID{c.Project.ID}, devID, "app:read", "environment:webhooks@qa")
	var list struct {
		Webhooks []webhookView `json:"webhooks"`
	}
	dev.must(200, "GET", qaPath+"/webhooks", nil).json(t, &list)
	if len(list.Webhooks) != 0 {
		t.Fatalf("qa lists staging's webhook: %+v", list.Webhooks)
	}
	if r := dev.do("GET", c.envPath()+"/webhooks", nil); r.Status != 403 {
		t.Fatalf("webhooks of an environment without the permission: %d", r.Status)
	}
	// Another environment's webhook can't be reached through this one.
	admin.must(404, "PATCH", qaPath+"/webhooks/"+hook.ID.String(), webhookRequest{Name: "x", URL: "https://ci.test", Events: webhookEvents})
	admin.must(404, "POST", qaPath+"/webhooks/"+hook.ID.String()+"/test", nil)
}
