package api

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// fakeAgent speaks the real protocol over a real WebSocket.
type fakeAgent struct {
	t         *testing.T
	e         *env
	clusterID string
	platform  ed25519.PublicKey
	signing   ed25519.PrivateKey
	sealPub   *[32]byte
	sealPriv  *[32]byte
	ws        *websocket.Conn
	version   string // What it says its version is when it connects; "test" when empty
}

func (e *env) newAgentKeys() *fakeAgent {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	sealPub, sealPriv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	_ = pub
	return &fakeAgent{t: e.t, e: e, signing: priv, sealPub: sealPub, sealPriv: sealPriv}
}

func (a *fakeAgent) enroll(c *client, token string) resp {
	a.t.Helper()
	b64 := base64.StdEncoding.EncodeToString
	r := c.do("POST", "/agent/enroll", enrollRequest{
		Token: token, SigningKey: b64(a.signing.Public().(ed25519.PublicKey)), SealingKey: b64(a.sealPub[:]), AgentVersion: "test",
	})
	if r.Status == 200 {
		var out struct{ ClusterID, PlatformKey string }
		r.json(a.t, &out)
		a.clusterID = out.ClusterID
		a.platform, _ = base64.StdEncoding.DecodeString(out.PlatformKey)
	}
	return r
}

func (a *fakeAgent) connect() error {
	a.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(a.e.http.URL, "http") + "/api/v1/agent/connect"
	ws, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return err
	}
	ws.SetReadLimit(maxAgentMessage)
	a.ws = ws
	a.t.Cleanup(func() { ws.CloseNow() })
	m, err := a.read()
	if err != nil {
		return err
	}
	nonce := m.GetChallenge().GetNonce()
	sig := ed25519.Sign(a.signing, append(append([]byte("aduana-agent-hello-v1"), nonce...), a.clusterID...))
	version := a.version
	if version == "" {
		version = "test"
	}
	a.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_Hello{Hello: &agentv1.Hello{
		ClusterId: a.clusterID, Signature: sig, AgentVersion: version, KubernetesVersion: "v1.33",
		Capabilities: &agentv1.Capabilities{GatewayApi: true, CertManager: true},
	}}})
	m, err = a.read()
	if err != nil {
		return err
	}
	if m.GetWelcome() == nil {
		return fmt.Errorf("expected welcome, got %v", m)
	}
	return nil
}

func (a *fakeAgent) send(m *agentv1.AgentMessage) {
	a.t.Helper()
	raw, err := proto.Marshal(m)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := a.ws.Write(context.Background(), websocket.MessageBinary, raw); err != nil {
		a.t.Fatal(err)
	}
}

func (a *fakeAgent) read() (*agentv1.ServerMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, raw, err := a.ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	m := &agentv1.ServerMessage{}
	return m, proto.Unmarshal(raw, m)
}

func (a *fakeAgent) mustRead() *agentv1.ServerMessage {
	a.t.Helper()
	m, err := a.read()
	if err != nil {
		a.t.Fatalf("reading from platform: %v", err)
	}
	return m
}

// fetch requests a bundle and checks its signature, as the real agent does.
func (a *fakeAgent) fetch(scope string, revision int64) (*agentv1.BundlePayload, *agentv1.Bundle) {
	a.t.Helper()
	a.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_FetchBundle{FetchBundle: &agentv1.FetchBundle{Scope: scope, Revision: revision}}})
	b := a.mustRead().GetBundle()
	if b == nil {
		a.t.Fatal("no bundle returned")
	}
	sum := sha256.Sum256(b.Payload)
	if !ed25519.Verify(a.platform, append([]byte("aduana-bundle-v1"), sum[:]...), b.Signature) {
		a.t.Fatal("bundle signature did not verify")
	}
	p := &agentv1.BundlePayload{}
	if err := proto.Unmarshal(b.Payload, p); err != nil {
		a.t.Fatal(err)
	}
	return p, b
}

func (a *fakeAgent) openSecrets(b *agentv1.Bundle) map[string][]byte {
	a.t.Helper()
	raw, ok := box.OpenAnonymous(nil, b.Secrets.Sealed, a.sealPub, a.sealPriv)
	if !ok {
		a.t.Fatal("couldn't open sealed secrets")
	}
	v := &agentv1.SecretValues{}
	if err := proto.Unmarshal(raw, v); err != nil {
		a.t.Fatal(err)
	}
	return v.Values
}

