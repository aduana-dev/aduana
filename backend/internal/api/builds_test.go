package api

import (
	"cmp"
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

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// fakeBitbucket answers the Bitbucket Data Center REST calls aduana makes.
type fakeBitbucket struct {
	*httptest.Server
	mu       sync.Mutex
	commit   string
	calls    int
	statuses map[string]string // Commit to the JSON of its build statuses, for Wait for CI
	branches map[string]string // Commits of branches other than main
	prs      []fakePR          // Open pull requests to main
	prFail   bool              // Listing pull requests fails
	comments map[string]string // Comment ID to text
	posted   int               // Comments added
	public   bool              // Reads answer without a token, as for a public repo
}

func newBitbucket(t *testing.T) *fakeBitbucket {
	f := &fakeBitbucket{commit: strings.Repeat("a", 40), statuses: map[string]string{}, branches: map[string]string{}, comments: map[string]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anonymousRead := r.Header.Get("Authorization") == "" && r.Method == "GET" && f.isPublic()
		if r.Header.Get("Authorization") != "Bearer git-token" && !anonymousRead {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"errors":[{"message":"Authentication failed. Please check your credentials and try again."}]}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		// Paths and shapes follow the Bitbucket Data Center 9.4 OpenAPI file.
		const repo = "/rest/api/latest/projects/shop/repos/web"
		switch strings.ToLower(r.URL.Path) {
		case "/rest/api/latest/application-properties":
			fmt.Fprint(w, `{"displayName":"Bitbucket","version":"9.4.3"}`)
		case "/rest/api/latest/projects":
			fmt.Fprint(w, `{"values":[{"key":"SHOP","name":"Shop"},{"key":"OPS","name":"Operations"}],"isLastPage":true}`)
		case repo:
			fmt.Fprintf(w, `{"slug":"web","links":{"clone":[{"href":"%s/scm/shop/web.git","name":"http"},{"href":"ssh://git@x/shop/web.git","name":"ssh"}]}}`, "http://"+r.Host)
		case "/rest/api/latest/projects/shop/repos":
			fmt.Fprint(w, `{"values":[{"slug":"web","name":"web","project":{"key":"SHOP"}},{"slug":"api","name":"API","public":true,"project":{"key":"SHOP"}}],"isLastPage":true}`)
		case repo + "/default-branch":
			fmt.Fprint(w, `{"id":"refs/heads/main","displayId":"main","type":"BRANCH"}`)
		case repo + "/commits":
			branch, ok := strings.CutPrefix(r.URL.Query().Get("until"), "refs/heads/")
			commit := f.commit
			if branch != "main" {
				commit, ok = f.branches[branch]
			}
			if r.URL.Query().Get("limit") != "1" {
				w.WriteHeader(400)
				return
			}
			if !ok {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"errors":[{"message":"Commit 'refs/heads/x' does not exist in repository 'web'."}]}`)
				return
			}
			f.calls++
			fmt.Fprintf(w, `{"values":[{"id":%q,"message":%q}]}`, commit, "Change "+commit[:4]+"\n\nWith a body.")
		case repo + "/pull-requests":
			if f.prFail {
				w.WriteHeader(500)
				return
			}
			if r.URL.Query().Get("at") != "refs/heads/main" || r.URL.Query().Get("state") != "OPEN" {
				fmt.Fprint(w, `{"values":[],"isLastPage":true}`)
				return
			}
			values := []string{}
			for _, p := range f.prs {
				values = append(values, p.json())
			}
			fmt.Fprintf(w, `{"values":[%s],"isLastPage":true}`, strings.Join(values, ","))
		case repo + "/commits/" + strings.Repeat("0", 40):
			f.calls++
			fmt.Fprint(w, `{"id":"0000000000000000000000000000000000000000","message":"Older change\n\nRecorded before messages were."}`)
		case repo + "/browse/dockerfile":
			branch, ok := strings.CutPrefix(r.URL.Query().Get("at"), "refs/heads/")
			if r.URL.Query().Get("type") != "true" || !ok {
				w.WriteHeader(400)
				return
			}
			if _, known := f.branches[branch]; branch != "main" && !known {
				w.WriteHeader(404)
				return
			}
			fmt.Fprint(w, `{"type":"FILE"}`)
		default:
			if rest, ok := strings.CutPrefix(r.URL.Path, repo+"/pull-requests/"); ok && strings.Contains(rest, "/comments") {
				var body struct {
					Text string `json:"text"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				_, id, _ := strings.Cut(rest, "/comments")
				id = strings.TrimPrefix(id, "/")
				switch {
				case r.Method == "POST":
					f.posted++
					id = fmt.Sprint(f.posted)
					f.comments[id] = body.Text
				case r.Method == "PUT" && f.comments[id] != "":
					f.comments[id] = body.Text
				default:
					w.WriteHeader(404)
					return
				}
				fmt.Fprintf(w, `{"id":%s,"version":0}`, id)
				return
			}
			if sha, ok := strings.CutPrefix(r.URL.Path, "/rest/build-status/latest/commits/"); ok {
				fmt.Fprintf(w, `{"isLastPage":true,"values":[%s]}`, f.statuses[sha])
				return
			}
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// fakePR is a pull request from branch to main in shop/web.
type fakePR struct {
	number      int
	branch, sha string
	author      string
	draft, bot  bool
	fromProject string // SHOP, or a fork's project such as ~EVE
}

func (p fakePR) json() string {
	kind, project := "NORMAL", cmp.Or(p.fromProject, "SHOP")
	if p.bot {
		kind = "SERVICE"
	}
	return fmt.Sprintf(`{"id":%d,"title":"PR %d","draft":%t,"author":{"user":{"name":%q,"slug":%q,"type":%q}},
		"fromRef":{"displayId":%q,"latestCommit":%q,"repository":{"slug":"web","project":{"key":%q}}},
		"links":{"self":[{"href":"https://bb.test/pr/%d"}]}}`, p.number, p.number, p.draft, cmp.Or(p.author, "ana"), cmp.Or(p.author, "ana"), kind, p.branch, p.sha, project, p.number)
}

// branch adds a branch besides main, at a commit.
func (f *fakeBitbucket) branch(name, sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.branches[name] = sha
}

func (f *fakeBitbucket) isPublic() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.public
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
	admin.setBuildRegistry(c.ID, "reg.test:5000", "registry-password", true)
	var app struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: &repoRequest{ConnectionID: conn.ID, Repo: git.URL + "/scm/shop/web.git"}}).json(e.t, &app)
	return &buildSetup{c, agent, git, conn.ID, conn.WebhookSecret, c.envPath() + "/apps/" + app.ID.String(), app.ID}
}

