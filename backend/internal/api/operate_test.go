package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/secretstore"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

type requestRow struct {
	ID      uuid.UUID `json:"id"`
	Summary string    `json:"summary"`
}

func (c *client) requests(path string) []requestRow {
	c.e.t.Helper()
	var out struct {
		Requests []requestRow `json:"requests"`
	}
	c.must(200, "GET", path+"/requests", nil).json(c.e.t, &out)
	return out.Requests
}

func (e *env) deployedRevision(id uuid.UUID) *int32 {
	e.t.Helper()
	var n *int32
	if err := e.app.QueryRow(context.Background(), "SELECT deployed_revision FROM apps WHERE id = $1", id).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestApprovalGatesDeploys(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	platform, _ := e.addUser("platform@test.local", "Platform")
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := c.envPath() + "/apps/" + app.ID.String()

	if r := dev.do("PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true}); r.Status != 403 {
		t.Fatalf("developer turned off a control: %d", r.Status)
	}
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})

	var res deployResult
	dev.must(202, "POST", appPath+"/deploy", map[string]any{}).json(t, &res)
	if res.Status != "requested" || e.deployedRevision(app.ID) != nil {
		t.Fatalf("deploy skipped approval: %+v", res)
	}
	reqs := admin.requests(c.envPath())
	if len(reqs) != 1 {
		t.Fatalf("requests: %+v", reqs)
	}
	path := c.envPath() + "/requests/" + reqs[0].ID.String()

	if r := dev.do("POST", path+"/approve", map[string]any{}); r.Status != 403 {
		t.Fatalf("developer approved: %d", r.Status)
	}
	platform.must(202, "POST", path+"/approve", map[string]any{})
	if e.deployedRevision(app.ID) == nil {
		t.Fatal("approval didn't deploy")
	}
	if r := platform.do("POST", path+"/approve", map[string]any{}); r.Status != 409 {
		t.Fatalf("approved twice: %d", r.Status)
	}
	if !hasEvent(admin.audit("&action=deploy."), "deploy.approve", "success") {
		t.Fatal("approval was not audited")
	}
}

func TestSelfApprovalIsBlockedUnlessAllowed(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	platform, _ := e.addUser("platform@test.local", "Platform")
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	platform.must(202, "POST", c.envPath()+"/apps/"+app.ID.String()+"/deploy", map[string]any{})
	path := c.envPath() + "/requests/" + admin.requests(c.envPath())[0].ID.String()
	if r := platform.do("POST", path+"/approve", map[string]any{}); r.Code() != "self_approval" {
		t.Fatalf("self approval: %d %s", r.Status, r.Body)
	}
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	platform.must(202, "POST", path+"/approve", map[string]any{})
}

// What was reviewed is what ships: a change after the request voids it.
func TestChangesAfterARequestMakeItStale(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := c.envPath() + "/apps/" + app.ID.String()
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	dev.must(202, "POST", appPath+"/deploy", map[string]any{})
	id := admin.requests(c.envPath())[0].ID

	dev.must(204, "PUT", appPath, updateAppRequest{render.AppSpec{Image: "evil:1"}})
	if r := admin.do("POST", c.envPath()+"/requests/"+id.String()+"/approve", map[string]any{}); r.Status != 409 {
		t.Fatalf("approved a changed request: %d", r.Status)
	}
	if e.deployedRevision(app.ID) != nil {
		t.Fatal("unreviewed change shipped")
	}
	if len(admin.requests(c.envPath())) != 0 {
		t.Fatal("stale request is still open")
	}
}

// Once the changes wait for approval they can't be requested again, until they change.
func TestRequestedChangesCanOnlyBeRequestedOnce(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	requested := func() bool {
		var out struct {
			Requested bool `json:"requested"`
		}
		admin.must(200, "GET", c.envPath()+"/requests", nil).json(t, &out)
		return out.Requested
	}
	if requested() {
		t.Fatal("requested before any request")
	}
	dev.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	if !requested() {
		t.Fatal("the request doesn't cover the current changes")
	}
	if r := dev.do("POST", c.envPath()+"/deploy", map[string]any{}); r.Status != 409 {
		t.Fatalf("requested the same changes twice: %d", r.Status)
	}
	dev.must(204, "PUT", c.envPath()+"/apps/"+app.ID.String(), updateAppRequest{render.AppSpec{Image: "nginx:2"}})
	if requested() {
		t.Fatal("new changes still count as requested")
	}
	dev.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
}

