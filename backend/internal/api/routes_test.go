package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"aduana/backend/internal/authz"
	"aduana/backend/internal/mcpsrv"
)

func handlerName(h http.HandlerFunc) string {
	full := runtime.FuncForPC(funcPC(h)).Name()
	full = strings.TrimSuffix(full, "-fm")
	return full[strings.LastIndex(full, ".")+1:]
}

// Every route declares who may reach it, and permission routes name a known permission.
func TestEveryRouteIsProtected(t *testing.T) {
	for _, rt := range (&Server{}).Routes() {
		name := rt.Method + " " + rt.Path
		switch rt.Access {
		case accessUnset:
			t.Errorf("%s declares no access rule", name)
		case accessPerm:
			if !authz.Known(string(rt.Perm)) {
				t.Errorf("%s declares unknown permission %q", name, rt.Perm)
			}
		}
		if rt.Handler == nil {
			t.Errorf("%s has no handler", name)
		}
		if strings.Contains(rt.Path, "{projectID}") && rt.Project == "" {
			t.Errorf("%s takes a project but does not scope its permission to it", name)
		}
	}
}

// Every state-changing route must reach the audit recorder. The check reads the source
// of each handler, so a new route that forgets the audit fails the build.
func TestEveryMutatingRouteIsAudited(t *testing.T) {
	bodies := map[string]*ast.FuncDecl{}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				bodies[fn.Name.Name] = fn
			}
		}
	}
	callsAudit := func(fn *ast.FuncDecl) bool {
		found := false
		ast.Inspect(fn, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "audit" &&
					(sel.Sel.Name == "Mutate" || sel.Sel.Name == "Record") {
					found = true
				}
			}
			return true
		})
		return found
	}
	// Routes that change nothing although they aren't GETs, and why.
	exempt := map[string]bool{
		"POST /oauth/register": true, // Stores nothing: the client ID is the registration, sealed
		// Issues tokens for a consent that was audited (oauth.grant). A reused code or refresh
		// token ends the connection and is audited, in revokeForReuse.
		"POST /oauth/token":         true,
		"POST /log-masking/preview": true, // Masks a sample line it is sent; stores nothing
	}
	for _, rt := range (&Server{}).Routes() {
		name := handlerName(rt.Handler)
		mutating := rt.Method != "GET" || strings.HasSuffix(rt.Path, "/oidc/callback")
		if !mutating || exempt[rt.Method+" "+rt.Path] {
			continue
		}
		fn := bodies[name]
		if fn == nil {
			t.Fatalf("no source found for handler %s", name)
		}
		if !callsAudit(fn) {
			t.Errorf("%s %s (%s) never reaches the audit recorder", rt.Method, rt.Path, name)
		}
	}
}

// The migration to teams only carries over project permissions that exist in the catalog.
func TestSeededPermissionsAreInCatalog(t *testing.T) {
	sql, err := os.ReadFile("../../migrations/00030_roles_and_teams.sql")
	if err != nil {
		t.Fatal(err)
	}
	// Permissions a later migration took away from everyone who held them, or renamed.
	retired := map[string]bool{"app:network_policies": true, "app:logs": true, "domain:custom": true, "app:manifests": true} // 00038; 00059 made app:logs app:observability; 00066; 00067
	seen := 0
	for _, m := range regexp.MustCompile(`'([a-z]+:[a-z_]+)'`).FindAllStringSubmatch(string(sql), -1) {
		seen++
		if !authz.ProjectPermission(m[1]) && !retired[m[1]] {
			t.Errorf("migration seeds unknown permission %q", m[1])
		}
	}
	if seen == 0 {
		t.Fatal("found no seeded permissions")
	}
}