// deploy applies the Environment's changes, which starts a new repo app's first build.
func (s *buildSetup) deploy(c *client) deployResult {
	var res deployResult
	c.must(202, "POST", s.envPath()+"/deploy", map[string]any{}).json(c.e.t, &res)
	return res
}

func (e *env) tick() {
	ctx := audit.WithActor(context.Background(), audit.System)
	e.srv.pollRepos(ctx)
	e.srv.checkWaitingBuilds(ctx)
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
		return p, a.open(b.Secrets)
	}
	a.t.Fatal("no build arrived")
	return nil, nil
}

// open reads what the platform sealed to this agent.
func (a *fakeAgent) open(secrets *agentv1.SealedSecrets) map[string][]byte {
	a.t.Helper()
	raw, ok := box.OpenAnonymous(nil, secrets.Sealed, a.sealPub, a.sealPriv)
	if !ok {
		a.t.Fatal("couldn't open build credentials")
	}
	v := &agentv1.SecretValues{}
	if err := proto.Unmarshal(raw, v); err != nil {
		a.t.Fatal(err)
	}
	return v.Values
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

	s.deploy(admin)
	e.tick()
	p, creds := s.agent.readBuild()
	if p.Commit != s.git.commit || p.Branch != "main" || !strings.HasSuffix(p.CloneUrl, "/scm/shop/web.git") {
		t.Fatalf("payload: %+v", p)
	}
	if p.RepoOwner != "shop" || p.RepoName != "web" || p.BuildArgs["E_APP_NAME"] == "" || p.BuildArgs["E_ENVIRONMENT_ID"] == "" {
		t.Fatalf("repo and build args: %s/%s %v", p.RepoOwner, p.RepoName, p.BuildArgs)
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
	s.deploy(admin)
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
	s.deploy(admin)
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
	s.deploy(admin)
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
	repo := &repoRequest{ConnectionID: conn.ID, Repo: git.URL + "/scm/shop/web.git"}
	if r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: repo}); r.Status != 400 {
		t.Fatalf("no registry: %d", r.Status)
	}
	admin.setBuildRegistry(c.ID, "r:5000", "p", false)
	repo.Dockerfile = "nope/Dockerfile"
	r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: repo})
	if r.Status != 400 || !strings.Contains(string(r.Body), "no nope/Dockerfile") {
		t.Fatalf("missing Dockerfile: %d %s", r.Status, r.Body)
	}
}

func TestDeployStartsARepoAppsFirstBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	countBuilds := func() int {
		var n int
		if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM builds").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Creating the app stages it; nothing builds until it's deployed.
	e.tick()
	if n := countBuilds(); n != 0 {
		t.Fatalf("built before deploy: %d", n)
	}
	if r := admin.do("POST", s.appPath+"/builds", nil); r.Status != 409 {
		t.Fatalf("build now before deploy: %d", r.Status)
	}

	res := s.deploy(admin)
	if res.Status != "deploying" || len(res.Building) != 1 || res.Building[0] != "web" || len(res.Deploying) != 0 {
		t.Fatalf("result: %+v", res)
	}
	if e.deployedRevision(s.app) != nil {
		t.Fatal("deployed a placeholder image")
	}
	if n := countBuilds(); n != 1 {
		t.Fatalf("builds after deploy: %d", n)
	}
	var changes struct {
		Apps []appChanges `json:"apps"`
	}
	admin.must(200, "GET", s.envPath()+"/changes", nil).json(t, &changes)
	if len(changes.Apps) != 0 {
		t.Fatalf("a building app is still a change to apply: %+v", changes)
	}
	if r := admin.do("POST", s.envPath()+"/deploy", map[string]any{}); r.Status != 409 {
		t.Fatalf("deployed again while building: %d", r.Status)
	}
	if r := admin.do("POST", s.appPath+"/deploy", map[string]any{}); r.Status != 409 {
		t.Fatalf("app deploy while building: %d", r.Status)
	}

	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("first build deployed", func() bool { return e.deployedRevision(s.app) != nil })
	if n := countBuilds(); n != 1 {
		t.Fatalf("the poller rebuilt the same commit: %d", n)
	}
}

// A failed first build never deploys the app, so its edits are still changes to apply, and
// applying them builds again.
func TestFailedFirstBuildCanBeAppliedAgain(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{
		BuildId: p.BuildId, Phase: "failed", Log: "boom\n",
	}}})
	e.eventually("build failed", func() bool {
		var status string
		_ = e.app.QueryRow(context.Background(), "SELECT status FROM builds").Scan(&status)
		return status == "failed"
	})

	var changes struct {
		Apps []appChanges `json:"apps"`
	}
	admin.must(200, "GET", s.envPath()+"/changes", nil).json(t, &changes)
	if len(changes.Apps) != 1 || !changes.Apps[0].New {
		t.Fatalf("a failed first build left nothing to apply: %+v", changes)
	}
	res := s.deploy(admin)
	if len(res.Building) != 1 || res.Building[0] != "web" {
		t.Fatalf("result: %+v", res)
	}
	var builds int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM builds").Scan(&builds); err != nil {
		t.Fatal(err)
	}
	if builds != 2 {
		t.Fatalf("builds after applying again: %d", builds)
	}
	admin.must(200, "GET", s.envPath()+"/changes", nil).json(t, &changes)
	if len(changes.Apps) != 0 {
		t.Fatalf("a building app is still a change to apply: %+v", changes)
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
	if r := dev.do("PUT", "/clusters/"+s.ID.String()+"/registry", registryRequest{SourceID: uuid.New()}); r.Status != 403 {
		t.Fatalf("developer changed the registry: %d", r.Status)
	}
	_ = render.AppSpec{}
}