func TestEnvironmentDeployRequestCoversNetworkChanges(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	e.createApp(admin, c, "a", render.AppSpec{Image: "nginx:1"})
	b := e.createApp(admin, c, "b", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	dev.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	id := admin.requests(c.envPath())[0].ID
	dev.must(204, "PUT", c.envPath()+"/apps/"+b.ID.String()+"/network",
		render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "a"}}}}})
	if r := admin.do("POST", c.envPath()+"/requests/"+id.String()+"/approve", map[string]any{}); r.Status != 409 {
		t.Fatalf("a new network rule rode along: %d", r.Status)
	}
}

func TestBuildsWaitForApproval(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	if res := s.deploy(admin); res.Status != "requested" {
		t.Fatalf("first deploy skipped approval: %+v", res)
	}
	e.tick()
	var builds int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM builds").Scan(&builds); err != nil {
		t.Fatal(err)
	}
	if builds != 0 {
		t.Fatal("built before approval")
	}
	reqs := admin.requests(s.envPath())
	admin.must(202, "POST", s.envPath()+"/requests/"+reqs[0].ID.String()+"/approve", map[string]any{})

	// The approved deploy covers the first build, so it ships without asking again.
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("first build deployed", func() bool { return e.deployedRevision(s.app) != nil })

	// Later pushes wait for approval.
	first := *e.deployedRevision(s.app)
	s.git.push(strings.Repeat("c", 40))
	if _, err := e.app.Exec(context.Background(), "UPDATE repo_links SET last_polled_at = NULL"); err != nil {
		t.Fatal(err)
	}
	e.tick()
	p, _ = s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("d", 64))
	e.eventually("request created", func() bool { return len(admin.requests(s.envPath())) == 1 })
	if *e.deployedRevision(s.app) != first {
		t.Fatal("a push bypassed approval")
	}
}

func TestRollbackRestoresTheExactRevision(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + app.ID.String()
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"old-value"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	first := agent.mustRead().GetRevisionAvailable()
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{
		Scope: first.Scope, Revision: first.Revision, Ok: true, ResolvedImages: map[string]string{"nginx:1": "nginx@sha256:aaa"},
	}}})
	good := *e.deployedRevision(app.ID)
	e.eventually("image pinned", func() bool {
		var image *string
		_ = e.app.QueryRow(context.Background(), "SELECT resolved_image FROM app_revisions WHERE app_id = $1 AND number = $2", app.ID, good).Scan(&image)
		return image != nil
	})

	admin.must(204, "PUT", path, updateAppRequest{render.AppSpec{Image: "nginx:2"}})
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"new-value"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	agent.mustRead()

	admin.must(202, "POST", path+"/rollback", rollbackRequest{good})
	nudge := agent.mustRead().GetRevisionAvailable()
	payload, b := agent.fetch(nudge.Scope, nudge.Revision)
	if !strings.Contains(string(joined(payload)), "nginx@sha256:aaa") {
		t.Fatalf("rollback lost the pinned image: %s", joined(payload))
	}
	for _, v := range agent.openSecrets(b) {
		if string(v) != "old-value" {
			t.Fatalf("rollback kept the new secret: %s", v)
		}
	}
	if *e.deployedRevision(app.ID) <= good {
		t.Fatal("history must only grow")
	}
	if r := admin.do("POST", path+"/rollback", rollbackRequest{999}); r.Status != 400 {
		t.Fatalf("unknown revision: %d", r.Status)
	}
}

