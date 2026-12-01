package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// developerPermissions are what the old Developer group held in every project.
var developerPermissions = []string{"app:read", "app:write", "app:delete", "app:deploy", "app:observability",
	"secret:write", "domain:custom"}

// addUser creates an IdP user with a live full session. "Admin" and "Platform" set the
// role, which is otherwise user. "Developer" keeps the user role and joins a Developers
// team that works on every project existing now, with developerPermissions.
func (e *env) addUser(email string, roles ...string) (*client, uuid.UUID) {
	e.t.Helper()
	role := "user"
	developer := false
	for _, r := range roles {
		switch r {
		case "Admin", "Platform":
			role = strings.ToLower(r)
		case "Developer":
			developer = true
		default:
			e.t.Fatalf("unknown role %q", r)
		}
	}
	c, id := e.signIn(email, role)
	if developer {
		e.joinDevelopers(id)
	}
	return c, id
}

// signIn gives the user with this email a new full session, creating them with the role
// if they don't exist yet.
func (e *env) signIn(email, role string) (*client, uuid.UUID) {
	e.t.Helper()
	ctx := context.Background()
	issuer := "http://idp.test"
	u, err := e.srv.q.GetOIDCUser(ctx, store.GetOIDCUserParams{OidcIssuer: issuer, OidcSubject: email})
	if errors.Is(err, pgx.ErrNoRows) {
		u, err = e.srv.q.CreateOIDCUser(ctx, store.CreateOIDCUserParams{Email: email, DisplayName: email,
			OidcIssuer: issuer, OidcSubject: email, Role: &role, IdpGroups: []string{}})
	}
	if err != nil {
		e.t.Fatal(err)
	}
	token, expires, err := newSession(ctx, e.srv.q, u)
	if err != nil {
		e.t.Fatal(err)
	}
	c := e.client()
	e.setCookie(c, token, expires.Unix())
	c.refresh()
	return c, u.ID
}

func (e *env) joinDevelopers(userID uuid.UUID) {
	e.t.Helper()
	ctx := context.Background()
	var team uuid.UUID
	err := e.app.QueryRow(ctx, `INSERT INTO teams (name, default_permissions) VALUES ('Developers', $1)
		ON CONFLICT (lower(name)) DO UPDATE SET name = EXCLUDED.name RETURNING id`, developerPermissions).Scan(&team)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.app.Exec(ctx, `INSERT INTO team_members (team_id, user_id, source) VALUES ($1, $2, 'manual')`, team, userID); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.app.Exec(ctx, `INSERT INTO team_member_permissions (team_id, user_id, permission)
		SELECT $1, $2, unnest(default_permissions) FROM teams WHERE id = $1`, team, userID); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.app.Exec(ctx, `INSERT INTO project_teams (project_id, team_id) SELECT id, $1 FROM projects
		ON CONFLICT DO NOTHING`, team); err != nil {
		e.t.Fatal(err)
	}
}

// addTeam creates a team through the API with one member holding perms, and gives it
// the projects. A perm of the form "app:deploy@staging,qa" is limited to environments.
func (e *env) addTeam(admin *client, name string, projects []uuid.UUID, userID uuid.UUID, perms ...string) uuid.UUID {
	e.t.Helper()
	var team store.Team
	admin.must(201, "POST", "/teams", createTeamRequest{Name: name}).json(e.t, &team)
	admin.must(204, "POST", "/teams/"+team.ID.String()+"/members", memberRequest{UserID: userID})
	grants := []authz.ProjectGrant{}
	for _, p := range perms {
		name, envs, _ := strings.Cut(p, "@")
		g := authz.ProjectGrant{Name: authz.Permission(name), Environments: []string{}}
		if envs != "" {
			g.Environments = strings.Split(envs, ",")
		}
		grants = append(grants, g)
	}
	admin.must(204, "PUT", "/teams/"+team.ID.String()+"/members/"+userID.String(), memberPermissionsRequest{Permissions: grants})
	for _, p := range projects {
		admin.must(204, "POST", "/projects/"+p.String()+"/teams", projectTeamRequest{TeamID: team.ID})
	}
	return team.ID
}

func TestUserRoleIsDeniedAndDenialIsAudited(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, devID := e.addUser("dev@test.local", "Developer")

	if r := dev.do("GET", "/oidc-mappings/teams", nil); r.Status != 403 {
		t.Fatalf("user read team mappings: %d", r.Status)
	}
	if r := dev.do("GET", "/audit", nil); r.Status != 403 {
		t.Fatalf("user read audit: %d", r.Status)
	}
	if r := dev.do("POST", "/clusters", createClusterRequest{Name: "x"}); r.Status != 403 {
		t.Fatalf("user registered a cluster: %d", r.Status)
	}
	if r := dev.do("GET", "/git-connections", nil); r.Status != 403 {
		t.Fatalf("user listed git connections: %d", r.Status)
	}
	denied := admin.audit("&outcome=denied&actorId=" + devID.String())
	if len(denied) != 4 {
		t.Fatalf("want 4 denied records, got %d", len(denied))
	}
	if denied[0].ActorLabel == "" || denied[0].ActorID == nil {
		t.Fatalf("denied record has no actor: %+v", denied[0])
	}
}

