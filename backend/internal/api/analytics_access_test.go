package api

import (
	"context"
	"testing"
)

// Each Analytics page has a permission of its own, and a role reaches only the pages it
// holds. Images and Domains no longer come with managing registries or domains.
func TestAnalyticsPagesHaveTheirOwnPermissions(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	pages := map[string][]string{
		"analytics:overview": {"/analytics/stats", "/analytics/deployments"},
		"analytics:security": {"/analytics/security", "/analytics/security/ignores"},
		"analytics:advisory": {"/analytics/advisory"},
		"analytics:activity": {"/analytics/activity"},
		"analytics:images":   {"/registry-sources/analytics"},
		"analytics:domains":  {"/domains/analytics"},
	}

	// A role without analytics permissions opens none of them, even managing registries
	// and domains.
	admin.must(201, "POST", "/roles", roleRequest{Label: "Plain", Permissions: []string{"registry:manage", "domain:manage"}})
	plain, _ := e.signIn("plain@test.local", "plain")
	for _, paths := range pages {
		for _, p := range paths {
			if r := plain.do("GET", p, nil); r.Status != 403 {
				t.Errorf("%s without its permission: %d", p, r.Status)
			}
		}
	}

	// A role with one permission opens that page's endpoints and no other's.
	for perm := range pages {
		label := "Only " + perm[len("analytics:"):]
		var role roleView
		admin.must(201, "POST", "/roles", roleRequest{Label: label, Permissions: []string{perm}}).json(t, &role)
		c, _ := e.signIn(role.Name+"@test.local", role.Name)
		for other, paths := range pages {
			want := 403
			if other == perm {
				want = 200
			}
			for _, p := range paths {
				if r := c.do("GET", p, nil); r.Status != want {
					t.Errorf("%s with only %s: want %d, got %d", p, perm, want, r.Status)
				}
			}
		}
	}

	// Admin holds every one.
	for _, paths := range pages {
		for _, p := range paths {
			admin.must(200, "GET", p, nil)
		}
	}
}

// Upgrading keeps every role's Analytics pages: the project-scoped ones go to every role,
// Images and Domains to roles managing registries or domains. Going down removes them.
func TestAnalyticsPermissionsMigration(t *testing.T) {
	db, provider := migrationDB(t)
	ctx := context.Background()
	if _, err := provider.UpTo(ctx, 74); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO roles (name, label, permissions) VALUES
	  ('registries', 'Registries', '{registry:manage}'), ('edge', 'Edge', '{domain:manage,audit:read}')`); err != nil {
		t.Fatal(err)
	}
	read := func(role string) string {
		t.Helper()
		var out string
		if err := db.QueryRowContext(ctx, `SELECT array_to_string(permissions, ' ') FROM roles WHERE name = $1`, role).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if _, err := provider.UpTo(ctx, 75); err != nil {
		t.Fatal(err)
	}
	const pages = "analytics:overview analytics:security analytics:advisory analytics:activity"
	for role, want := range map[string]string{
		"user":       "project:create team:create " + pages,
		"registries": "registry:manage " + pages + " analytics:images",
		"edge":       "domain:manage audit:read " + pages + " analytics:domains",
	} {
		if got := read(role); got != want {
			t.Errorf("%s after: %q, want %q", role, got, want)
		}
	}
	if _, err := provider.DownTo(ctx, 74); err != nil {
		t.Fatal(err)
	}
	for role, want := range map[string]string{"user": "project:create team:create", "registries": "registry:manage", "edge": "domain:manage audit:read"} {
		if got := read(role); got != want {
			t.Errorf("%s after going down: %q, want %q", role, got, want)
		}
	}
}
