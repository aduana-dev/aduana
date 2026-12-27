package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/config"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

func withBuildpacks(c *config.Config) {
	c.Buildpacks = config.Buildpacks{Builder: "paketo/builder:latest", BaseImage: "paketo/run:latest", Addons: []string{"paketo/rust:latest"}}
}

// buildpackApp is a connected cluster with a repo app that builds without a Dockerfile.
// The fake repo has none, so making it also shows that none is asked for.
func (e *env) buildpackApp(admin *client, agentVersion string, how builderOptions) *buildSetup {
	e.t.Helper()
	e.srv.imageDigest = func(_ context.Context, image string, _ imagewatch.Auth) (string, error) {
		return "sha256:" + strings.Repeat("d", 60) + image[len(image)-4:], nil
	}
	s := e.setupBuilds(admin)
	if _, err := e.app.Exec(context.Background(), "UPDATE clusters SET agent_version = $1 WHERE id = $2", agentVersion, s.ID); err != nil {
		e.t.Fatal(err)
	}
	var app struct {
		ID uuid.UUID `json:"id"`
	}
	how.Builder = builderBuildpacks
	req := createAppRequest{Name: "shop", Spec: render.AppSpec{Port: 9000, Command: []string{"node", "server.js"}}, Repo: &repoRequest{ConnectionID: s.connID, Repo: "shop/web", Dockerfile: "missing/Dockerfile",
		builderOptions: how, buildOptions: buildOptions{Context: "services/shop", BuildArgs: map[string]string{"NODE_ENV": "production"}}}}
	admin.must(201, "POST", s.envPath()+"/apps", req).json(e.t, &app)
	// Only the new app matters here.
	admin.must(204, "DELETE", s.appPath, nil)
	s.app, s.appPath = app.ID, s.envPath()+"/apps/"+app.ID.String()
	return s
}

func TestBuildpackBuild(t *testing.T) {
	e := newEnv(t, withBuildpacks)
	admin, _ := e.signInAdmin()
	s := e.buildpackApp(admin, "0.17.0", builderOptions{StaticSite: &staticSite{Output: "./build/"}})
	var hub uuid.UUID // Listed without a login by a migration
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM registry_sources WHERE provider = 'dockerhub'").Scan(&hub); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "PUT", "/registry-sources/"+hub.String(), registrySourceRequest{Name: "Hub", Provider: "dockerhub", Address: "docker.io", Username: "acme", Secret: "hub-login"})
	admin.must(201, "POST", "/package-registries", packageRegistryRequest{Name: "Nexus npm", Kind: "npm", Address: "https://nexus.corp/npm", Username: "ci", Secret: "npm-login"})
	admin.must(201, "POST", "/package-registries", packageRegistryRequest{Name: "Nexus Go", Kind: "go", Address: "https://nexus.corp/go", Username: "ci", Secret: "go-login"})
	s.deploy(admin)
	e.tick()
	p, values := s.agent.readBuild()
	if p.Builder != "buildpacks" || p.BuildContext != "services/shop" || p.BaseImage != "paketo/run:latest" {
		t.Fatalf("payload: %+v", p)
	}
	// By digest, so a node that kept an older builder downloads the current one.
	if !strings.HasPrefix(p.BuilderImage, "paketo/builder@sha256:") || len(p.AddonImages) != 1 || !strings.HasPrefix(p.AddonImages[0], "paketo/rust@sha256:") {
		t.Errorf("images: %s, %v", p.BuilderImage, p.AddonImages)
	}
	if want := "reg.test:5000/shop/shop:cache-" + s.app.String(); p.CacheImage != want {
		t.Errorf("cache: %s, want %s", p.CacheImage, want)
	}
	if p.BuildEnv["BP_WEB_SERVER_ROOT"] != "build" || p.BuildEnv["BP_NODE_RUN_SCRIPTS"] != "build" || p.BuildEnv["GOPROXY"] != "https://nexus.corp/go" || p.BuildArgs["NODE_ENV"] != "production" {
		t.Errorf("variables: %v, %v", p.BuildEnv, p.BuildArgs)
	}
	// Logins only ever travel sealed.
	open, _ := json.Marshal(p)
	for _, login := range []string{"hub-login", "npm-login", "go-login", "registry-password"} {
		if strings.Contains(string(open), login) {
			t.Errorf("the payload holds %s", login)
		}
	}
	if !strings.Contains(string(values["netrc"]), "go-login") || string(values["binding/aduana-npm/type"]) != "npmrc" || string(values["git_token"]) != "git-token" {
		t.Errorf("sealed: %v", sealed(values))
	}
	if c := string(values["registry_config"]); !strings.Contains(c, "reg.test:5000") || !strings.Contains(c, "hub-login") {
		t.Errorf("the steps that push can't read the base image: %s", c)
	}
	if c := string(values["pull_config"]); !strings.Contains(c, "hub-login") || strings.Contains(c, "reg.test:5000") {
		t.Errorf("downloading the builder gets the wrong logins: %s", c)
	}

	base := "docker.io/paketo/run@sha256:" + strings.Repeat("b", 64)
	digest := "sha256:" + strings.Repeat("e", 64)
	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "succeeded", Digest: digest, BaseImage: base}}})
	e.waitFor("the build", "SELECT count(*) FROM builds WHERE status = 'succeeded' AND builder = 'buildpacks' AND base_image LIKE '%sha256:bbb%' AND builder_image LIKE 'paketo/builder@%'")
	_, spec := e.appState(s.app)
	if spec.ImageBuilder != "buildpacks" || !strings.HasSuffix(spec.Image, digest) {
		t.Fatalf("deployed %s, built with %q", spec.Image, spec.ImageBuilder)
	}
	bundle, _ := s.agent.nextBundle()
	for _, want := range []string{"/cnb/lifecycle/launcher", `"PORT"`, `"9000"`} {
		if !strings.Contains(bundle, want) {
			t.Errorf("the app's manifest lacks %s", want)
		}
	}

	// Someone can't claim an image was built another way, and editing settings keeps it.
	edited := spec
	edited.ImageBuilder = ""
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": edited})
	if _, spec = e.appState(s.app); spec.ImageBuilder != "buildpacks" {
		t.Error("an edit lost how the image was built, so the app wouldn't start")
	}
}

