package api

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/ecr"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// nextBundle waits for the next bundle nudge and returns the bundle's text and the values
// sealed with it, as the agent would see them.
func (a *fakeAgent) nextBundle() (string, map[string][]byte) {
	a.t.Helper()
	var nudge interface {
		GetScope() string
		GetRevision() int64
	}
	for nudge == nil {
		if n := a.mustRead().GetRevisionAvailable(); n != nil {
			nudge = n
		}
	}
	payload, b := a.fetch(nudge.GetScope(), nudge.GetRevision())
	return string(joined(payload)), a.openSecrets(b)
}

func sealed(values map[string][]byte) string {
	var all []string
	for k, v := range values {
		all = append(all, k+"="+string(v))
	}
	return strings.Join(all, "\n")
}

func TestRegistrySourcesAreManagedAndMatched(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	nexus := registrySourceRequest{Name: "Nexus", Provider: "nexus", Address: "https://Nexus.corp:8443/", Username: "robot", Secret: "nexus-secret"}
	var created registrySourceView
	admin.must(201, "POST", "/registry-sources", nexus).json(t, &created)
	if created.Address != "nexus.corp:8443" {
		t.Fatalf("address: %s", created.Address)
	}
	admin.must(409, "POST", "/registry-sources", registrySourceRequest{Name: "Again", Provider: "nexus", Address: "nexus.corp:8443", Username: "u", Secret: "s"})
	admin.must(400, "POST", "/registry-sources", registrySourceRequest{Name: "No secret", Provider: "nexus", Address: "nexus2.corp", Username: "u"})
	admin.must(400, "POST", "/registry-sources", registrySourceRequest{Name: "Bad ECR", Provider: "ecr", Address: "ghcr.io", Username: "AKIA", Secret: "s"})
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "Team A", Provider: "nexus", Address: "nexus.corp:8443/team-a", Username: "team-a", Secret: "team-a-secret"})

	// An edit with no secret keeps the saved one.
	admin.must(204, "PUT", "/registry-sources/"+created.ID.String(), registrySourceRequest{Name: "Nexus prod", Provider: "nexus", Address: "nexus.corp:8443", Username: "robot"})
	src, err := e.srv.q.GetRegistrySource(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if auth, err := e.srv.sourceAuth(context.Background(), src, 0); err != nil || auth.Password != "nexus-secret" {
		t.Fatalf("saved secret: %+v %v", auth, err)
	}

	list := admin.must(200, "GET", "/registry-sources", nil)
	if containsAny(string(list.Body), "nexus-secret", "team-a-secret") {
		t.Fatalf("the list shows a secret: %s", list.Body)
	}

	// Developers can't manage sources, but can see which one an image would use.
	dev, _ := e.addUser("dev@test.local", "Developer")
	dev.must(403, "GET", "/registry-sources", nil)
	dev.must(403, "POST", "/registry-sources", nexus)
	var match struct {
		Source   *struct{ Name string } `json:"source"`
		Allowed  bool                   `json:"allowed"`
		Registry string                 `json:"registry"`
	}
	dev.must(200, "GET", "/registry-sources/match?image=nexus.corp:8443/team-a/api:1.0", nil).json(t, &match)
	if match.Source == nil || match.Source.Name != "Team A" {
		t.Fatalf("match: %+v", match.Source)
	}
	dev.must(200, "GET", "/registry-sources/match?image=nexus.corp:8443/other/api:1.0", nil).json(t, &match)
	if match.Source == nil || match.Source.Name != "Nexus prod" {
		t.Fatalf("broad match: %+v", match.Source)
	}
	// Docker Hub is listed from the start, without credentials.
	dev.must(200, "GET", "/registry-sources/match?image=nginx:1.25", nil).json(t, &match)
	if match.Source == nil || match.Source.Name != "Docker Hub" || !match.Allowed {
		t.Fatalf("nginx: %+v", match)
	}
	match.Source = nil
	dev.must(200, "GET", "/registry-sources/match?image=quay.io/acme/api:1", nil).json(t, &match)
	if match.Source != nil || match.Allowed || match.Registry != "quay.io" {
		t.Fatalf("quay.io: %+v", match)
	}

	for _, ev := range admin.audit("") {
		if containsAny(string(ev.Changes), "nexus-secret", "team-a-secret") {
			t.Fatalf("audit %s leaks a registry secret", ev.Action)
		}
	}
	if !hasEvent(admin.audit(""), "registry_source.update", "success") {
		t.Fatal("edit not audited")
	}
}

