package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"aduana/backend/internal/authz"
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
	for _, rt := range (&Server{}).Routes() {
		name := handlerName(rt.Handler)
		mutating := rt.Method != "GET" || strings.HasSuffix(rt.Path, "/oidc/callback")
		if !mutating {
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
	retired := map[string]bool{"app:network_policies": true, "app:logs": true} // 00038; 00059 made app:logs app:observability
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