type cluster struct {
	ID      uuid.UUID
	Token   string
	Project store.Project
	Env     store.Environment
}

func tokenFrom(t *testing.T, manifest string) string {
	t.Helper()
	for _, line := range strings.Split(manifest, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "token: "); ok {
			return v
		}
	}
	t.Fatal("no token in install manifest")
	return ""
}

// setupCluster registers a cluster, a project, and an Environment on it.
func (e *env) setupCluster(admin *client) *cluster {
	e.t.Helper()
	var created struct {
		Cluster         clusterView `json:"cluster"`
		InstallManifest string      `json:"installManifest"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{
		Name: "dev", BaseDomain: "apps.test", GatewayClass: "gc", GatewayNamespace: "gw-system", ClusterIssuer: "issuer",
	}).json(e.t, &created)
	c := &cluster{ID: created.Cluster.ID, Token: tokenFrom(e.t, created.InstallManifest)}
	admin.must(201, "POST", "/projects", nameRequest{"Shop"}).json(e.t, &c.Project)
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "staging", ClusterID: c.ID}).json(e.t, &c.Env)
	return c
}

// createProjectEnv adds another project with an environment on the same cluster, and
// returns its environment path.
func (e *env) createProjectEnv(admin *client, c *cluster, name string) string {
	var p, en struct {
		ID string `json:"id"`
	}
	admin.must(201, "POST", "/projects", nameRequest{name}).json(e.t, &p)
	admin.must(201, "POST", "/projects/"+p.ID+"/environments", createEnvironmentRequest{Name: "staging", ClusterID: c.ID}).json(e.t, &en)
	return "/projects/" + p.ID + "/environments/" + en.ID
}

func (c *cluster) envPath() string {
	return "/projects/" + c.Project.ID.String() + "/environments/" + c.Env.ID.String()
}

func (e *env) createApp(admin *client, c *cluster, name string, spec render.AppSpec) store.App {
	e.t.Helper()
	var a store.App
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: name, Spec: spec}).json(e.t, &a)
	return a
}

func TestEnrollmentTokenIsSingleUse(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)

	first := e.newAgentKeys()
	if r := first.enroll(e.client(), c.Token); r.Status != 200 {
		t.Fatalf("enroll: %d %s", r.Status, r.Body)
	}
	if first.clusterID != c.ID.String() {
		t.Fatalf("cluster: %s", first.clusterID)
	}
	second := e.newAgentKeys()
	if r := second.enroll(e.client(), c.Token); r.Status != 401 {
		t.Fatalf("token reused: %d", r.Status)
	}
	if r := second.enroll(e.client(), "made-up"); r.Status != 401 {
		t.Fatalf("made-up token accepted: %d", r.Status)
	}
	if !hasEvent(admin.audit("&action=agent."), "agent.enroll", "failed") {
		t.Fatal("failed enrollment was not audited")
	}
	var stored []byte
	if err := e.app.QueryRow(context.Background(), "SELECT token_hash FROM enrollment_tokens LIMIT 1").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), c.Token) {
		t.Fatal("token stored in plain text")
	}
}

func TestExpiredTokenIsRefused(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if _, err := e.app.Exec(context.Background(), "UPDATE enrollment_tokens SET expires_at = now() - interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	if r := e.newAgentKeys().enroll(e.client(), c.Token); r.Status != 401 {
		t.Fatalf("expired token accepted: %d", r.Status)
	}
}

func TestConnectRequiresTheEnrolledKey(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	real := e.newAgentKeys()
	real.enroll(e.client(), c.Token)

	impostor := e.newAgentKeys()
	impostor.clusterID, impostor.platform = real.clusterID, real.platform
	if err := impostor.connect(); err == nil {
		t.Fatal("an impostor connected")
	}
	if err := real.connect(); err != nil {
		t.Fatal(err)
	}
	if !hasEvent(admin.audit("&action=agent."), "agent.connect", "denied") {
		t.Fatal("rejected connection was not audited")
	}
}

func TestDeployReachesAgentAndSecretsStaySealed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}

	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	appPath := c.envPath() + "/apps/" + app.ID.String()
	const secretValue = "s3cret-value-for-test"
	admin.must(204, "PUT", appPath+"/secrets/API_KEY", secretRequest{secretValue})

	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	nudge := agent.mustRead().GetRevisionAvailable()
	if nudge == nil || nudge.Scope != c.Env.ID.String() {
		t.Fatalf("nudge: %v", nudge)
	}
	payload, b := agent.fetch(nudge.Scope, nudge.Revision)
	if !strings.Contains(string(joined(payload)), `"kind":"Deployment"`) {
		t.Fatal("no Deployment in bundle")
	}
	if strings.Contains(string(b.Payload), secretValue) {
		t.Fatal("secret value is in the bundle")
	}
	values := agent.openSecrets(b)
	if len(values) != 1 {
		t.Fatalf("values: %v", values)
	}
	for _, v := range values {
		if string(v) != secretValue {
			t.Fatalf("value: %s", v)
		}
	}

	// The value is unreadable at rest, in the audit log, and through the API.
	var ciphertext []byte
	if err := e.app.QueryRow(ctx, "SELECT ciphertext FROM secret_versions").Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ciphertext), secretValue) {
		t.Fatal("secret stored in plain text")
	}
	for _, ev := range admin.audit("") {
		if strings.Contains(string(ev.Changes), secretValue) {
			t.Fatalf("audit %s leaks the secret", ev.Action)
		}
	}
	if r := admin.must(200, "GET", appPath+"/secrets", nil); strings.Contains(string(r.Body), secretValue) {
		t.Fatal("API leaks the secret")
	}

	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{
		Scope: nudge.Scope, Revision: nudge.Revision, Ok: true,
		ResolvedImages: map[string]string{"nginx:1": "docker.io/library/nginx@sha256:abc"},
	}}})
	e.eventually("deployment applied", func() bool {
		var out struct {
			Apps []appView `json:"apps"`
		}
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &out)
		return len(out.Apps) == 1 && out.Apps[0].DeployStatus == "applied"
	})

	// The apply is traced to the person who deployed.
	var localID string
	if err := e.app.QueryRow(ctx, "SELECT id FROM users WHERE email = 'admin@test.local'").Scan(&localID); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range admin.audit("&action=deployment.") {
		if ev.Action == "deployment.applied" && strings.Contains(string(ev.Changes), localID) {
			found = true
		}
	}
	if !found {
		t.Fatal("applied record doesn't trace to the user")
	}

	// A later deploy keeps the pinned image, so the same revision means the same bytes.
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	next := agent.mustRead().GetRevisionAvailable()
	payload, _ = agent.fetch(next.Scope, next.Revision)
	if !strings.Contains(string(joined(payload)), "sha256:abc") {
		t.Fatal("redeploy lost the pinned image")
	}
}

func joined(p *agentv1.BundlePayload) []byte {
	var out []byte
	for _, m := range p.Manifests {
		out = append(out, m...)
	}
	return out
}

func (e *env) eventually(what string, ok func() bool) {
	e.t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for: %s", what)
}

func TestSavingASecretDoesNotChangeOtherAppsOnDeploy(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	a := e.createApp(admin, c, "a", render.AppSpec{Image: "nginx:1"})
	b := e.createApp(admin, c, "b", render.AppSpec{Image: "nginx:1"})
	pathA, pathB := c.envPath()+"/apps/"+a.ID.String(), c.envPath()+"/apps/"+b.ID.String()
	admin.must(204, "PUT", pathB+"/secrets/KEY", secretRequest{"one"})
	admin.must(202, "POST", pathB+"/deploy", map[string]any{})
	first := agent.mustRead().GetRevisionAvailable()
	_, bundle1 := agent.fetch(first.Scope, first.Revision)

	// B's new value isn't deployed, so deploying A must keep serving B's old one.
	admin.must(204, "PUT", pathB+"/secrets/KEY", secretRequest{"two"})
	admin.must(202, "POST", pathA+"/deploy", map[string]any{})
	second := agent.mustRead().GetRevisionAvailable()
	_, bundle2 := agent.fetch(second.Scope, second.Revision)
	for _, v := range agent.openSecrets(bundle2) {
		if string(v) != "one" {
			t.Fatalf("undeployed secret leaked into B: %s", v)
		}
	}
	_ = bundle1
}

func TestStatusIsLimitedToTheAgentsOwnCluster(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})

	var other struct {
		Cluster         clusterView `json:"cluster"`
		InstallManifest string      `json:"installManifest"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{Name: "other", BaseDomain: "o.test", GatewayClass: "gc", ClusterIssuer: "i"}).json(t, &other)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), tokenFrom(t, other.InstallManifest))
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{
		Workloads: []*agentv1.WorkloadStatus{{AppId: app.ID.String(), Desired: 1, Ready: 1, Phase: "healthy"}},
	}}})
	time.Sleep(300 * time.Millisecond)
	var count int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM workload_status").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("one cluster reported status for another's app")
	}
	// Nor can it fetch another cluster's bundles.
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_FetchBundle{FetchBundle: &agentv1.FetchBundle{Scope: c.Env.ID.String(), Revision: 1}}})
	if m := agent.mustRead(); m.GetBundle() != nil {
		t.Fatal("fetched another cluster's bundle")
	}
}