func TestBuildpacksNeedARecentAgent(t *testing.T) {
	e := newEnv(t, withBuildpacks)
	admin, _ := e.signInAdmin()
	s := e.buildpackApp(admin, "0.16.1", builderOptions{})
	s.deploy(admin)
	e.tick()
	var message string
	if err := e.app.QueryRow(context.Background(), "SELECT message FROM builds WHERE app_id = $1 AND status = 'failed'", s.app).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(message, "without a Dockerfile") || !strings.Contains(message, minBuildpacksAgent) {
		t.Fatalf("message: %s", message)
	}
}

// The clusters may reach a registry the platform can't.
func TestABuilderThatCannotBeResolvedKeepsItsTag(t *testing.T) {
	e := newEnv(t, withBuildpacks)
	e.srv.imageDigest = func(context.Context, string, imagewatch.Auth) (string, error) { return "", errors.New("no route") }
	if got := e.srv.pinImage(context.Background(), "paketo/builder:latest"); got != "paketo/builder:latest" {
		t.Fatalf("got %s", got)
	}
	calls := 0
	e.srv.imageDigest = func(context.Context, string, imagewatch.Auth) (string, error) { calls++; return "sha256:aa", nil }
	for range 3 {
		if got := e.srv.pinImage(context.Background(), "nexus.corp:8443/builder:1"); got != "nexus.corp:8443/builder@sha256:aa" {
			t.Fatalf("got %s", got)
		}
	}
	if calls != 1 {
		t.Errorf("asked the registry %d times", calls)
	}
}