func TestSkipTLSVerifyIsPerConnectionAndReachesTheBuild(t *testing.T) {
	git := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits"):
			fmt.Fprintf(w, `{"values":[{"id":%q}]}`, strings.Repeat("d", 40))
		case strings.HasSuffix(r.URL.Path, "/default-branch"):
			fmt.Fprint(w, `{"displayId":"main"}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer git.Close()
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	admin.setBuildRegistry(c.ID, "r:5000", "p", false)
	repo := func(conn uuid.UUID) createAppRequest {
		return createAppRequest{Name: "web", Repo: &repoRequest{ConnectionID: conn, Repo: git.URL + "/scm/shop/web.git"}}
	}

	var strict, relaxed struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", "/git-connections", gitConnectionRequest{Name: "strict", Provider: "bitbucket_dc", BaseURL: git.URL, Token: "t"}).json(t, &strict)
	r := admin.do("POST", c.envPath()+"/apps", repo(strict.ID))
	// The cause is for admins: testing the connection shows it, creating an app doesn't.
	if r.Status != 400 || !strings.Contains(string(r.Body), "can't be reached") || strings.Contains(string(r.Body), "certificate") {
		t.Fatalf("a self-signed server was trusted by default: %d %s", r.Status, r.Body)
	}

	admin.must(201, "POST", "/git-connections", gitConnectionRequest{Name: "relaxed", Provider: "bitbucket_dc", BaseURL: git.URL, Token: "t", SkipTLSVerify: true}).json(t, &relaxed)
	admin.must(201, "POST", c.envPath()+"/apps", repo(relaxed.ID))
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	e.tick()
	p, _ := agent.readBuild()
	if p.GitAuth != "bearer" {
		t.Fatalf("bitbucket should clone with a header: %q", p.GitAuth)
	}
	if !p.SkipTlsVerify {
		t.Fatal("the build would still check the certificate")
	}
	found := false
	for _, ev := range admin.audit("&action=git.") {
		var changes struct {
			SkipTLSVerify bool `json:"skipTlsVerify"`
		}
		_ = json.Unmarshal(ev.Changes, &changes)
		found = found || (ev.Action == "git.connect" && changes.SkipTLSVerify)
	}
	if !found {
		t.Fatal("skipping verification was not audited")
	}
	var list struct {
		Connections []struct {
			Name          string `json:"name"`
			SkipTLSVerify bool   `json:"skipTlsVerify"`
		} `json:"connections"`
	}
	admin.must(200, "GET", "/git-connections", nil).json(t, &list)
	for _, conn := range list.Connections {
		if conn.SkipTLSVerify != (conn.Name == "relaxed") {
			t.Fatalf("listing: %+v", list.Connections)
		}
	}
}

func TestEditingAGitConnectionKeepsItWorking(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	path := "/git-connections/" + s.connID.String()
	edit := func(req updateGitConnectionRequest) resp { return admin.do("PUT", path, req) }
	base := gitConnectionRequest{Name: "Renamed", Provider: "bitbucket_dc", BaseURL: s.git.URL, PollSeconds: 60}

	// Rename with a blank token: the stored token must survive re-encryption.
	if r := edit(updateGitConnectionRequest{gitConnectionRequest: base}); r.Status != 200 {
		t.Fatalf("edit: %d %s", r.Status, r.Body)
	}
	s.deploy(admin)
	e.tick()
	p, creds := s.agent.readBuild()
	if string(creds["git_token"]) != "git-token" {
		t.Fatalf("token lost on rename: %q", creds["git_token"])
	}
	_ = p

	// The old webhook secret keeps working after a rename, until it's rotated.
	hook := func(secret string) int {
		body := []byte(`{}`)
		req, _ := http.NewRequest("POST", e.http.URL+"/api/v1/git/webhook/"+s.connID.String(), strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature", signature(secret, body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := hook(s.webhook); code != 204 {
		t.Fatalf("webhook after rename: %d", code)
	}
	var rotated struct {
		WebhookSecret string `json:"webhookSecret"`
	}
	edit(updateGitConnectionRequest{gitConnectionRequest: base, RotateWebhook: true}).json(t, &rotated)
	if rotated.WebhookSecret == "" || hook(s.webhook) != 401 || hook(rotated.WebhookSecret) != 204 {
		t.Fatal("webhook rotation didn't replace the secret")
	}

	// A new token replaces the old one, and is never echoed back or audited.
	withToken := base
	withToken.Token = "new-token"
	if r := edit(updateGitConnectionRequest{gitConnectionRequest: withToken}); r.Status != 200 || strings.Contains(string(r.Body), "new-token") {
		t.Fatalf("token edit: %d %s", r.Status, r.Body)
	}
	for _, ev := range admin.audit("&action=git.update") {
		if containsAny(string(ev.Changes), "new-token", "git-token", rotated.WebhookSecret) {
			t.Fatalf("audit leaks a secret: %s", ev.Changes)
		}
	}
	if r := edit(updateGitConnectionRequest{gitConnectionRequest: gitConnectionRequest{Name: "x", Provider: "svn", BaseURL: s.git.URL}}); r.Status != 400 {
		t.Fatalf("bad provider accepted: %d", r.Status)
	}
	other, _ := e.addUser("nobody@test.local")
	if r := other.do("PUT", path, updateGitConnectionRequest{gitConnectionRequest: base}); r.Status != 403 {
		t.Fatalf("edit without permission: %d", r.Status)
	}
}

// A connection without a token builds public repos, and never sends credentials.
func TestAnonymousGitConnectionBuildsPublicRepos(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.git.mu.Lock()
	s.git.public = true
	s.git.mu.Unlock()
	path := "/git-connections/" + s.connID.String()
	base := gitConnectionRequest{Name: "bb", Provider: "bitbucket_dc", BaseURL: s.git.URL, Anonymous: true, AllowedOwners: []string{"shop"}}
	// The token typed alongside is ignored, not stored.
	withToken := base
	withToken.Token = "ignored"
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: withToken})
	s.deploy(admin)
	e.tick()
	p, creds := s.agent.readBuild()
	if p.GitAuth != "none" || len(creds["git_token"]) != 0 {
		t.Fatalf("anonymous build: auth %q, token %q", p.GitAuth, creds["git_token"])
	}
	var list struct {
		Connections []struct {
			Anonymous bool `json:"anonymous"`
		} `json:"connections"`
	}
	admin.must(200, "GET", "/git-connections", nil).json(t, &list)
	if len(list.Connections) != 1 || !list.Connections[0].Anonymous {
		t.Fatalf("listing: %+v", list.Connections)
	}
	var res testResult
	admin.must(200, "POST", "/git-connections/test", testGitConnectionRequest{gitConnectionRequest: base, Repo: s.git.URL + "/scm/shop/web.git"}).json(t, &res)
	if !res.OK || res.Owners != nil || !strings.Contains(res.Message, "is public") {
		t.Fatalf("anonymous test: %+v", res)
	}

	app := func(name string) createAppRequest {
		return createAppRequest{Name: name, Repo: &repoRequest{Repo: s.git.URL + "/scm/shop/web.git"}}
	}

	// The owners named are the only ones whose repos can be added. With none named, all are.
	others := base
	others.AllowedOwners = []string{"ops"}
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: others})
	if r := admin.do("POST", s.envPath()+"/apps", app("refused")); r.Status != 400 || !strings.Contains(string(r.Body), "isn't one of the projects") {
		t.Fatalf("repo of an owner that isn't allowed: %d %s", r.Status, r.Body)
	}
	everyone := base
	everyone.AllowedOwners = nil
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: everyone})
	admin.must(201, "POST", s.envPath()+"/apps", app("allowed"))

	// Signing in again needs a token, as there's none to keep.
	signIn := base
	signIn.Anonymous = false
	if r := admin.do("PUT", path, updateGitConnectionRequest{gitConnectionRequest: signIn}); r.Status != 400 {
		t.Fatalf("signing in without a token: %d %s", r.Status, r.Body)
	}
	signIn.Token = "git-token"
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: signIn})
	admin.must(200, "GET", "/git-connections", nil).json(t, &list)
	if list.Connections[0].Anonymous {
		t.Fatal("still anonymous after adding a token")
	}

	// A new connection needs a token unless it is anonymous.
	// GitHub needs no address: it defaults to github.com.
	if r := admin.do("POST", "/git-connections", gitConnectionRequest{Name: "pub", Provider: "github"}); r.Status != 400 {
		t.Fatalf("no token accepted: %d", r.Status)
	}
	admin.must(201, "POST", "/git-connections", gitConnectionRequest{Name: "pub", Provider: "github", Anonymous: true})
	var all struct {
		Connections []struct {
			Name    string `json:"name"`
			BaseURL string `json:"baseUrl"`
		} `json:"connections"`
	}
	admin.must(200, "GET", "/git-connections", nil).json(t, &all)
	for _, c := range all.Connections {
		if c.Name == "pub" && c.BaseURL != githubAPI {
			t.Fatalf("github address: %q", c.BaseURL)
		}
	}
	// Bitbucket still needs one.
	if r := admin.do("POST", "/git-connections", gitConnectionRequest{Name: "bb2", Provider: "bitbucket_dc", Token: "t"}); r.Status != 400 {
		t.Fatalf("bitbucket without an address: %d", r.Status)
	}
}

func TestTestingAGitConnection(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	try := func(req testGitConnectionRequest) testResult {
		t.Helper()
		var out testResult
		admin.must(200, "POST", "/git-connections/test", req).json(t, &out)
		return out
	}
	good := gitConnectionRequest{Provider: "bitbucket_dc", BaseURL: s.git.URL, Token: "git-token"}

	if r := try(testGitConnectionRequest{gitConnectionRequest: good}); !r.OK || r.Version != "9.4.3" {
		t.Fatalf("good token: %+v", r)
	}
	if r := try(testGitConnectionRequest{gitConnectionRequest: good, Repo: s.git.URL + "/scm/shop/web.git"}); !r.OK || r.DefaultBranch != "main" {
		t.Fatalf("repo: %+v", r)
	}
	if r := try(testGitConnectionRequest{gitConnectionRequest: good, Repo: s.git.URL + "/scm/SHOP/nope.git"}); r.OK || !strings.Contains(r.Message, "wasn't found") {
		t.Fatalf("missing repo: %+v", r)
	}
	bad := good
	bad.Token = "wrong"
	if r := try(testGitConnectionRequest{gitConnectionRequest: bad}); r.OK || !strings.Contains(r.Message, "rejected the access token") {
		t.Fatalf("bad token: %+v", r)
	}
	// An edit can test with the stored token, without ever sending it to the browser.
	stored := good
	stored.Token = ""
	if r := try(testGitConnectionRequest{gitConnectionRequest: stored, ConnectionID: &s.connID}); !r.OK {
		t.Fatalf("stored token: %+v", r)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	down := good
	down.BaseURL = closed.URL
	if r := try(testGitConnectionRequest{gitConnectionRequest: down}); r.OK || !strings.Contains(r.Message, "couldn't be reached") {
		t.Fatalf("unreachable: %+v", r)
	}
	selfSigned := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }))
	defer selfSigned.Close()
	tlsReq := good
	tlsReq.BaseURL = selfSigned.URL
	if r := try(testGitConnectionRequest{gitConnectionRequest: tlsReq}); r.OK || !strings.Contains(r.Message, "certificate") {
		t.Fatalf("self-signed: %+v", r)
	}
	tlsReq.SkipTLSVerify = true
	if r := try(testGitConnectionRequest{gitConnectionRequest: tlsReq}); !r.OK {
		t.Fatalf("self-signed with skip: %+v", r)
	}
	for _, ev := range admin.audit("&action=git.test") {
		if strings.Contains(string(ev.Changes), "git-token") {
			t.Fatal("token in audit")
		}
	}
	if len(admin.audit("&action=git.test")) < 7 {
		t.Fatal("tests were not audited")
	}
}

func TestGitConnectionCanBeLimitedToSomeProjects(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)

	// A successful test lists what the token can see, to choose from.
	var res testResult
	admin.must(200, "POST", "/git-connections/test", testGitConnectionRequest{gitConnectionRequest: gitConnectionRequest{
		Provider: "bitbucket_dc", BaseURL: s.git.URL, Token: "git-token"}}).json(t, &res)
	if len(res.Owners) != 2 || res.Owners[0].Key != "SHOP" || res.Owners[1].Name != "Operations" {
		t.Fatalf("owners: %+v", res)
	}

	limit := func(owners ...string) {
		t.Helper()
		admin.must(200, "PUT", "/git-connections/"+s.connID.String(), updateGitConnectionRequest{gitConnectionRequest: gitConnectionRequest{
			Name: "bb", Provider: "bitbucket_dc", BaseURL: s.git.URL, AllowedOwners: owners}})
	}
	newApp := func(name string) resp {
		return admin.do("POST", s.envPath()+"/apps", createAppRequest{Name: name, Repo: &repoRequest{Repo: s.git.URL + "/scm/shop/web.git"}})
	}
	limit("OPS")
	if r := newApp("web2"); r.Status != 400 || !strings.Contains(string(r.Body), "isn't one of the projects") {
		t.Fatalf("repo outside the allowed projects: %d %s", r.Status, r.Body)
	}
	// Project keys are case-insensitive.
	limit("OPS", "Shop")
	if r := newApp("web3"); r.Status != 201 {
		t.Fatalf("allowed repo: %d %s", r.Status, r.Body)
	}
	var conns struct {
		Connections []struct {
			AllowedOwners []string `json:"allowedOwners"`
		} `json:"connections"`
	}
	admin.must(200, "GET", "/git-connections", nil).json(t, &conns)
	if len(conns.Connections) != 1 || strings.Join(conns.Connections[0].AllowedOwners, ",") != "OPS,Shop" {
		t.Fatalf("listed: %+v", conns)
	}
	admin.must(400, "PUT", "/git-connections/"+s.connID.String(), updateGitConnectionRequest{gitConnectionRequest: gitConnectionRequest{
		Name: "bb", Provider: "bitbucket_dc", BaseURL: s.git.URL, AllowedOwners: []string{"shop/web"}}})
}

func TestRepoWithoutBranchUsesTheDefaultBranch(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	var branch string
	if err := e.app.QueryRow(context.Background(), "SELECT branch FROM repo_links WHERE app_id = $1", s.app).Scan(&branch); err != nil {
		t.Fatal(err)
	}
	if branch != "main" {
		t.Fatalf("branch: %q", branch)
	}
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	if !strings.HasSuffix(p.CloneUrl, "/scm/shop/web.git") || !strings.HasPrefix(p.CloneUrl, "http://127.0.0.1") {
		t.Fatalf("clone URL should come from the server's links: %s", p.CloneUrl)
	}
}

// report sets a commit's build statuses, as CI would post them.
func (f *fakeBitbucket) report(sha string, statuses ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses[sha] = strings.Join(statuses, ",")
}

func TestDeploysSayWhichCommitRuns(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	type deploy struct {
		AppRevision   int32  `json:"appRevision"`
		CommitSha     string `json:"commitSha"`
		CommitMessage string `json:"commitMessage"`
	}
	deploys := func() []deploy {
		var out struct {
			Deployments []deploy `json:"deployments"`
		}
		admin.must(200, "GET", s.appPath+"/deployments", nil).json(t, &out)
		return out.Deployments
	}
	build := func(digit string) {
		e.tick()
		p, _ := s.agent.readBuild()
		before := len(deploys())
		s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat(digit, 64))
		e.eventually("deployed", func() bool { return len(deploys()) > before })
	}

	first := s.git.commit
	s.deploy(admin)
	build("b")
	second := strings.Repeat("c", 40)
	s.git.push(second)
	if _, err := e.app.Exec(context.Background(), "UPDATE repo_links SET last_polled_at = NULL"); err != nil {
		t.Fatal(err)
	}
	build("d")
	got := deploys()
	if len(got) != 2 || got[0].CommitSha != second || got[0].CommitMessage != "Change cccc\n\nWith a body." ||
		got[1].CommitSha != first || got[1].CommitMessage != "Change aaaa\n\nWith a body." {
		t.Fatalf("deploys: %+v", got)
	}

	// Build now knows the commit only by its ID, and keeps the message seen before.
	admin.must(202, "POST", s.appPath+"/builds", nil)
	build("e")
	if got := deploys()[0]; got.CommitSha != second || got.CommitMessage != "Change cccc\n\nWith a body." {
		t.Fatalf("after Build now: %+v", got)
	}
}

func TestBuildNowFetchesTheBranch(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("deployed", func() bool { return e.deployedRevision(s.app) != nil })

	// A push the poller hasn't checked for yet: Build now asks the Git server, and builds it.
	pushed := strings.Repeat("c", 40)
	s.git.push(pushed)
	admin.must(202, "POST", s.appPath+"/builds", nil)
	e.tick()
	p, _ = s.agent.readBuild()
	if p.Commit != pushed {
		t.Fatalf("Build now built %s, want the pushed %s", p.Commit, pushed)
	}
	var message string
	if err := e.app.QueryRow(context.Background(), "SELECT commit_message FROM builds WHERE app_id = $1 ORDER BY created_at DESC LIMIT 1", s.app).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if message != "Change cccc\n\nWith a body." {
		t.Fatalf("message: %q", message)
	}
	// It's recorded as seen, so the poller doesn't build it a second time.
	if _, err := e.app.Exec(context.Background(), "UPDATE repo_links SET last_polled_at = NULL"); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if n := len(e.builds(s.app)); n != 2 {
		t.Fatalf("builds after the next poll: %d", n)
	}
}

func TestOlderDeploysGetTheirCommitMessage(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	old := strings.Repeat("0", 40)
	s.git.push(old)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("deployed", func() bool { return e.deployedRevision(s.app) != nil })
	// As if built before messages were recorded.
	if _, err := e.app.Exec(context.Background(), "UPDATE builds SET commit_message = ''"); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Deployments []struct {
			CommitSha     string `json:"commitSha"`
			CommitMessage string `json:"commitMessage"`
		} `json:"deployments"`
	}
	admin.must(200, "GET", s.appPath+"/deployments", nil).json(t, &out)
	want := "Older change\n\nRecorded before messages were."
	if len(out.Deployments) != 1 || out.Deployments[0].CommitSha != old || out.Deployments[0].CommitMessage != want {
		t.Fatalf("deploys: %+v", out.Deployments)
	}
	var stored string
	if err := e.app.QueryRow(context.Background(), "SELECT commit_message FROM builds").Scan(&stored); err != nil || stored != want {
		t.Fatalf("not stored: %q, %v", stored, err)
	}
	calls := s.git.calls
	admin.must(200, "GET", s.appPath+"/deployments", nil)
	if s.git.calls != calls {
		t.Fatal("read the message from the Git server again")
	}
}

func TestGitConnectionCountsItsAppsAndRefusesToGoWhileTheyRemain(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	path := "/git-connections/" + s.connID.String()
	appCount := func() int {
		var list struct {
			Connections []struct {
				ID         uuid.UUID `json:"id"`
				AppCount   int       `json:"appCount"`
				WebhookURL string    `json:"webhookUrl"`
			} `json:"connections"`
		}
		admin.must(200, "GET", "/git-connections", nil).json(t, &list)
		for _, c := range list.Connections {
			if c.ID == s.connID {
				// The address to give the Git server is listed, so it can be set up again later.
				if !strings.HasSuffix(c.WebhookURL, "/api/v1/git/webhook/"+s.connID.String()) {
					t.Fatalf("webhook url = %q", c.WebhookURL)
				}
				return c.AppCount
			}
		}
		t.Fatalf("connection missing from %+v", list.Connections)
		return -1
	}

	if n := appCount(); n != 1 {
		t.Fatalf("app count = %d, want 1", n)
	}
	r := admin.do("DELETE", path, nil)
	if r.Status != 409 || !strings.Contains(string(r.Body), "1 app still builds from this connection") {
		t.Fatalf("delete while in use: %d %s", r.Status, r.Body)
	}

	// Once nothing builds from it, it can go.
	admin.must(204, "DELETE", s.appPath, nil)
	if n := appCount(); n != 0 {
		t.Fatalf("app count after delete = %d, want 0", n)
	}
	admin.must(204, "DELETE", path, nil)
}

// setBuildRegistry adds an image registry and has the cluster's builds push to it.
func (c *client) setBuildRegistry(clusterID uuid.UUID, address, password string, insecure bool) uuid.UUID {
	var src struct {
		ID uuid.UUID `json:"id"`
	}
	c.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "Builds " + address, Provider: "generic", Address: address, Username: "u", Secret: password, Insecure: insecure}).json(c.e.t, &src)
	c.must(204, "PUT", "/clusters/"+clusterID.String()+"/registry", registryRequest{SourceID: src.ID})
	return src.ID
}

func TestBuildRegistryIsAnImageRegistry(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	path := "/clusters/" + c.ID.String() + "/registry"
	admin.must(400, "PUT", path, registryRequest{})
	admin.must(400, "PUT", path, registryRequest{SourceID: uuid.New()})
	var public struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "Public", Provider: "generic", Address: "public.test", Anonymous: true}).json(t, &public)
	if r := admin.do("PUT", path, registryRequest{SourceID: public.ID}); r.Status != 400 || !strings.Contains(string(r.Body), "no login") {
		t.Fatalf("anonymous source: %d %s", r.Status, r.Body)
	}

	src := admin.setBuildRegistry(c.ID, "ghcr.io/acme", "push-token", false)
	var list struct {
		Registries []store.ListRegistriesRow `json:"registries"`
	}
	admin.must(200, "GET", "/registries", nil).json(t, &list)
	if len(list.Registries) != 1 || list.Registries[0].Host != "ghcr.io/acme" || list.Registries[0].SourceID == nil || *list.Registries[0].SourceID != src {
		t.Fatalf("registries: %+v", list.Registries)
	}
	// In use for builds: it can't go, nor lose its login.
	if r := admin.do("DELETE", "/registry-sources/"+src.String(), nil); r.Status != 409 {
		t.Fatalf("deleted while builds push to it: %d", r.Status)
	}
	if r := admin.do("PUT", "/registry-sources/"+src.String(), registrySourceRequest{Name: "Builds", Provider: "generic", Address: "ghcr.io/acme", Anonymous: true}); r.Status != 409 {
		t.Fatalf("lost its login while builds push with it: %d", r.Status)
	}
}