func TestReenrollRevokesTheOldAgent(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	var out struct {
		InstallManifest string `json:"installManifest"`
	}
	admin.must(200, "POST", "/clusters/"+c.ID.String()+"/reenroll", map[string]any{}).json(t, &out)
	if _, err := agent.read(); err == nil {
		t.Fatal("revoked agent kept its connection")
	}
	if err := agent.connect(); err == nil {
		t.Fatal("revoked key connected again")
	}
	fresh := e.newAgentKeys()
	if r := fresh.enroll(e.client(), tokenFrom(t, out.InstallManifest)); r.Status != 200 {
		t.Fatalf("new token refused: %d", r.Status)
	}
	if err := fresh.connect(); err != nil {
		t.Fatal(err)
	}
}

func TestAppAccessIsScopedToTheProject(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})

	var mine store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Mine"}).json(t, &mine)
	user, userID := e.addUser("mine@test.local")
	e.addTeam(admin, "Mine team", []uuid.UUID{mine.ID}, userID, "app:read", "app:deploy", "secret:write")

	// The other project doesn't exist as far as they can tell.
	appPath := c.envPath() + "/apps/" + app.ID.String()
	if r := user.do("POST", appPath+"/deploy", map[string]any{}); r.Status != 404 {
		t.Fatalf("deployed in another project: %d", r.Status)
	}
	// Naming their own project with another project's Environment finds nothing.
	crossed := "/projects/" + mine.ID.String() + "/environments/" + c.Env.ID.String() + "/apps/" + app.ID.String()
	if r := user.do("POST", crossed+"/deploy", map[string]any{}); r.Status != 404 {
		t.Fatalf("crossed project and environment: %d %s", r.Status, r.Body)
	}
	if r := user.do("PUT", crossed+"/secrets/X", secretRequest{"v"}); r.Status != 404 {
		t.Fatalf("set a secret across projects: %d", r.Status)
	}
}

