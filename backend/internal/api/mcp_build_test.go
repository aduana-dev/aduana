package api

import (
	"context"
	"strings"
	"testing"

	"aduana/backend/internal/config"
	"aduana/backend/internal/mcpsrv"
	"aduana/backend/internal/render"
)

// A repo doesn't need a Dockerfile, and MCP clients are told so when they're refused for
// lacking one. They can also change how an existing app is built.
func TestMCPBuildSettings(t *testing.T) {
	e := newEnv(t, withBuildpacks, func(c *config.Config) {
		c.PublicURL = "http://localhost"
		c.MCP = config.MCP{Enabled: true, ConnectionDays: 7}
	})
	admin, _ := e.signInAdmin()
	setup := e.setupBuilds(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("write").access)
	in := func(app string, extra map[string]any) map[string]any {
		out := map[string]any{"project": "Shop", "environment": "staging", "app": app}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	create := func(repo map[string]any) map[string]any {
		repo["url"], repo["branch"] = setup.git.URL+"/scm/shop/web.git", "main"
		return map[string]any{"project": "Shop", "environment": "staging", "name": "api", "repo": repo}
	}

	// "web" runs from its Dockerfile once deployed, so changes to it wait for a deploy.
	setup.deploy(admin)
	e.tick()
	build, _ := setup.agent.readBuild()
	setup.agent.finishBuild(build.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("web deployed", func() bool { return e.deployedRevision(setup.app) != nil })

	if msg := callTool(t, s, "create_app", create(map[string]any{"dockerfile": "nope/Dockerfile"}), true, nil); !strings.Contains(msg, "set builder to buildpacks") {
		t.Fatalf("missing Dockerfile: %s", msg)
	}
	// A mistyped branch isn't a reason to give up on the Dockerfile.
	typo := create(map[string]any{})
	typo["repo"].(map[string]any)["branch"] = "mian"
	if msg := callTool(t, s, "create_app", typo, true, nil); !strings.Contains(msg, "no branch called mian") || strings.Contains(msg, "buildpacks") {
		t.Fatalf("missing branch: %s", msg)
	}
	// Static site settings without buildpacks would be dropped, so they're refused.
	if msg := callTool(t, s, "create_app", create(map[string]any{"staticScript": "build", "staticOutput": "dist"}), true, nil); !strings.Contains(msg, "only apply with buildpacks") {
		t.Fatalf("static site with a Dockerfile: %s", msg)
	}
	callTool(t, s, "create_app", create(map[string]any{"dockerfile": "nope/Dockerfile", "builder": "buildpacks"}), false, nil)

	source := func(app string) (got mcpsrv.AppOut) {
		t.Helper()
		callTool(t, s, "get_app", in(app, nil), false, &got)
		return got
	}

	callTool(t, s, "update_app_build", in("web", map[string]any{"context": "services/web", "waitForCi": true}), false, nil)
	var saved mcpsrv.SavedOut
	callTool(t, s, "update_app_build", in("web", map[string]any{"builder": "buildpacks", "staticScript": "build", "staticOutput": "dist"}), false, &saved)
	if len(saved.Pending) == 0 {
		t.Fatalf("nothing pending: %+v", saved)
	}
	// What isn't named stays, half of the static site settings included.
	callTool(t, s, "update_app_build", in("web", map[string]any{"staticOutput": "public"}), false, nil)
	got := source("web").Repo
	if got.Builder != "buildpacks" || got.Branch != "main" || got.Context != "services/web" || !got.WaitForCI ||
		got.StaticSite == nil || got.StaticSite.Script != "build" || got.StaticSite.Output != "public" {
		t.Fatalf("buildpacks: %+v", got)
	}
	// Clients fill in what they don't mean to change with empty values: those keep it.
	callTool(t, s, "update_app_build", in("web", map[string]any{"builder": "", "branch": "", "dockerfile": "", "context": "", "target": "",
		"staticScript": "", "staticOutput": "", "clear": []string{}, "waitForCi": false}), false, nil)
	if got = source("web").Repo; got.Builder != "buildpacks" || got.StaticSite == nil || got.Context != "services/web" || got.WaitForCI {
		t.Fatalf("empty values changed something else: %+v", got)
	}
	callTool(t, s, "update_app_build", in("web", map[string]any{"clear": []string{"staticSite"}}), false, nil)
	if got = source("web").Repo; got.StaticSite != nil || got.Builder != "buildpacks" {
		t.Fatalf("static site kept: %+v", got)
	}

	for want, args := range map[string]map[string]any{
		"name at least one":          {},
		"only apply to Dockerfile":   {"target": "runtime"},
		"set builder to buildpacks":  {"builder": "dockerfile", "dockerfile": "nope/Dockerfile"},
		"only apply with buildpacks": {"builder": "dockerfile", "staticOutput": "dist"},
		"no branch called relase":    {"branch": "relase"},
		"can't be cleared":           {"clear": []string{"branch"}},
	} {
		if msg := callTool(t, s, "update_app_build", in("web", args), true, nil); !strings.Contains(msg, want) {
			t.Fatalf("%v: %s", args, msg)
		}
	}

	callTool(t, s, "update_app_build", in("web", map[string]any{"builder": "dockerfile", "target": "runtime"}), false, nil)
	if got = source("web").Repo; got.Builder == "buildpacks" || got.Target != "runtime" || got.Dockerfile != "Dockerfile" {
		t.Fatalf("back to the Dockerfile: %+v", got)
	}

	// A template made from the app builds it the same way.
	platform, platformID := e.addUser("platform@test.local", "Platform")
	e.joinDevelopers(platformID)
	ps := e.mcpSession(platform.mcpConnect("write").access)
	callTool(t, ps, "create_template", map[string]any{"name": "Web", "category": "Stacks",
		"fromApps": map[string]any{"project": "Shop", "environment": "staging", "apps": []string{"web"}}}, false, nil)
	var folder, target string
	if err := e.app.QueryRow(context.Background(), `SELECT draft->'services'->0->'repo'->>'context', draft->'services'->0->'repo'->>'target' FROM templates WHERE name = 'Web'`).Scan(&folder, &target); err != nil {
		t.Fatal(err)
	}
	if folder != "services/web" || target != "runtime" {
		t.Fatalf("template builds %q, stage %q", folder, target)
	}

	callTool(t, s, "update_app_build", in("web", map[string]any{"clear": []string{"target"}}), false, nil)
	if got = source("web").Repo; got.Target != "" {
		t.Fatalf("stage kept: %+v", got)
	}

	e.createApp(admin, setup.cluster, "proxy", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	if msg := callTool(t, s, "update_app_build", in("proxy", map[string]any{"builder": "buildpacks"}), true, nil); !strings.Contains(msg, "isn't built from a repo") {
		t.Fatalf("image app: %s", msg)
	}
}