func TestBuilderOptions(t *testing.T) {
	o := builderOptions{Builder: "buildpacks", StaticSite: &staticSite{}}
	if err := o.clean(); err != nil || *o.StaticSite != (staticSite{"build", "dist"}) {
		t.Fatalf("defaults: %+v, %v", o.StaticSite, err)
	}
	old := builderOptions{StaticSite: &staticSite{}}
	if err := old.clean(); err != nil || old.Builder != "dockerfile" || old.StaticSite != nil {
		t.Fatalf("a client that doesn't know buildpacks: %+v, %v", old, err)
	}
	for name, bad := range map[string]builderOptions{
		"unknown":           {Builder: "nixpacks"},
		"escaping output":   {Builder: "buildpacks", StaticSite: &staticSite{Output: "../secrets"}},
		"absolute output":   {Builder: "buildpacks", StaticSite: &staticSite{Output: "/etc"}},
		"the source itself": {Builder: "buildpacks", StaticSite: &staticSite{Output: "."}},
		"two scripts":       {Builder: "buildpacks", StaticSite: &staticSite{Script: "a,b"}},
	} {
		if err := bad.clean(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSwitchingHowARepoBuilds(t *testing.T) {
	e := newEnv(t, withBuildpacks)
	admin, _ := e.signInAdmin()
	s := e.buildpackApp(admin, "0.17.0", builderOptions{StaticSite: &staticSite{}})
	link := func() store.RepoLink {
		l, err := e.srv.q.GetRepoLink(context.Background(), s.app)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	// A client that doesn't know the setting leaves it alone.
	admin.must(204, "PUT", s.appPath+"/repo", map[string]any{"branch": "main", "dockerfile": "missing/Dockerfile", "waitForCi": true})
	if l := link(); l.Builder != "buildpacks" || !l.StaticSite {
		t.Fatalf("link: %+v", l)
	}
	// Going back to a Dockerfile needs one.
	if r := admin.do("PUT", s.appPath+"/repo", map[string]any{"branch": "main", "dockerfile": "missing/Dockerfile", "builder": "dockerfile"}); r.Status != 400 {
		t.Fatalf("switched to a Dockerfile that isn't there: %d", r.Status)
	}
	admin.must(204, "PUT", s.appPath+"/repo", map[string]any{"branch": "main", "dockerfile": "Dockerfile", "builder": "dockerfile"})
	if l := link(); l.Builder != "dockerfile" || l.StaticSite {
		t.Fatalf("link: %+v", l)
	}
}

func TestPackageRegistries(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, _ := e.addUser("dev@test.local")
	if r := dev.do("GET", "/package-registries", nil); r.Status != 403 {
		t.Fatalf("anyone may list them: %d", r.Status)
	}
	var npm packageRegistryView
	r := admin.must(201, "POST", "/package-registries", packageRegistryRequest{Name: "Nexus npm", Kind: "npm", Address: "https://nexus.corp/npm/", Username: "ci", Secret: "npm-login"})
	r.json(t, &npm)
	list := admin.must(200, "GET", "/package-registries", nil)
	if strings.Contains(string(r.Body)+string(list.Body), "npm-login") {
		t.Fatal("the login comes back")
	}
	// One login per tool, or one of them would be lost without a word.
	admin.must(409, "POST", "/package-registries", packageRegistryRequest{Name: "Again", Kind: "npm", Address: "https://other.corp/npm", Secret: "s"})
	admin.must(201, "POST", "/package-registries", packageRegistryRequest{Name: "Scoped", Kind: "npm", Address: "https://npm.acme.dev", Scope: "@acme", Secret: "s"})
	admin.must(201, "POST", "/package-registries", packageRegistryRequest{Name: "Go", Kind: "go", Address: "https://nexus.corp/go", Username: "ci", Secret: "one"})
	admin.must(409, "POST", "/package-registries", packageRegistryRequest{Name: "Python", Kind: "pypi", Address: "https://nexus.corp/simple", Username: "ci", Secret: "two"})
	admin.must(400, "POST", "/package-registries", packageRegistryRequest{Name: "Leaky", Kind: "pypi", Address: "https://ci:pw@nexus.corp/simple", Username: "ci", Secret: "one"})

	path := "/package-registries/" + npm.ID.String()
	admin.must(204, "PUT", path, packageRegistryRequest{Name: "Nexus", Address: "https://nexus.corp/npm-group", Username: "ci"})
	files, _, err := e.srv.packageFiles(context.Background())
	if err != nil || !strings.Contains(string(files["binding/aduana-npm/.npmrc"]), "//nexus.corp/npm-group/:_auth=") {
		t.Fatalf("an edit without a password lost it: %v, %s", err, files["binding/aduana-npm/.npmrc"])
	}
	// Otherwise an edit could send the saved login to a server of someone's choosing.
	admin.must(400, "PUT", path, packageRegistryRequest{Name: "Nexus", Address: "https://evil.example/npm", Username: "ci"})
	admin.must(204, "DELETE", path, nil)
	admin.must(404, "DELETE", path, nil)
	if n := e.count("SELECT count(*) FROM audit_events WHERE action LIKE 'package_registry.%' AND changes::text LIKE '%npm-login%'"); n != 0 {
		t.Fatal("the audit log holds a login")
	}
}

// Nobody deploying an app can act on a vulnerability without a fix, or on one in a program
// that buildpacks add.
func TestTheGateSkipsWhatNobodyCanFix(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("7", 64)
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@"+digest)
	e.trivyReports(`{"Results":[
  {"Target":"debian 13","Class":"os-pkgs","Vulnerabilities":[{"VulnerabilityID":"CVE-1","PkgName":"util-linux","InstalledVersion":"2","Severity":"CRITICAL"}]},
  {"Target":"layers/paketo-buildpacks_ca-certificates/helper/helper","Class":"lang-pkgs","Type":"gobinary","Vulnerabilities":[{"VulnerabilityID":"CVE-2","PkgName":"stdlib","InstalledVersion":"1.27.4","FixedVersion":"1.27.5","Severity":"CRITICAL"}]}]}`)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, nil)

	// The helper's only counts as one in an image that buildpacks made: any image could
	// hold a file at that path.
	msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if !strings.Contains(msg, "CVE-2") || strings.Contains(msg, "CVE-1 ") {
		t.Fatalf("message: %s", msg)
	}
	if _, err := e.app.Exec(context.Background(), `INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, image_digest, builder)
		SELECT a.id, e.cluster_id, 'abc', 'x', 'succeeded', $1, 'buildpacks' FROM apps a JOIN environments e ON e.id = a.environment_id`, digest); err != nil {
		t.Fatal(err)
	}
	// An app that wants to hear about everything still can.
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "critical", "blockSecrets": true, "ignoreUnfixed": false})
	if msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{})); !strings.Contains(msg, "CVE-1") || strings.Contains(msg, "CVE-2") {
		t.Fatalf("message: %s", msg)
	}
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "low", "blockSecrets": true})
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	if n := e.count("SELECT count(*) FROM findings WHERE origin = 'os' OR origin = 'helper'"); n != 2 {
		t.Fatalf("findings that say where they come from: %d", n)
	}
}