func TestDeveloperCannotManageClusters(t *testing.T) {
	e := newEnv(t)
	e.signInAdmin()
	dev, _ := e.addUser("dev@test.local", "Developer")
	if r := dev.do("GET", "/clusters", nil); r.Status != 403 {
		t.Fatalf("developer listed clusters: %d", r.Status)
	}
	if r := dev.do("POST", "/clusters", createClusterRequest{Name: "x", BaseDomain: "a.test", GatewayClass: "g", ClusterIssuer: "i"}); r.Status != 403 {
		t.Fatalf("developer created a cluster: %d", r.Status)
	}
}

func TestPublicURLsAreUniquePerCluster(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.createApp(admin, c, "a", render.AppSpec{Image: "nginx:1", Port: 80, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "b", Spec: render.AppSpec{Image: "nginx:1", Port: 80, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}}})
	if r.Status != 409 || !strings.Contains(string(r.Body), "already used by a") {
		t.Fatalf("duplicate URL: %d %s", r.Status, r.Body)
	}
	// Another path on the same host is fine, even from another project.
	other := e.createProjectEnv(admin, c, "Other")
	b := admin.do("POST", other+"/apps", createAppRequest{Name: "b", Spec: render.AppSpec{Image: "nginx:1", Port: 80,
		Routes: []render.Route{{Host: "web.apps.test", Path: "other/", StripPrefix: true}}}})
	if b.Status != 201 {
		t.Fatalf("path route: %d %s", b.Status, b.Body)
	}
	// "/other" and "other/" are the same path.
	d := admin.do("POST", other+"/apps", createAppRequest{Name: "d", Spec: render.AppSpec{Image: "nginx:1", Port: 80,
		Routes: []render.Route{{Host: "web.apps.test", Path: "/other"}}}})
	if d.Status != 409 {
		t.Fatalf("same path: %d %s", d.Status, d.Body)
	}
	// Clients that still send publicUrls get a route on /.
	raw := admin.do("POST", other+"/apps", map[string]any{"name": "legacy", "spec": map[string]any{"image": "nginx:1", "publicUrls": []string{"legacy.apps.test"}}})
	if raw.Status != 201 {
		t.Fatalf("legacy: %d %s", raw.Status, raw.Body)
	}
}