func TestCustomDomainGoesLiveOnlyAfterVerification(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	path := c.envPath() + "/apps/" + app.ID.String()
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	agent.mustRead()

	if r := admin.do("POST", path+"/domains", customDomainRequest{"x.apps.test"}); r.Status != 400 {
		t.Fatalf("custom domain under a base domain: %d", r.Status)
	}
	var d domainView
	admin.must(201, "POST", path+"/domains", customDomainRequest{"Shop.Example.com"}).json(t, &d)
	if d.Host != "shop.example.com" || d.Target != "web.apps.test" {
		t.Fatalf("domain: %+v", d)
	}
	dns := map[string]string{}
	e.srv.lookupCNAME = func(_ context.Context, host string) (string, error) {
		if v, ok := dns[host]; ok {
			return v, nil
		}
		return "", errors.New("no such host")
	}
	verify := path + "/domains/" + d.ID.String() + "/verify"
	if r := admin.do("POST", verify, map[string]any{}); r.Status != 400 {
		t.Fatalf("verified without DNS: %d", r.Status)
	}
	dns["shop.example.com"] = "evil.test."
	if r := admin.do("POST", verify, map[string]any{}); r.Status != 400 {
		t.Fatalf("verified with the wrong target: %d", r.Status)
	}
	dns["shop.example.com"] = "web.apps.test."
	admin.must(204, "POST", verify, map[string]any{})

	seen := ""
	first, second := agent.mustRead().GetRevisionAvailable(), agent.mustRead().GetRevisionAvailable()
	for _, n := range []*agentv1.RevisionAvailable{first, second} {
		p, _ := agent.fetch(n.Scope, n.Revision)
		seen += string(joined(p))
	}
	if strings.Count(seen, "shop.example.com") < 2 {
		t.Fatalf("listener and route not both rendered: %s", seen)
	}

	// A project member without domain:custom is told which permission is missing.
	dev, devID := e.addUser("other@test.local")
	e.addTeam(admin, "Readers", []uuid.UUID{c.Project.ID}, devID, "app:read")
	r := dev.do("POST", path+"/domains", customDomainRequest{"a.example.com"})
	if r.Status != 403 || !strings.Contains(string(r.Body), "domain:custom") {
		t.Fatalf("no permission: %d %s", r.Status, r.Body)
	}
}

func TestLogsReachTheViewerAndStop(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := e.http.URL + "/api/v1" + c.envPath() + "/apps/" + app.ID.String() + "/logs"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", path, nil)
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	start := agent.mustRead().GetStreamLogs()
	if start == nil || start.AppId != app.ID.String() {
		t.Fatalf("start: %v", start)
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: &agentv1.LogChunk{StreamId: start.StreamId, Instance: "p1", Text: "hello from the app\n"}}})
	buf := make([]byte, 256)
	n, _ := res.Body.Read(buf)
	if !strings.Contains(string(buf[:n]), "hello from the app") {
		t.Fatalf("got %q", buf[:n])
	}
	cancel()
	if m := agent.mustRead(); m.GetStopLogs() == nil {
		t.Fatalf("viewer left but the agent wasn't told: %v", m)
	}
	if !hasEvent(admin.audit("&action=app."), "app.logs_view", "success") {
		t.Fatal("log view was not audited")
	}
}

func TestLogsNeedPermissionAndAConnectedCluster(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + app.ID.String() + "/logs"
	if r := admin.do("GET", path, nil); r.Status != 503 {
		t.Fatalf("disconnected: %d", r.Status)
	}
	other, otherID := e.addUser("none@test.local")
	if r := other.do("GET", path, nil); r.Status != 404 {
		t.Fatalf("outside the project: %d", r.Status)
	}
	e.addTeam(admin, "Readers", []uuid.UUID{c.Project.ID}, otherID, "app:read")
	if r := other.do("GET", path, nil); r.Status != 403 {
		t.Fatalf("no permission: %d", r.Status)
	}
}

