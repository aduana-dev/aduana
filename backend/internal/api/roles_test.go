package api

import (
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
	c, _ := e.signIn("ops@test.local", "read-only-ops")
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

	// Admin is fixed, and admin and user can't go. A role in use can: its holders are
	// left without one (see TestOIDCPicksStrongestMappedRole).
	if r := admin.do("PUT", "/roles/admin", roleRequest{Label: "Admin"}); r.Status != 409 {
		t.Fatalf("admin role edited: %d", r.Status)
	}
	for _, name := range []string{"admin", "user"} {
		if r := admin.do("DELETE", "/roles/"+name, nil); r.Status != 409 {
			t.Fatalf("%s role deleted: %d", name, r.Status)
		}
	}
	admin.must(204, "DELETE", "/roles/read-only-ops", nil)
	if !hasEvent(admin.audit(""), "role.delete", "success") {
		t.Fatal("role.delete not audited")
	}
}