func TestUnauthenticatedAndMissingCSRF(t *testing.T) {
	e := newEnv(t)
	if r := e.client().do("GET", "/teams", nil); r.Status != 401 {
		t.Fatalf("anonymous reached teams: %d", r.Status)
	}
	admin, _ := e.signInAdmin()
	admin.csrf = ""
	if r := admin.do("POST", "/teams", createTeamRequest{Name: "X"}); r.Code() != "csrf" {
		t.Fatalf("missing CSRF accepted: %d", r.Status)
	}
}

// A user sees the projects their teams work on and the ones they created, nothing else.
func TestTeamsScopeProjects(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()

	var a, b store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Alpha"}).json(t, &a)
	admin.must(201, "POST", "/projects", nameRequest{"Beta"}).json(t, &b)

	user, userID := e.addUser("alpha@test.local")
	var list struct{ Projects []store.Project }
	user.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 0 {
		t.Fatalf("user without teams sees %+v", list.Projects)
	}
	e.addTeam(admin, "Alpha team", []uuid.UUID{a.ID}, userID, "project:delete")

	user.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 1 || list.Projects[0].ID != a.ID {
		t.Fatalf("team member sees %+v", list.Projects)
	}
	if r := user.do("DELETE", "/projects/"+b.ID.String(), nil); r.Status != 404 {
		t.Fatalf("member reached another project: %d", r.Status)
	}
	user.must(204, "DELETE", "/projects/"+a.ID.String(), nil)
	user.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 0 {
		t.Fatalf("team widened after its project was deleted: %+v", list.Projects)
	}
}

// Two members of one team hold different permissions, and a permission limited to an
// environment works only there.
func TestMemberPermissionsAndEnvironmentLimits(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	var prod store.Environment
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "production", ClusterID: c.ID}).json(t, &prod)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	prodPath := "/projects/" + c.Project.ID.String() + "/environments/" + prod.ID.String()

	ana, anaID := e.addUser("ana@test.local")
	bob, bobID := e.addUser("bob@test.local")
	team := e.addTeam(admin, "Shop", []uuid.UUID{c.Project.ID}, anaID, "app:read@staging", "app:write@staging", "app:deploy@staging")
	admin.must(204, "POST", "/teams/"+team.String()+"/members", memberRequest{UserID: bobID})
	admin.must(204, "PUT", "/teams/"+team.String()+"/members/"+bobID.String(), memberPermissionsRequest{
		Permissions: []authz.ProjectGrant{{Name: authz.AppRead, Environments: []string{}}},
	})

	var envs struct{ Environments []store.Environment }
	ana.must(200, "GET", "/projects/"+c.Project.ID.String()+"/environments", nil).json(t, &envs)
	if len(envs.Environments) != 1 || envs.Environments[0].Name != "staging" {
		t.Fatalf("ana sees environments %+v", envs.Environments)
	}
	bob.must(200, "GET", "/projects/"+c.Project.ID.String()+"/environments", nil).json(t, &envs)
	if len(envs.Environments) != 2 {
		t.Fatalf("bob sees environments %+v", envs.Environments)
	}

	ana.must(200, "GET", c.envPath()+"/apps", nil)
	if r := ana.do("GET", prodPath+"/apps", nil); r.Status != 403 {
		t.Fatalf("ana read production: %d", r.Status)
	}
	ana.must(201, "POST", c.envPath()+"/apps/"+app.ID.String()+"/duplicate", duplicateRequest{Name: "web2"})
	if r := bob.do("POST", c.envPath()+"/apps/"+app.ID.String()+"/duplicate", duplicateRequest{Name: "web3"}); r.Status != 403 {
		t.Fatalf("bob wrote without app:write: %d", r.Status)
	}
	bob.must(200, "GET", prodPath+"/apps", nil)

	// A project-wide permission can't be limited to environments.
	if r := admin.do("PUT", "/teams/"+team.String()+"/members/"+bobID.String(), memberPermissionsRequest{
		Permissions: []authz.ProjectGrant{{Name: authz.ProjectDelete, Environments: []string{"staging"}}},
	}); r.Status != 400 {
		t.Fatalf("limited project:delete to an environment: %d", r.Status)
	}
}