func TestProjectWithEnvironmentsCannotBeDeleted(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if r := admin.do("DELETE", "/projects/"+c.Project.ID.String(), nil); r.Status != 409 {
		t.Fatalf("deleted a project with environments: %d %s", r.Status, r.Body)
	}
	if r := admin.do("DELETE", "/clusters/"+c.ID.String(), nil); r.Status != 409 {
		t.Fatalf("deleted a cluster with environments: %d", r.Status)
	}
}

func TestDeletingAnEnvironmentQueuesAnEmptyBundle(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "DELETE", c.envPath(), nil)
	nudge := agent.mustRead().GetRevisionAvailable()
	payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
	if len(payload.Manifests) != 0 {
		t.Fatalf("bundle not empty: %d manifests", len(payload.Manifests))
	}
}

// Three quick deploys send three nudges, and the agent applies only the newest. That one
// bundle holds all three changes, so all three deployments must finish.
func TestApplyingANewerBundleSettlesEarlierDeployments(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	var last *agentv1.RevisionAvailable
	for _, name := range []string{"a", "b", "c"} {
		app := e.createApp(admin, c, name, render.AppSpec{Image: "nginx:1"})
		admin.must(202, "POST", c.envPath()+"/apps/"+app.ID.String()+"/deploy", map[string]any{})
		last = agent.mustRead().GetRevisionAvailable()
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{
		Scope: last.Scope, Revision: last.Revision, Ok: true,
	}}})
	e.eventually("all deployments applied", func() bool {
		var out struct {
			Apps []appView `json:"apps"`
		}
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &out)
		for _, a := range out.Apps {
			if a.DeployStatus != "applied" {
				return false
			}
		}
		return len(out.Apps) == 3
	})
}

func TestChangingGatewayNamespaceRerendersEnvironments(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	admin.must(202, "POST", c.envPath()+"/apps/"+app.ID.String()+"/deploy", map[string]any{})
	agent.mustRead()

	admin.must(204, "PATCH", "/clusters/"+c.ID.String(), updateClusterRequest{GatewayNamespace: "envoy-gateway-system"})
	nudge := agent.mustRead().GetRevisionAvailable()
	if nudge == nil || nudge.Scope != c.Env.ID.String() {
		t.Fatalf("no new bundle: %v", nudge)
	}
	payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
	if !strings.Contains(string(joined(payload)), "envoy-gateway-system") {
		t.Fatal("the policy still names the old namespace")
	}
	if r := admin.do("PATCH", "/clusters/"+c.ID.String(), updateClusterRequest{GatewayNamespace: "Not Valid"}); r.Status != 400 {
		t.Fatalf("invalid namespace: %d", r.Status)
	}
	if !hasEvent(admin.audit("&action=cluster."), "cluster.update", "success") {
		t.Fatal("the change was not audited")
	}
}