func TestRegistrySourcesGiveAppsPullSecrets(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	var broad, team registrySourceView
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "Nexus", Provider: "nexus", Address: "nexus.corp:8443", Username: "robot", Secret: "nexus-secret"}).json(t, &broad)
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "Team A", Provider: "nexus", Address: "nexus.corp:8443/team-a", Username: "team-a", Secret: "team-a-secret"}).json(t, &team)

	// The developer only types the image.
	e.createApp(admin, c, "api", render.AppSpec{Image: "nexus.corp:8443/team-a/api:1.0"})
	e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1"})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})
	text, values := agent.nextBundle()
	if !strings.Contains(text, pullSecretPrefix+team.ID.String()) || strings.Contains(text, pullSecretPrefix+broad.ID.String()) {
		t.Fatalf("bundle doesn't pull with the narrowest source: %s", text)
	}
	if v := sealed(values); !strings.Contains(v, `"username":"team-a"`) || !strings.Contains(v, "nexus.corp:8443/team-a") {
		t.Fatalf("pull secret: %s", v)
	}

	// ghcr.io is listed without credentials, so web pulls without a secret.
	var listed struct {
		Sources []registrySourceView `json:"sources"`
	}
	admin.must(200, "GET", "/registry-sources", nil).json(t, &listed)
	var ghcr registrySourceView
	for _, src := range listed.Sources {
		if src.Address == "ghcr.io" {
			ghcr = src
		}
	}
	if !ghcr.Anonymous || strings.Contains(text, pullSecretPrefix+ghcr.ID.String()) {
		t.Fatalf("ghcr.io: %+v, bundle: %s", ghcr, text)
	}

	// Giving it credentials reaches running apps without a deploy.
	admin.must(204, "PUT", "/registry-sources/"+ghcr.ID.String(), registrySourceRequest{Name: "GHCR", Provider: "ghcr", Address: "ghcr.io", Username: "bot", Secret: "ghcr-token"})
	text, values = agent.nextBundle()
	if !strings.Contains(text, pullSecretPrefix+ghcr.ID.String()) || !strings.Contains(sealed(values), "ghcr-token") {
		t.Fatalf("new source not applied: %s", text)
	}

	// Deleting the narrow source falls back to the broad one.
	admin.must(204, "DELETE", "/registry-sources/"+team.ID.String(), nil)
	text, values = agent.nextBundle()
	if strings.Contains(text, pullSecretPrefix+team.ID.String()) || !strings.Contains(text, pullSecretPrefix+broad.ID.String()) || !strings.Contains(sealed(values), `"username":"robot"`) {
		t.Fatalf("after delete: %s", text)
	}
}