// Maintainers run their team; other members can't change it.
func TestTeamMaintainers(t *testing.T) {
	e := newEnv(t)
	e.signInAdmin()
	lead, _ := e.addUser("lead@test.local")
	member, memberID := e.addUser("member@test.local")

	var team store.Team
	lead.must(201, "POST", "/teams", createTeamRequest{Name: "Payments", DefaultPermissions: []string{"app:read"}}).json(t, &team)
	teamPath := "/teams/" + team.ID.String()
	lead.must(204, "POST", teamPath+"/members", memberRequest{UserID: memberID})

	var detail struct {
		Members []teamMemberView `json:"members"`
	}
	lead.must(200, "GET", teamPath, nil).json(t, &detail)
	for _, m := range detail.Members {
		if len(m.Permissions) != 1 || m.Permissions[0].Name != authz.AppRead {
			t.Fatalf("%s didn't start with the defaults: %+v", m.Email, m.Permissions)
		}
	}
	if r := member.do("PATCH", teamPath, nameRequest{"Mine now"}); r.Status != 403 {
		t.Fatalf("member renamed the team: %d", r.Status)
	}
	if r := member.do("POST", "/teams", createTeamRequest{Name: "Payments"}); r.Status != 409 {
		t.Fatalf("duplicate team name: %d", r.Status)
	}
	outsider, _ := e.addUser("outsider@test.local")
	if r := outsider.do("GET", teamPath, nil); r.Status != 404 {
		t.Fatalf("outsider read the team: %d", r.Status)
	}
	member.must(204, "DELETE", teamPath+"/members/"+memberID.String(), nil) // Anyone may leave

	// Users can't hand their project to a team they're not in.
	var p store.Project
	outsider.must(201, "POST", "/projects", nameRequest{"Side"}).json(t, &p)
	if r := outsider.do("POST", "/projects/"+p.ID.String()+"/teams", projectTeamRequest{TeamID: team.ID}); r.Status != 403 {
		t.Fatalf("project given to someone else's team: %d", r.Status)
	}
	if r := outsider.do("POST", "/projects", createProjectRequest{Name: "Other", TeamID: &team.ID}); r.Status != 403 {
		t.Fatalf("project created for someone else's team: %d", r.Status)
	}
	var q store.Project
	lead.must(201, "POST", "/projects", createProjectRequest{Name: "Ledger", TeamID: &team.ID}).json(t, &q)
	var teams struct {
		Teams []struct{ ID uuid.UUID } `json:"teams"`
	}
	lead.must(200, "GET", "/projects/"+q.ID.String()+"/teams", nil).json(t, &teams)
	if len(teams.Teams) != 1 || teams.Teams[0].ID != team.ID {
		t.Fatalf("project teams: %+v", teams.Teams)
	}
}

func TestRolesAndLockoutGuards(t *testing.T) {
	e := newEnv(t)
	admin, adminID := e.signIn(adminEmail, "admin")
	userPath := "/users/" + adminID.String()

	if r := admin.do("PATCH", userPath, updateUserRequest{Disabled: ptr(true)}); r.Status != 409 {
		t.Fatalf("self-disable accepted: %d", r.Status)
	}
	// Roles come from IdP groups, so the API can't set one.
	if r := admin.do("PATCH", userPath, map[string]any{"role": "platform"}); r.Status != 400 {
		t.Fatalf("role set by hand: %d", r.Status)
	}

	// Platform does everything but define roles.
	platform, _ := e.addUser("platform@test.local", "Platform")
	platform.must(200, "GET", "/users", nil)
	platform.must(200, "GET", "/audit", nil)
	platform.must(200, "GET", "/oidc-mappings/teams", nil)
	if r := platform.do("POST", "/roles", roleRequest{Label: "Mine"}); r.Status != 403 {
		t.Fatalf("platform defined a role: %d", r.Status)
	}

	// The last active admin can't be disabled, even by someone allowed to disable users.
	if r := platform.do("PATCH", userPath, updateUserRequest{Disabled: ptr(true)}); r.Status != 409 {
		t.Fatalf("last admin disabled: %d", r.Status)
	}
	_, secondID := e.addUser("second@test.local", "Admin")
	platform.must(204, "PATCH", userPath, updateUserRequest{Disabled: ptr(true)})
	if r := platform.do("PATCH", "/users/"+secondID.String(), updateUserRequest{Disabled: ptr(true)}); r.Status != 409 {
		t.Fatalf("last admin disabled: %d", r.Status)
	}
}

func TestDisablingUserEndsSessions(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, devID := e.addUser("dev@test.local", "Developer")
	dev.must(200, "GET", "/projects", nil)
	admin.must(204, "PATCH", "/users/"+devID.String(), updateUserRequest{Disabled: ptr(true)})
	if r := dev.do("GET", "/projects", nil); r.Status != 401 {
		t.Fatalf("disabled user still signed in: %d", r.Status)
	}
}

func TestFailedMutationRollsBackAndIsAudited(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/projects", nameRequest{"Same"})
	if r := admin.do("POST", "/projects", nameRequest{"Same"}); r.Status != 409 {
		t.Fatalf("duplicate project: %d", r.Status)
	}
	var count int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM projects").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("want 1 project, got %d", count)
	}
	if !hasEvent(admin.audit("&action=project."), "project.create", "failed") {
		t.Fatal("failed create was not audited")
	}
}

func TestUserListNeverExposesCredentials(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	r := admin.must(200, "GET", "/users", nil)
	var raw map[string]any
	if err := json.Unmarshal(r.Body, &raw); err != nil {
		t.Fatal(err)
	}
	if containsAny(string(r.Body), "oidcSubject", "tokenHash") {
		t.Fatalf("users response leaks credentials: %s", r.Body)
	}
}

func ptr[T any](v T) *T { return &v }
