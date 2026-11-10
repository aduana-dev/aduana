package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/store"
)

// addUser creates an OIDC-style user with a live full session, in the named groups.
func (e *env) addUser(email string, groups ...string) (*client, uuid.UUID) {
	e.t.Helper()
	ctx := context.Background()
	issuer, sub := "http://idp.test", email
	u, err := e.srv.q.CreateOIDCUser(ctx, store.CreateOIDCUserParams{Email: email, DisplayName: email, OidcIssuer: &issuer, OidcSubject: &sub})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, g := range groups {
		if _, err := e.app.Exec(ctx, `INSERT INTO group_members (group_id, user_id, source)
			SELECT id, $1, 'manual' FROM groups WHERE name = $2`, u.ID, g); err != nil {
			e.t.Fatal(err)
		}
	}
	token, expires, err := newSession(ctx, e.srv.q, u, stageFull)
	if err != nil {
		e.t.Fatal(err)
	}
	c := e.client()
	e.setCookie(c, token, expires.Unix())
	c.refresh()
	return c, u.ID
}

func (e *env) groupID(name string) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM groups WHERE name = $1", name).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func TestDeveloperIsDeniedAndDenialIsAudited(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, devID := e.addUser("dev@test.local", "Developer")

	if r := dev.do("POST", "/groups", nameRequest{"Hackers"}); r.Status != 403 {
		t.Fatalf("developer created a group: %d", r.Status)
	}
	if r := dev.do("GET", "/audit", nil); r.Status != 403 {
		t.Fatalf("developer read audit: %d", r.Status)
	}
	if r := dev.do("POST", "/projects", nameRequest{"Nope"}); r.Status != 403 {
		t.Fatalf("developer created a project: %d", r.Status)
	}
	denied := admin.audit("&outcome=denied&actorId=" + devID.String())
	if len(denied) != 3 {
		t.Fatalf("want 3 denied records, got %d", len(denied))
	}
	if denied[0].ActorLabel == "" || denied[0].ActorID == nil {
		t.Fatalf("denied record has no actor: %+v", denied[0])
	}
}

func TestUnauthenticatedAndMissingCSRF(t *testing.T) {
	e := newEnv(t)
	if r := e.client().do("GET", "/groups", nil); r.Status != 401 {
		t.Fatalf("anonymous reached groups: %d", r.Status)
	}
	admin, _ := e.signInAdmin()
	admin.csrf = ""
	if r := admin.do("POST", "/groups", nameRequest{"X"}); r.Code() != "csrf" {
		t.Fatalf("missing CSRF accepted: %d", r.Status)
	}
}

func TestProjectScopes(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()

	var a, b store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Alpha"}).json(t, &a)
	admin.must(201, "POST", "/projects", nameRequest{"Beta"}).json(t, &b)

	var g store.Group
	admin.must(201, "POST", "/groups", nameRequest{"Alpha team"}).json(t, &g)
	admin.must(204, "PUT", "/groups/"+g.ID.String()+"/permissions", permissionsRequest{[]string{"project:read", "project:delete"}})
	admin.must(204, "PUT", "/groups/"+g.ID.String()+"/scope", scopeRequest{false, []uuid.UUID{a.ID}})

	user, userID := e.addUser("alpha@test.local")
	admin.must(204, "POST", "/groups/"+g.ID.String()+"/members", memberRequest{userID})

	var list struct{ Projects []store.Project }
	user.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 1 || list.Projects[0].ID != a.ID {
		t.Fatalf("scoped user sees %+v", list.Projects)
	}
	if r := user.do("DELETE", "/projects/"+b.ID.String(), nil); r.Status != 403 {
		t.Fatalf("scoped user deleted another project: %d", r.Status)
	}

	// Deleting the group's only scoped project must not widen it to every project.
	user.must(204, "DELETE", "/projects/"+a.ID.String(), nil)
	user.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 0 {
		t.Fatalf("group widened after its project was deleted: %+v", list.Projects)
	}
	if r := user.do("DELETE", "/projects/"+b.ID.String(), nil); r.Status != 403 {
		t.Fatalf("widened after delete: %d", r.Status)
	}
}

func TestLockoutGuards(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	adminGroup := e.groupID("Admin").String()
	var localID uuid.UUID
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM users WHERE is_local").Scan(&localID); err != nil {
		t.Fatal(err)
	}

	if r := admin.do("DELETE", "/groups/"+adminGroup, nil); r.Status != 409 {
		t.Fatalf("Admin group deleted: %d", r.Status)
	}
	if r := admin.do("PATCH", "/groups/"+adminGroup, nameRequest{"Owners"}); r.Status != 409 {
		t.Fatalf("Admin group renamed: %d", r.Status)
	}
	if r := admin.do("DELETE", "/groups/"+adminGroup+"/members/"+localID.String(), nil); r.Status != 409 {
		t.Fatalf("last Admin removed: %d", r.Status)
	}
	if r := admin.do("PATCH", "/users/"+localID.String(), updateUserRequest{ptr(true)}); r.Status != 409 {
		t.Fatalf("self-disable accepted: %d", r.Status)
	}
	if r := admin.do("PUT", "/groups/"+adminGroup+"/permissions", permissionsRequest{[]string{"audit:read"}}); r.Status != 409 {
		t.Fatalf("Admin lost group:manage: %d", r.Status)
	}
	if r := admin.do("PUT", "/groups/"+adminGroup+"/permissions", permissionsRequest{[]string{"made:up"}}); r.Status != 400 {
		t.Fatalf("unknown permission accepted: %d", r.Status)
	}

	// With a second Admin, the first can be removed, then the second is the last.
	second, secondID := e.addUser("second@test.local", "Admin")
	second.must(204, "DELETE", "/groups/"+adminGroup+"/members/"+localID.String(), nil)
	if r := second.do("DELETE", "/groups/"+adminGroup+"/members/"+secondID.String(), nil); r.Status != 409 {
		t.Fatalf("last Admin removed: %d", r.Status)
	}
}

func TestDisablingUserEndsSessions(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, devID := e.addUser("dev@test.local", "Developer")
	dev.must(200, "GET", "/projects", nil)
	admin.must(204, "PATCH", "/users/"+devID.String(), updateUserRequest{ptr(true)})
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
	if containsAny(string(r.Body), "passwordHash", "totpSecret", "argon2id") {
		t.Fatalf("users response leaks credentials: %s", r.Body)
	}
}

func ptr[T any](v T) *T { return &v }
