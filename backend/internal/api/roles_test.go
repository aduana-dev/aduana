package api

import (
	"context"
	"testing"

	"aduana/backend/internal/store"
)

func TestCustomRoles(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()

	// An admin defines a role; its permissions come back in catalog order.
	var auditor roleView
	admin.must(201, "POST", "/roles", roleRequest{Label: "Read-only Ops", Description: "Watches",
		Permissions: []string{"audit:read", "cluster:read"}}).json(t, &auditor)
	if auditor.Name != "read-only-ops" || len(auditor.Permissions) != 2 || auditor.Permissions[0] != "cluster:read" {
		t.Fatalf("created %+v", auditor)
	}
	if r := admin.do("POST", "/roles", roleRequest{Label: "read-only ops"}); r.Status != 409 {
		t.Fatalf("duplicate label accepted: %d", r.Status)
	}
	// role:manage stays with admin, so no other role can grant itself more.
	if r := admin.do("POST", "/roles", roleRequest{Label: "Deputy", Permissions: []string{"role:manage"}}); r.Status != 400 {
		t.Fatalf("role:manage given to a role: %d", r.Status)
	}
	if r := admin.do("POST", "/roles", roleRequest{Label: "Odd", Permissions: []string{"app:deploy"}}); r.Status != 400 {
		t.Fatalf("project permission given to a role: %d", r.Status)
	}

	// Someone given the role gets exactly its permissions, and an edit applies at once.
	c, id := e.addUser("ops@test.local")
	admin.must(204, "PATCH", "/users/"+id.String(), updateUserRequest{Role: ptr("read-only-ops")})
	c.must(200, "GET", "/audit", nil)
	c.must(200, "GET", "/clusters", nil)
	if r := c.do("POST", "/projects", nameRequest{"Nope"}); r.Status != 403 {
		t.Fatalf("role without project:create created a project: %d", r.Status)
	}
	admin.must(200, "PUT", "/roles/read-only-ops", roleRequest{Label: "Read-only Ops", Permissions: []string{"project:create"}, AllProjects: true})
	if r := c.do("GET", "/audit", nil); r.Status != 403 {
		t.Fatalf("removed permission still works: %d", r.Status)
	}
	var shop store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Shop"}).json(t, &shop)
	var list struct{ Projects []store.Project }
	c.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 1 {
		t.Fatalf("all-projects role sees %d projects", len(list.Projects))
	}
	if r := c.do("POST", "/roles", roleRequest{Label: "Mine"}); r.Status != 403 {
		t.Fatalf("non-admin defined a role: %d", r.Status)
	}

	// Admin is fixed, admin and user can't go, and a role in use can't be deleted.
	if r := admin.do("PUT", "/roles/admin", roleRequest{Label: "Admin"}); r.Status != 409 {
		t.Fatalf("admin role edited: %d", r.Status)
	}
	for _, name := range []string{"admin", "user"} {
		if r := admin.do("DELETE", "/roles/"+name, nil); r.Status != 409 {
			t.Fatalf("%s role deleted: %d", name, r.Status)
		}
	}
	if r := admin.do("DELETE", "/roles/read-only-ops", nil); r.Status != 409 {
		t.Fatalf("role in use deleted: %d", r.Status)
	}

	// Mappings follow the role, and go when it's deleted.
	admin.must(201, "POST", "/oidc-mappings/roles", roleMappingRequest{"ops", "read-only-ops"})
	if r := admin.do("POST", "/oidc-mappings/roles", roleMappingRequest{"x", "missing"}); r.Status != 400 {
		t.Fatalf("mapped an unknown role: %d", r.Status)
	}
	admin.must(204, "PATCH", "/users/"+id.String(), updateUserRequest{Role: ptr("user")})
	admin.must(204, "DELETE", "/roles/read-only-ops", nil)
	var mappings int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM oidc_role_mappings").Scan(&mappings); err != nil {
		t.Fatal(err)
	}
	if mappings != 0 {
		t.Fatalf("%d mappings survived their role", mappings)
	}
	if !hasEvent(admin.audit(""), "role.delete", "success") {
		t.Fatal("role.delete not audited")
	}
}

// With several mapped roles, sign-in picks the most powerful.
func TestOIDCPicksStrongestMappedRole(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/roles", roleRequest{Label: "Viewer", Permissions: []string{"audit:read"}})
	admin.must(201, "POST", "/oidc-mappings/roles", roleMappingRequest{"viewers", "viewer"})
	admin.must(201, "POST", "/oidc-mappings/roles", roleMappingRequest{"sre", "platform"})
	idp.signIn(e.client(), map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada", "groups": []string{"viewers", "sre"}})
	var role string
	if err := e.app.QueryRow(context.Background(), "SELECT role FROM users WHERE email = 'ada@corp.test'").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "platform" {
		t.Fatalf("got role %s, want platform", role)
	}
}
