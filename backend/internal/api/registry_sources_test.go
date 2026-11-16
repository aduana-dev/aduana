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
		Source *struct{ Name string } `json:"source"`
	}
	dev.must(200, "GET", "/registry-sources/match?image=nexus.corp:8443/team-a/api:1.0", nil).json(t, &match)
	if match.Source == nil || match.Source.Name != "Team A" {
		t.Fatalf("match: %+v", match.Source)
	}
	dev.must(200, "GET", "/registry-sources/match?image=nexus.corp:8443/other/api:1.0", nil).json(t, &match)
	if match.Source == nil || match.Source.Name != "Nexus prod" {
		t.Fatalf("broad match: %+v", match.Source)
	}
	match.Source = nil
	dev.must(200, "GET", "/registry-sources/match?image=nginx:1.25", nil).json(t, &match)
	if match.Source != nil {
		t.Fatalf("nginx matched %+v", match.Source)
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

	// A new source reaches running apps without a deploy.
	var ghcr registrySourceView
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "GHCR", Provider: "ghcr", Address: "ghcr.io", Username: "bot", Secret: "ghcr-token"}).json(t, &ghcr)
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
