package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"ek8s/backend/internal/audit"
	"ek8s/backend/internal/render"
	agentv1 "ek8s/proto/agent/v1"
)

// fakeBitbucket answers the Bitbucket Data Center REST calls ek8s makes.
type fakeBitbucket struct {
	*httptest.Server
	mu     sync.Mutex
	commit string
	calls  int
}

func newBitbucket(t *testing.T) *fakeBitbucket {
	f := &fakeBitbucket{commit: strings.Repeat("a", 40)}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer git-token" {
			w.WriteHeader(401)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/projects/SHOP/repos/web/commits"):
			f.calls++
			fmt.Fprintf(w, `{"values":[{"id":%q}]}`, f.commit)
		case strings.HasSuffix(r.URL.Path, "/projects/SHOP/repos/web/browse/Dockerfile"):
			fmt.Fprint(w, `{}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeBitbucket) push(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commit = sha
}

type buildSetup struct {
	*cluster
	agent   *fakeAgent
	git     *fakeBitbucket
	connID  uuid.UUID
	webhook string
	appPath string
	app     uuid.UUID
}

func (e *env) setupBuilds(admin *client) *buildSetup {
	e.t.Helper()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		e.t.Fatal(err)
	}
	git := newBitbucket(e.t)
	var conn struct {
		ID            uuid.UUID `json:"id"`
		WebhookSecret string    `json:"webhookSecret"`
	}
	admin.must(201, "POST", "/git-connections", gitConnectionRequest{Name: "bb", Provider: "bitbucket_dc", BaseURL: git.URL, Token: "git-token"}).json(e.t, &conn)
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/registry", registryRequest{Host: "reg.test:5000", Username: "u", Password: "registry-password", Insecure: true})
	var app struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: &repoRequest{ConnectionID: conn.ID, Repo: "SHOP/web"}}).json(e.t, &app)
	return &buildSetup{c, agent, git, conn.ID, conn.WebhookSecret, c.envPath() + "/apps/" + app.ID.String(), app.ID}
}

func (e *env) tick() {
	ctx := audit.WithActor(context.Background(), audit.System)
	e.srv.pollRepos(ctx)
	e.srv.dispatchBuilds(ctx)
}

func (a *fakeAgent) readBuild() (*agentv1.BuildPayload, map[string][]byte) {
	a.t.Helper()
	for range 10 {
		b := a.mustRead().GetStartBuild()
		if b == nil {
			continue
		}
		p := &agentv1.BuildPayload{}
		if err := proto.Unmarshal(b.Payload, p); err != nil {
			a.t.Fatal(err)
		}
		raw, ok := box.OpenAnonymous(nil, b.Secrets.Sealed, a.sealPub, a.sealPriv)
		if !ok {
			a.t.Fatal("couldn't open build credentials")
		}
		v := &agentv1.SecretValues{}
		if err := proto.Unmarshal(raw, v); err != nil {
			a.t.Fatal(err)
		}
		return p, v.Values
	}
	a.t.Fatal("no build arrived")
	return nil, nil
}

func (a *fakeAgent) finishBuild(id, digest string) {
	a.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{
		BuildId: id, Phase: "succeeded", Digest: digest, Log: "done\n",
	}}})
}

func TestNewCommitBuildsAndDeploys(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)

	e.tick()
	p, creds := s.agent.readBuild()
	if p.Commit != s.git.commit || p.Branch != "main" || !strings.HasSuffix(p.CloneUrl, "/scm/shop/web.git") {
		t.Fatalf("payload: %+v", p)
	}
	if p.Image != "reg.test:5000/shop/web:aaaaaaaaaaaa" {
		t.Fatalf("image: %s", p.Image)
	}
	if string(creds["git_token"]) != "git-token" || !strings.Contains(string(creds["registry_config"]), "reg.test:5000") {
		t.Fatalf("creds: %v", creds)
	}
	if strings.Contains(string(p.String()), "git-token") {
		t.Fatal("token in the signed payload")
	}

	digest := "sha256:" + strings.Repeat("b", 64)
	s.agent.finishBuild(p.BuildId, digest)
	var nudge *agentv1.RevisionAvailable
	for nudge == nil {
		nudge = s.agent.mustRead().GetRevisionAvailable()
	}
	payload, b := s.agent.fetch(nudge.Scope, nudge.Revision)
	text := string(joined(payload))
	if !strings.Contains(text, "reg.test:5000/shop/web@"+digest) || !strings.Contains(text, "imagePullSecrets") {
		t.Fatalf("bundle: %s", text)
	}
	if strings.Contains(string(b.Payload), "registry-password") {
		t.Fatal("registry password in the bundle")
	}
	found := false
	for _, v := range s.agent.openSecrets(b) {
		found = found || strings.Contains(string(v), "auths")
	}
	if !found {
		t.Fatal("no pull credentials delivered")
	}

	// No new commit means no new build.
	if _, err := e.app.Exec(context.Background(), "UPDATE repo_links SET last_polled_at = NULL"); err != nil {
		t.Fatal(err)
	}
	e.tick()
	var builds int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM builds").Scan(&builds); err != nil {
		t.Fatal(err)
	}
	if builds != 1 {
		t.Fatalf("rebuilt an unchanged commit: %d", builds)
	}
	for _, ev := range admin.audit("") {
		if containsAny(string(ev.Changes), "git-token", "registry-password") {
			t.Fatalf("audit %s leaks a credential", ev.Action)
		}
	}
}

func signature(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestWebhookOnlyPromptsACheckAndMustBeSigned(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	e.tick()
	s.agent.readBuild()
	before := s.git.calls

	post := func(sig string) int {
		body := []byte(`{"commit":"evil"}`)
		req, _ := http.NewRequest("POST", e.http.URL+"/api/v1/git/webhook/"+s.connID.String(), strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature", sig)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		return res.StatusCode
	}
	if code := post("sha256=forged"); code != 401 {
		t.Fatalf("forged webhook: %d", code)
	}
	e.tick()
	if s.git.calls != before {
		t.Fatal("a forged webhook caused a check")
	}
	s.git.push(strings.Repeat("c", 40))
	if code := post(signature(s.webhook, []byte(`{"commit":"evil"}`))); code != 204 {
		t.Fatalf("signed webhook: %d", code)
	}
	e.tick()
	p, _ := s.agent.readBuild()
	if p.Commit != strings.Repeat("c", 40) {
		t.Fatalf("built %s; the commit must come from the Git server, not the webhook", p.Commit)
	}
}

func TestOneClusterCannotFinishAnothersBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	e.tick()
	p, _ := s.agent.readBuild()

	var other struct {
		InstallManifest string `json:"installManifest"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{Name: "o", BaseDomain: "o.test", GatewayClass: "g", ClusterIssuer: "i"}).json(t, &other)
	evil := e.newAgentKeys()
	evil.enroll(e.client(), tokenFrom(t, other.InstallManifest))
	if err := evil.connect(); err != nil {
		t.Fatal(err)
	}
	evil.finishBuild(p.BuildId, "sha256:"+strings.Repeat("e", 64))
	var status string
	time.Sleep(300 * time.Millisecond)
	if err := e.app.QueryRow(context.Background(), "SELECT status FROM builds").Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status == "succeeded" {
		t.Fatal("another cluster finished this build")
	}
}

func TestBuildClusterRunsTheBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	var other struct {
		Cluster         clusterView `json:"cluster"`
		InstallManifest string      `json:"installManifest"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{Name: "b", BaseDomain: "b.test", GatewayClass: "g", ClusterIssuer: "i"}).json(t, &other)
	builder := e.newAgentKeys()
	builder.enroll(e.client(), tokenFrom(t, other.InstallManifest))
	if err := builder.connect(); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "PATCH", "/clusters/"+s.ID.String(), updateClusterRequest{GatewayNamespace: "gw", BuildClusterID: &other.Cluster.ID})
	e.tick()
	p, creds := builder.readBuild()
	if p.ClusterId != other.Cluster.ID.String() {
		t.Fatalf("ran on %s", p.ClusterId)
	}
	if !strings.Contains(string(creds["registry_config"]), "reg.test:5000") {
		t.Fatal("the build cluster didn't get the app cluster's registry")
	}
}

func TestRepoAppNeedsARegistryAndADockerfile(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	git := newBitbucket(t)
	var conn struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", "/git-connections", gitConnectionRequest{Name: "bb", Provider: "bitbucket_dc", BaseURL: git.URL, Token: "git-token"}).json(t, &conn)
	repo := &repoRequest{ConnectionID: conn.ID, Repo: "SHOP/web"}
	if r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: repo}); r.Status != 400 {
		t.Fatalf("no registry: %d", r.Status)
	}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/registry", registryRequest{Host: "r:5000", Username: "u", Password: "p"})
	repo.Dockerfile = "nope/Dockerfile"
	r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: repo})
	if r.Status != 400 || !strings.Contains(string(r.Body), "no nope/Dockerfile") {
		t.Fatalf("missing Dockerfile: %d %s", r.Status, r.Body)
	}
}

func TestRepoAppCannotDeployBeforeItsFirstBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	if r := admin.do("POST", s.appPath+"/deploy", map[string]any{}); r.Status != 409 {
		t.Fatalf("deployed a placeholder image: %d", r.Status)
	}
	if r := admin.do("POST", s.envPath()+"/deploy", map[string]any{}); r.Status != 409 {
		t.Fatalf("deploy-all took a placeholder image: %d", r.Status)
	}
}

func TestSavingGatewayNamespaceKeepsTheBuildCluster(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	var other struct {
		Cluster clusterView `json:"cluster"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{Name: "b", BaseDomain: "b.test", GatewayClass: "g", ClusterIssuer: "i"}).json(t, &other)
	admin.must(204, "PATCH", "/clusters/"+s.ID.String(), updateClusterRequest{GatewayNamespace: "gw", BuildClusterID: &other.Cluster.ID})
	admin.must(204, "PATCH", "/clusters/"+s.ID.String(), updateClusterRequest{GatewayNamespace: "gw2"})
	var target *uuid.UUID
	if err := e.app.QueryRow(context.Background(), "SELECT build_cluster_id FROM clusters WHERE id = $1", s.ID).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target == nil {
		t.Fatal("saving the namespace cleared the build cluster")
	}
	empty := uuid.Nil
	admin.must(204, "PATCH", "/clusters/"+s.ID.String(), updateClusterRequest{GatewayNamespace: "gw2", BuildClusterID: &empty})
	if err := e.app.QueryRow(context.Background(), "SELECT build_cluster_id FROM clusters WHERE id = $1", s.ID).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != nil {
		t.Fatal("the build cluster couldn't be cleared")
	}
}

func TestGitTokensAreNeverReturned(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	for _, path := range []string{"/git-connections", "/registries", s.appPath + "/builds"} {
		r := admin.must(200, "GET", path, nil)
		var v any
		_ = json.Unmarshal(r.Body, &v)
		if containsAny(string(r.Body), "git-token", "registry-password", "Cipher", "cipher") {
			t.Fatalf("%s leaks: %s", path, r.Body)
		}
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	if r := dev.do("PUT", "/clusters/"+s.ID.String()+"/registry", registryRequest{Host: "evil:1", Username: "u", Password: "p"}); r.Status != 403 {
		t.Fatalf("developer changed the registry: %d", r.Status)
	}
	_ = render.AppSpec{}
}
