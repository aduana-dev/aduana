package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"aduana/backend/migrations"
)

// Groups become roles and teams: Admin and Platform members get those roles, Developer
// and custom groups become teams with their members, permissions and projects, and IdP
// group mappings follow.
func TestGroupsMigrateToRolesAndTeams(t *testing.T) {
	adminURL := os.Getenv("ADUANA_TEST_ADMIN_URL")
	if adminURL == "" {
		t.Skip("ADUANA_TEST_ADMIN_URL is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "aduana_test_" + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER aduana_owner"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") }()
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("aduana_owner", "aduana_owner_dev")
	u.Path = "/" + name
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 29); err != nil {
		t.Fatal(err)
	}

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user := func(email string) string {
		t.Helper()
		var id string
		err := db.QueryRowContext(ctx, `INSERT INTO users (email, display_name, oidc_issuer, oidc_subject)
			VALUES ($1, $1, 'http://idp.test', $1) RETURNING id`, email).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	group := func(name string) string {
		t.Helper()
		var id string
		if err := db.QueryRowContext(ctx, `SELECT id FROM groups WHERE name = $1`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	adminID, platformID, devID, scopedID := user("admin@t"), user("platform@t"), user("dev@t"), user("scoped@t")
	exec(`INSERT INTO projects (name, slug) VALUES ('Alpha', 'alpha'), ('Beta', 'beta')`)
	exec(`INSERT INTO group_members (group_id, user_id, source) VALUES ($1, $2, 'manual'), ($3, $4, 'oidc'), ($5, $6, 'manual')`,
		group("Admin"), adminID, group("Platform"), platformID, group("Developer"), devID)
	exec(`INSERT INTO groups (name, all_projects) VALUES ('Alpha team', false)`)
	alpha := group("Alpha team")
	exec(`INSERT INTO group_permissions (group_id, permission) VALUES ($1, 'project:read'), ($1, 'app:deploy'), ($1, 'cluster:manage')`, alpha)
	exec(`INSERT INTO group_scopes (group_id, project_id) SELECT $1, id FROM projects WHERE slug = 'alpha'`, alpha)
	exec(`INSERT INTO group_members (group_id, user_id, source) VALUES ($1, $2, 'manual')`, alpha, scopedID)
	exec(`INSERT INTO oidc_group_mappings (claim_value, group_id) VALUES ('ops', $1), ('eng', $2)`, group("Platform"), alpha)

	if _, err := provider.UpTo(ctx, 30); err != nil {
		t.Fatal(err)
	}

	roles := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT email, role || '/' || role_source FROM users`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var email, role string
		if err := rows.Scan(&email, &role); err != nil {
			t.Fatal(err)
		}
		roles[email] = role
	}
	want := map[string]string{"admin@t": "admin/manual", "platform@t": "platform/oidc", "dev@t": "user/manual", "scoped@t": "user/manual"}
	for email, role := range want {
		if roles[email] != role {
			t.Errorf("%s: role %q, want %q", email, roles[email], role)
		}
	}

	projectsOf := func(team string) []string {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT p.slug FROM project_teams pt JOIN projects p ON p.id = pt.project_id
			JOIN teams t ON t.id = pt.team_id WHERE t.name = $1 ORDER BY p.slug`, team)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	if got := projectsOf("Developers"); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("Developers projects: %v", got)
	}
	if got := projectsOf("Alpha team"); !slices.Equal(got, []string{"alpha"}) {
		t.Errorf("Alpha team projects: %v", got)
	}
	var perms []string
	rows, err = db.QueryContext(ctx, `SELECT permission FROM team_member_permissions WHERE user_id = $1 ORDER BY permission`, scopedID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		_ = rows.Scan(&p)
		perms = append(perms, p)
	}
	if !slices.Equal(perms, []string{"app:deploy"}) {
		t.Errorf("scoped member permissions: %v", perms) // project:read is implied, cluster:manage is a role's
	}
	var devPerms int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM team_member_permissions WHERE user_id = $1`, devID).Scan(&devPerms); err != nil {
		t.Fatal(err)
	}
	if devPerms == 0 {
		t.Error("developer lost their project permissions")
	}
	var roleMap, teamMap string
	if err := db.QueryRowContext(ctx, `SELECT claim_value || '=' || role FROM oidc_role_mappings`).Scan(&roleMap); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT m.claim_value || '=' || t.name FROM oidc_team_mappings m JOIN teams t ON t.id = m.team_id`).Scan(&teamMap); err != nil {
		t.Fatal(err)
	}
	if roleMap != "ops=platform" || teamMap != "eng=Alpha team" {
		t.Errorf("mappings: %s, %s", roleMap, teamMap)
	}
}