func TestECRSourcesUseFreshTokens(t *testing.T) {
	e := newEnv(t)
	var calls atomic.Int32
	e.srv.getECRToken = func(_ context.Context, host, accessKey, secretKey string) (ecr.Token, error) {
		calls.Add(1)
		if host != "123456789012.dkr.ecr.eu-west-1.amazonaws.com" || accessKey != "AKIAEXAMPLE" || secretKey != "aws-secret" {
			t.Errorf("token request: %s %s %s", host, accessKey, secretKey)
		}
		return ecr.Token{Password: "ecr-token", ExpiresAt: time.Now().Add(12 * time.Hour)}, nil
	}
	tags := &fakeTags{}
	tags.set("1.0.0", "1.1.0")
	e.srv.listTags = tags.list
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	var src registrySourceView
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "ECR", Provider: "ecr",
		Address: "123456789012.dkr.ecr.eu-west-1.amazonaws.com", Username: "AKIAEXAMPLE", Secret: "aws-secret"}).json(t, &src)

	var test testResult
	admin.must(200, "POST", "/registry-sources/test", testRegistrySourceRequest{SourceID: &src.ID, Image: "123456789012.dkr.ecr.eu-west-1.amazonaws.com/shop/api:1.0.0",
		registrySourceRequest: registrySourceRequest{Provider: "ecr", Address: src.Address, Username: "AKIAEXAMPLE"}}).json(t, &test)
	if !test.OK || tags.auth.Username != "AWS" || tags.auth.Password != "ecr-token" {
		t.Fatalf("test: %+v, signed in as %+v", test, tags.auth)
	}
	calls.Store(0) // A test signs in on its own; what follows shares one token.

	var api store.App
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "api", Spec: render.AppSpec{Image: "123456789012.dkr.ecr.eu-west-1.amazonaws.com/shop/api:1.0.0"},
		AutoDeploy: &autoDeployRequest{Enabled: true, Policy: "semver"}}).json(t, &api)
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})
	if _, values := agent.nextBundle(); !strings.Contains(sealed(values), "ecr-token") {
		t.Fatalf("pull secret: %s", sealed(values))
	}
	tags.auth = imagewatch.Auth{}
	e.pollNow()
	if _, spec := e.appState(api.ID); spec.Image != "123456789012.dkr.ecr.eu-west-1.amazonaws.com/shop/api:1.1.0" || tags.auth.Password != "ecr-token" {
		t.Fatalf("auto-deploy: %s, signed in as %+v", spec.Image, tags.auth)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("asked AWS %d times; the token should be reused", n)
	}

	// Pull secrets are re-issued before tokens expire, and not more often.
	ctx := audit.WithActor(context.Background(), audit.System)
	e.srv.refreshECR(ctx)
	agent.nextBundle()
	e.srv.refreshECR(ctx)
	if !hasEvent(admin.audit(""), "registry_source.refresh", "success") {
		t.Fatal("refresh not audited")
	}
	var refreshes int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM audit_events WHERE action = 'registry_source.refresh'").Scan(&refreshes); err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 {
		t.Fatalf("refreshed %d times", refreshes)
	}
}

// allowRegistry lists a registry without credentials, so tests can run images from it.
func (e *env) allowRegistry(admin *client, address string) registrySourceView {
	e.t.Helper()
	var v registrySourceView
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: address, Provider: "generic", Address: address, Anonymous: true}).json(e.t, &v)
	return v
}

func TestOnlyAllowedRegistriesDeploy(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)

	// The best-known public registries are listed from the start, without credentials.
	var listed struct {
		Sources []registrySourceView `json:"sources"`
	}
	admin.must(200, "GET", "/registry-sources", nil).json(t, &listed)
	defaults := map[string]bool{}
	for _, src := range listed.Sources {
		defaults[src.Address] = src.Anonymous
	}
	for _, address := range []string{"index.docker.io", "ghcr.io", "gcr.io", "mcr.microsoft.com"} {
		if !defaults[address] {
			t.Fatalf("%s isn't listed by default: %+v", address, listed.Sources)
		}
	}
	for i, image := range []string{"nginx:1.25", "ghcr.io/acme/web:1", "gcr.io/distroless/static:nonroot", "mcr.microsoft.com/dotnet/aspnet:8.0"} {
		e.createApp(admin, c, "ok"+string(rune('a'+i)), render.AppSpec{Image: image})
	}

	// An image from anywhere else can't be saved on a new app, or put on an existing one.
	app := createAppRequest{Name: "api", Spec: render.AppSpec{Image: "quay.io/acme/api:1"}}
	if r := admin.must(403, "POST", c.envPath()+"/apps", app); !strings.Contains(string(r.Body), "quay.io isn't an allowed image registry") {
		t.Fatalf("refusal: %s", r.Body)
	}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.25"})
	admin.must(403, "PUT", c.envPath()+"/apps/"+web.ID.String(), updateAppRequest{Spec: render.AppSpec{Image: "quay.io/acme/web:1"}})

	// Listing the registry, even without credentials, allows it.
	quay := e.allowRegistry(admin, "quay.io/acme")
	admin.must(403, "POST", c.envPath()+"/apps", createAppRequest{Name: "other", Spec: render.AppSpec{Image: "quay.io/other/api:1"}})
	var api store.App
	admin.must(201, "POST", c.envPath()+"/apps", app).json(t, &api)
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})
	if app, _ := e.appState(api.ID); app.DeployedRevision == nil {
		t.Fatal("api didn't deploy")
	}

	// Once the registry leaves the list the app keeps running and its other settings still
	// save, but it can't be deployed, alone or with the environment, or rolled back.
	admin.must(204, "DELETE", "/registry-sources/"+quay.ID.String(), nil)
	admin.must(204, "PUT", c.envPath()+"/apps/"+api.ID.String(), updateAppRequest{Spec: render.AppSpec{Image: "quay.io/acme/api:1", Variables: map[string]string{"A": "1"}}})
	appPath := c.envPath() + "/apps/" + api.ID.String()
	admin.must(403, "POST", appPath+"/deploy", nil)
	if r := admin.must(403, "POST", c.envPath()+"/deploy", map[string]string{}); !strings.Contains(string(r.Body), "api can't run quay.io/acme/api:1") {
		t.Fatalf("refusal: %s", r.Body)
	}
	admin.must(403, "POST", appPath+"/rollback", rollbackRequest{Revision: 1})
	if app, _ := e.appState(api.ID); app.DeployedRevision == nil || *app.DeployedRevision != 1 {
		t.Fatalf("deployed revision: %v", app.DeployedRevision)
	}

	// Other apps in the environment aren't held back by it.
	admin.must(204, "PUT", c.envPath()+"/apps/"+api.ID.String(), updateAppRequest{Spec: render.AppSpec{Image: "nginx:1.26"}})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})
}