func TestUpgradeManifestHasNoToken(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	var out struct {
		Manifest string `json:"manifest"`
	}
	admin.must(200, "GET", "/clusters/"+c.ID.String()+"/upgrade", nil).json(t, &out)
	if strings.Contains(out.Manifest, "stringData") || strings.Contains(out.Manifest, c.Token) {
		t.Fatal("the upgrade file would overwrite the enrollment secret")
	}
	if !strings.Contains(out.Manifest, "pods/log") {
		t.Fatal("upgrade doesn't grant log access")
	}
}

// vaultStub keeps KV v2 versions in memory, and expires tokens on demand.
type vaultStub struct {
	mu       sync.Mutex
	versions map[string][]string
	token    string
	logins   int
}

func newVaultStub(t *testing.T) (*vaultStub, *httptest.Server) {
	v := &vaultStub{versions: map[string][]string{}, token: "t1"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		if r.URL.Path == "/v1/auth/approle/login" {
			v.logins++
			_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]string{"client_token": v.token}})
			return
		}
		if r.Header.Get("X-Vault-Token") != v.token {
			w.WriteHeader(403)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/v1/secret/data/")
		switch r.Method {
		case "POST":
			var in struct {
				Data struct {
					Value string `json:"value"`
				} `json:"data"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			v.versions[key] = append(v.versions[key], in.Data.Value)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]int{"version": len(v.versions[key])}})
		case "GET":
			n := 0
			_ = json.Unmarshal([]byte(r.URL.Query().Get("version")), &n)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]string{"value": v.versions[key][n-1]}}})
		}
	}))
	t.Cleanup(srv.Close)
	return v, srv
}

func TestVaultStoreKeepsVersionsAndReauthenticates(t *testing.T) {
	stub, srv := newVaultStub(t)
	v := secretstore.NewVault(secretstore.VaultConfig{Addr: srv.URL, Mount: "secret", Auth: "approle", Role: "r", SecretID: "s"})
	ctx := context.Background()
	id := uuid.New()
	first, err := v.Put(ctx, id, 1, []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := v.Put(ctx, id, 2, []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	stub.mu.Lock()
	stub.token = "t2" // The old token expires.
	stub.mu.Unlock()
	got, err := v.Get(ctx, id, 1, first)
	if err != nil || string(got) != "one" {
		t.Fatalf("pinned version: %q %v", got, err)
	}
	if got, _ := v.Get(ctx, id, 2, second); string(got) != "two" {
		t.Fatalf("second: %q", got)
	}
	if stub.logins != 2 {
		t.Fatalf("logins: %d", stub.logins)
	}
	if first.Ciphertext != nil {
		t.Fatal("a Vault secret left a value in Postgres")
	}
}

func TestSecretsFlowThroughVaultWhenConfigured(t *testing.T) {
	stub, srv := newVaultStub(t)
	e := newEnv(t)
	e.srv.secrets = secretstore.NewVault(secretstore.VaultConfig{Addr: srv.URL, Mount: "secret", Auth: "token", Token: "t1"})
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + app.ID.String()
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"vault-value"})
	var stored []byte
	if err := e.app.QueryRow(context.Background(), "SELECT ciphertext FROM secret_versions").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != nil {
		t.Fatal("value also stored in Postgres")
	}
	for _, versions := range stub.versions {
		raw, _ := base64.StdEncoding.DecodeString(versions[0])
		if string(raw) != "vault-value" {
			t.Fatalf("vault holds %q", raw)
		}
	}
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	n := agent.mustRead().GetRevisionAvailable()
	_, b := agent.fetch(n.Scope, n.Revision)
	for _, v := range agent.openSecrets(b) {
		if string(v) != "vault-value" {
			t.Fatalf("agent got %q", v)
		}
	}
	// With Vault down, delivery fails cleanly and running apps are untouched.
	srv.Close()
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_FetchBundle{FetchBundle: &agentv1.FetchBundle{Scope: n.Scope, Revision: n.Revision}}})
	if m := agent.mustRead(); m.GetFetchFailed() == nil {
		t.Fatalf("expected a failed fetch: %v", m)
	}
	_ = store.App{}
	_ = time.Second
}