// mcpRoutes is every route an MCP client may reach, written out so that opening one more
// to MCP means changing this test. Keep it to what developers do day to day: no admin
// routes, and nothing that can't be undone.
var mcpRoutes = map[string]mcpAccess{
	"GET /projects":                          mcpRead,
	"GET /projects/{projectID}/environments": mcpRead,
	"GET " + envPath + "/apps":               mcpRead,
	"GET " + envPath + "/changes":            mcpRead,
	// Phase 2: change and deploy.
	"POST " + envPath + "/apps":            mcpWrite,
	"PATCH " + appPath:                     mcpWrite,
	"PUT " + appPath + "/repo":             mcpWrite,
	"PATCH " + appPath + "/variables":      mcpWrite,
	"POST " + appPath + "/discard":         mcpWrite,
	"POST " + envPath + "/deploy":          mcpWrite,
	"POST " + appPath + "/deploy":          mcpWrite,
	"POST " + appPath + "/rollback":        mcpWrite,
	"GET " + appPath + "/base-update":      mcpRead,
	"POST " + appPath + "/base-update":     mcpWrite,
	"POST " + appPath + "/rollout/promote": mcpWrite,
	"POST " + appPath + "/restart":         mcpWrite,
	"POST " + appPath + "/stop":            mcpWrite,
	"POST " + appPath + "/start":           mcpWrite,
	"GET " + appPath + "/deployments":      mcpRead,
	"GET " + appPath + "/deploy-steps":     mcpRead,
	"GET " + appPath + "/builds":           mcpRead,
	"GET " + envPath + "/requests":         mcpRead,
	// Phase 3: debug.
	"GET " + appPath + "/logs/tail":                      mcpRead,
	"GET " + envPath + "/observability/status":           mcpRead,
	"GET " + envPath + "/observability/red":              mcpRead,
	"GET " + envPath + "/observability/logs":             mcpRead,
	"GET " + envPath + "/observability/traces":           mcpRead,
	"GET " + envPath + "/observability/traces/{traceID}": mcpRead,
	"GET " + envPath + "/alerts":                         mcpRead,
	"POST " + envPath + "/alerts/{alertID}/acknowledge":  mcpWrite,
	// Network policies, per app.
	"PUT " + appPath + "/network": mcpWrite,
	"GET /network-destinations":   mcpRead,
	// Phase 4: templates, external endpoints and custom domains.
	"GET /templates":                                     mcpRead,
	"GET /templates/{templateID}":                        mcpRead,
	"POST " + envPath + "/templates/{templateID}/deploy": mcpWrite,
	// Creating templates, for people whose role allows it.
	"POST /templates":                      mcpWrite,
	"PUT /templates/{templateID}/draft":    mcpWrite,
	"POST /templates/{templateID}/publish": mcpWrite,
	// Projects and environments, asked for on 2026-12-16. Deleting them stays in the web app.
	"GET /teams":                              mcpRead,
	"POST /projects":                          mcpWrite,
	"GET /projects/{projectID}/clusters":      mcpRead,
	"POST /projects/{projectID}/environments": mcpWrite,
	// Feedback about aduana, asked for on 2026-12-24. Read-only connections send it too.
	// Moving it along is for admins, in the web app.
	"GET /feedback":                   mcpRead,
	"GET /feedback/{feedbackID}":      mcpRead,
	"POST /feedback":                  mcpFeedback,
	"PUT /feedback/{feedbackID}/vote": mcpFeedback,
}

// Role permissions (not per project) that MCP may use. Everything else a role grants is
// platform administration and stays in the web app. template:create is here because making
// templates is part of shipping apps, asked for on 2026-12-02; project:create because
// setting up a project and its environments is too, asked for on 2026-12-16.
var mcpRolePermissions = map[authz.Permission]bool{authz.TemplateCreate: true, authz.ProjectCreate: true}

// Routes MCP must never reach, whatever else changes: they can't be undone.
var neverMCP = []string{
	"DELETE " + appPath,
	"POST " + envPath + "/deleted-apps/{appID}/restore",
	"DELETE /projects/{projectID}",
	"DELETE /feedback/{feedbackID}",
	"DELETE " + envPath,
}

func TestMCPRoutes(t *testing.T) {
	marked := map[string]mcpAccess{}
	for _, rt := range (&Server{}).Routes() {
		key := rt.Method + " " + rt.Path
		if rt.MCP == mcpNone {
			continue
		}
		marked[key] = rt.MCP
		switch {
		case rt.Access == accessPublic:
			t.Errorf("%s is public but marked for MCP", key)
		case rt.Access == accessPerm && !authz.ProjectPermission(string(rt.Perm)) && !mcpRolePermissions[rt.Perm]:
			t.Errorf("%s needs %s, which isn't a project permission: admin routes stay off MCP", key, rt.Perm)
		case rt.MCP == mcpRead && rt.Method != "GET":
			t.Errorf("%s changes something but is marked read", key)
		case rt.MCP == mcpFeedback && !strings.HasPrefix(rt.Path, "/feedback"):
			t.Errorf("%s isn't feedback, so a read-only connection must not change it", key)
		case slices.Contains(neverMCP, key):
			t.Errorf("%s can't be undone and must stay off MCP", key)
		}
		for _, prefix := range []string{"/auth", "/oauth", "/agent", "/git"} {
			if strings.HasPrefix(rt.Path, prefix) {
				t.Errorf("%s is under %s and must stay off MCP", key, prefix)
			}
		}
	}
	for key, want := range mcpRoutes {
		if marked[key] != want {
			t.Errorf("%s: want MCP access %d, got %d", key, want, marked[key])
		}
	}
	for key := range marked {
		if _, ok := mcpRoutes[key]; !ok {
			t.Errorf("%s is marked for MCP but isn't in mcpRoutes", key)
		}
	}
	// Every route a tool calls is marked, read tools only call read routes, and nothing is
	// marked that no tool calls.
	used := mcpsrv.Routes()
	for key, write := range used {
		access, ok := marked[key]
		switch {
		case !ok:
			t.Errorf("a tool calls %s, which isn't marked for MCP", key)
		case !write && access == mcpWrite:
			t.Errorf("a tool every connection gets calls %s, which changes something", key)
		}
	}
	for key := range marked {
		if _, ok := used[key]; !ok {
			t.Errorf("%s is marked for MCP but no tool calls it", key)
		}
	}
}