func TestRegistryAnalytics(t *testing.T) {
	e := newEnv(t)
	measured := map[string]int{}
	e.srv.imageSize = func(_ context.Context, image string, _ imagewatch.Auth) (imagewatch.Size, error) {
		measured[image]++
		if strings.HasPrefix(image, "quay.io/") {
			return imagewatch.Size{}, context.DeadlineExceeded
		}
		return imagewatch.Size{Bytes: 50 << 20, Layers: 7, Platform: "linux/amd64"}, nil
	}
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	quay := e.allowRegistry(admin, "quay.io")
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.25"})
	e.createApp(admin, c, "legacy", render.AppSpec{Image: "quay.io/acme/legacy:3"})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})
	admin.must(204, "DELETE", "/registry-sources/"+quay.ID.String(), nil)
	// web waits to deploy another image; the draft never ran.
	admin.must(204, "PUT", c.envPath()+"/apps/"+web.ID.String(), updateAppRequest{Spec: render.AppSpec{Image: "nginx:1.26"}})
	e.createApp(admin, c, "draft", render.AppSpec{Image: "ghcr.io/acme/draft"})

	if n, err := e.srv.measureImages(context.Background(), 10); err != nil || n != 4 {
		t.Fatalf("measured %d: %v", n, err)
	}
	// Nothing is read twice while it's fresh.
	if n, err := e.srv.measureImages(context.Background(), 10); err != nil || n != 0 || measured["nginx:1.25"] != 1 {
		t.Fatalf("measured again %d: %v %v", n, err, measured)
	}

	var out struct {
		Registries []registrySourceView `json:"registries"`
		Images     []imageUse           `json:"images"`
	}
	admin.must(200, "GET", "/registry-sources/analytics", nil).json(t, &out)
	if len(out.Registries) != 4 {
		t.Fatalf("registries: %+v", out.Registries)
	}
	got := map[string]imageUse{}
	for _, u := range out.Images {
		got[u.AppName+" "+u.State] = u
	}
	if len(out.Images) != 4 {
		t.Fatalf("images: %+v", out.Images)
	}
	if u := got["web running"]; u.Image != "nginx:1.25" || u.Registry != "docker.io" || u.Repository != "library/nginx" || u.Tag != "1.25" ||
		!u.Allowed || u.SourceName != "Docker Hub" || u.SizeBytes == nil || *u.SizeBytes != 50<<20 || u.Layers != 7 {
		t.Fatalf("web: %+v", u)
	}
	if u := got["web not_deployed"]; u.Image != "nginx:1.26" || u.SizeBytes == nil {
		t.Fatalf("web's next image: %+v", u)
	}
	if u := got["legacy running"]; u.Allowed || u.SourceName != "" || u.Registry != "quay.io" || u.SizeBytes != nil || u.SizeError == "" {
		t.Fatalf("legacy: %+v", u)
	}
	if u := got["draft not_deployed"]; u.Tag != "latest" || !u.Allowed {
		t.Fatalf("draft: %+v", u)
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	dev.must(403, "GET", "/registry-sources/analytics", nil)
}