func TestChangingGatewayClassRebuildsTheGateway(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}

	admin.must(204, "PATCH", "/clusters/"+c.ID.String(), updateClusterRequest{GatewayNamespace: "gw-system", GatewayClass: "cilium"})
	nudge := agent.mustRead().GetRevisionAvailable()
	if nudge == nil || nudge.Scope != render.ClusterScope {
		t.Fatalf("no new cluster bundle: %v", nudge)
	}
	// The Environment's bundle is rebuilt too, as for any cluster update.
	if env := agent.mustRead().GetRevisionAvailable(); env == nil || env.Scope != c.Env.ID.String() {
		t.Fatalf("no new environment bundle: %v", env)
	}
	payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
	if !strings.Contains(string(joined(payload)), `"gatewayClassName":"cilium"`) {
		t.Fatal("the Gateway still names the old class")
	}
	var out struct {
		Clusters []clusterView `json:"clusters"`
	}
	admin.must(200, "GET", "/clusters", nil).json(t, &out)
	if len(out.Clusters) != 1 || out.Clusters[0].GatewayClass != "cilium" {
		t.Fatalf("not saved: %+v", out.Clusters)
	}
	if r := admin.do("PATCH", "/clusters/"+c.ID.String(), updateClusterRequest{GatewayNamespace: "gw-system", GatewayClass: "Not Valid"}); r.Status != 400 {
		t.Fatalf("invalid class: %d", r.Status)
	}
}

func TestIngressRulesGoLiveOnDeployAndDrawLinks(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	pay := e.createApp(admin, c, "pay", render.AppSpec{Image: "nginx:1"})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	agent.mustRead()

	fromWeb := render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "web"}}}}}
	admin.must(204, "PUT", c.envPath()+"/apps/"+pay.ID.String()+"/network", fromWeb)
	links := func() []linkView {
		var v struct {
			Links []linkView `json:"links"`
		}
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &v)
		return v.Links
	}
	if l := links(); len(l) != 1 || l[0].From != web.ID || l[0].To != pay.ID || l[0].State != "ingress-only" || l[0].LiveState != "" {
		t.Fatalf("one-sided link: %+v", l)
	}
	// Egress is restricted by default, so web also needs to allow traffic to pay.
	toPay := render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "pay"}}}}}
	admin.must(204, "PUT", c.envPath()+"/apps/"+web.ID.String()+"/network", toPay)
	if l := links(); len(l) != 1 || l[0].From != web.ID || l[0].To != pay.ID || l[0].State != "open" || l[0].LiveState != "" {
		t.Fatalf("pending link: %+v", l)
	}

	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	nudge := agent.mustRead().GetRevisionAvailable()
	payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
	if !strings.Contains(string(joined(payload)), "pay-ingress") {
		t.Fatal("deploy didn't open the path")
	}
	if l := links(); len(l) != 1 || l[0].LiveState != "open" {
		t.Fatalf("live link: %+v", l)
	}
	if r := admin.do("POST", c.envPath()+"/deploy", map[string]any{}); r.Status != 409 {
		t.Fatalf("empty deploy: %d", r.Status)
	}
}

func TestNetworkRulesNameAppsInTheSameEnvironment(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String() + "/network"
	rule := func(app string) render.NetworkSpec {
		return render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: app}}}}}
	}
	admin.must(400, "PUT", path, rule("pay")) // Not in this environment
	admin.must(400, "PUT", path, rule("web")) // Itself
}

func TestEventsFireWhenAnEnvironmentChanges(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	req, _ := http.NewRequest("GET", e.http.URL+"/api/v1"+c.envPath()+"/events", nil)
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	got := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(res.Body).ReadString('\n')
		got <- line
	}()
	admin.must(202, "POST", c.envPath()+"/apps/"+web.ID.String()+"/deploy", map[string]any{})
	select {
	case line := <-got:
		if !strings.Contains(line, "changed") {
			t.Fatalf("event: %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event arrived")
	}
}

func TestPlainStatus(t *testing.T) {
	for _, reason := range []string{"ImagePullBackOff", "CrashLoopBackOff", "OOMKilled", "FailedScheduling"} {
		if got := plainStatus(reason, ""); got == "" || containsAny(got, "Pod", "Backoff", "kube") {
			t.Errorf("%s: %q", reason, got)
		}
	}
	if !strings.Contains(plainStatus("CreateContainerConfigError", "container has runAsNonRoot and image will run as root (pod: \"rooted-7f9c_shop-staging(1a2b)\", container: app)"), "root") {
		t.Error("root image message")
	}
	var _ = json.Marshal
}