func TestLoginsAreFoundByHost(t *testing.T) {
	raw, err := withLogins([]byte(`{"auths":{"nexus.corp/team-a":{"auth":"push"}}}`), map[string]json.RawMessage{
		"nexus.corp/mirror": json.RawMessage(`{"auth":"pull"}`), "https://index.docker.io/v1/": json.RawMessage(`{"auth":"hub"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Auths map[string]struct{ Auth string }
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	// The build must be able to push, whatever else is on the same server.
	if c.Auths["nexus.corp"].Auth != "push" || c.Auths["nexus.corp/team-a"].Auth != "push" || c.Auths["nexus.corp/mirror"].Auth != "pull" || c.Auths["https://index.docker.io/v1/"].Auth != "hub" {
		t.Fatalf("config: %s", raw)
	}
}

func TestACopiedAppBuildsTheSameWay(t *testing.T) {
	e := newEnv(t, withBuildpacks)
	admin, _ := e.signInAdmin()
	s := e.buildpackApp(admin, "0.17.0", builderOptions{StaticSite: &staticSite{Script: "bundle", Output: "out"}})
	var copied struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", s.appPath+"/duplicate", nameRequest{"copy"}).json(t, &copied)
	l, err := e.srv.q.GetRepoLink(context.Background(), copied.ID)
	if err != nil {
		t.Fatal(err)
	}
	if l.Builder != "buildpacks" || !l.StaticSite || l.StaticScript != "bundle" || l.StaticOutput != "out" || l.BuildContext != "services/shop" {
		t.Fatalf("link: %+v", l)
	}
	if a, b := cacheImage(store.Build{Image: "r.test/shop/web:1", AppID: s.app}), cacheImage(store.Build{Image: "r.test/shop/web:1", AppID: copied.ID}); a == b || a == "" {
		t.Errorf("both build from one cache: %s", a)
	}
}
