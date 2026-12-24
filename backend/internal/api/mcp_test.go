package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/config"
	"aduana/backend/internal/mcpsrv"
	"aduana/backend/internal/render"
)

const testRedirect = "http://127.0.0.1:33418/callback"

// newMCPEnv is a test server whose public URL lets MCP run (HTTP is allowed on localhost).
func newMCPEnv(t *testing.T) *env {
	return newEnv(t, func(c *config.Config) {
		c.PublicURL = "http://localhost"
		c.MCP = config.MCP{Enabled: true, ConnectionDays: 7}
	})
}

func pkcePair() (verifier, challenge string) {
	verifier = strings.Repeat("v", 20) + uuid.NewString() // 56 characters of the allowed alphabet
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// raw sends a request outside the session client: form bodies, no cookies.
func (e *env) raw(method, path, contentType, body string, header map[string]string) (int, http.Header, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.http.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, b
}

func (e *env) registerClient(name string, redirects ...string) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"client_name": name, "redirect_uris": redirects,
		"grant_types": []string{"authorization_code", "refresh_token"}, "token_endpoint_auth_method": "none", "application_type": "native"})
	status, _, body := e.raw("POST", "/api/v1/oauth/register", "application/json", string(b), nil)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return status, out
}

type consentRequest struct {
	clientID, redirect, challenge, scope, state string
}

func (r consentRequest) params() authorizeParams {
	return authorizeParams{ResponseType: "code", ClientID: r.clientID, RedirectURI: r.redirect, CodeChallenge: r.challenge,
		CodeChallengeMethod: "S256", State: r.state, Scope: r.scope, Resource: "http://localhost/mcp"}
}

func (r consentRequest) query() string {
	p := r.params()
	q := url.Values{"response_type": {p.ResponseType}, "client_id": {p.ClientID}, "redirect_uri": {p.RedirectURI},
		"code_challenge": {p.CodeChallenge}, "code_challenge_method": {p.CodeChallengeMethod}, "state": {p.State},
		"scope": {p.Scope}, "resource": {p.Resource}}
	return q.Encode()
}

// decide posts the person's decision on the consent page and returns where it sends them.
func (c *client) decide(r consentRequest, allow bool, scope string) *url.URL {
	c.e.t.Helper()
	var out struct {
		Redirect string `json:"redirect"`
	}
	c.must(200, "POST", "/oauth/authorize", map[string]any{"params": r.params(), "allow": allow, "scope": scope}).json(c.e.t, &out)
	u, err := url.Parse(out.Redirect)
	if err != nil {
		c.e.t.Fatal(err)
	}
	return u
}

func (e *env) tokenRequest(form url.Values) (int, map[string]any) {
	e.t.Helper()
	status, _, body := e.raw("POST", "/api/v1/oauth/token", "application/x-www-form-urlencoded", form.Encode(), nil)
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return status, out
}

type mcpTokens struct {
	clientID, access, refresh, scope string
}

// mcpConnect runs the whole OAuth flow for the signed-in person, as Claude Code does.
func (c *client) mcpConnect(scope string) mcpTokens {
	e := c.e
	e.t.Helper()
	status, reg := e.registerClient("Claude Code", testRedirect)
	if status != 201 {
		e.t.Fatalf("register: %d %v", status, reg)
	}
	clientID := reg["client_id"].(string)
	verifier, challenge := pkcePair()
	r := consentRequest{clientID: clientID, redirect: testRedirect, challenge: challenge, scope: scopeRead + " " + scopeWrite, state: "s1"}
	back := c.decide(r, true, scope)
	status, tok := e.tokenRequest(url.Values{"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")},
		"redirect_uri": {testRedirect}, "client_id": {clientID}, "code_verifier": {verifier}, "resource": {"http://localhost/mcp"}})
	if status != 200 {
		e.t.Fatalf("token: %d %v", status, tok)
	}
	return mcpTokens{clientID: clientID, access: tok["access_token"].(string), refresh: tok["refresh_token"].(string), scope: tok["scope"].(string)}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (e *env) mcpSession(token string) *mcp.ClientSession {
	e.t.Helper()
	cl := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	s, err := cl.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: e.http.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{token}}}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = s.Close() })
	return s
}

// callTool calls a tool and decodes its structured result. A tool error fails the test
// unless wantError is set.
func callTool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, wantError bool, out any) string {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := ""
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	if res.IsError != wantError {
		t.Fatalf("%s: IsError %v: %s", name, res.IsError, text)
	}
	if out != nil && !wantError {
		raw, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s: %v: %s", name, err, raw)
		}
	}
	return text
}

// mcpStatus is what /mcp answers a token, before any protocol.
func (e *env) mcpStatus(token string) int {
	e.t.Helper()
	status, _, _ := e.raw("POST", "/mcp", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
		map[string]string{"Authorization": "Bearer " + token, "Accept": "application/json, text/event-stream"})
	return status
}

func TestMCPIsOffWithoutHTTPS(t *testing.T) {
	e := newEnv(t) // http://aduana.test: not HTTPS and not local
	if status, _, _ := e.raw("POST", "/mcp", "application/json", "{}", nil); status != 404 {
		t.Fatalf("/mcp: %d", status)
	}
	if status, _ := e.registerClient("x", testRedirect); status != 404 {
		t.Fatalf("register: %d", status)
	}
}

func TestMCPDiscovery(t *testing.T) {
	e := newMCPEnv(t)
	status, header, _ := e.raw("POST", "/mcp", "application/json", "{}", nil)
	if status != 401 || !strings.Contains(header.Get("WWW-Authenticate"), `resource_metadata="http://localhost/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("unauthenticated /mcp: %d %q", status, header.Get("WWW-Authenticate"))
	}
	_, _, body := e.raw("GET", "/.well-known/oauth-protected-resource/mcp", "", "", nil)
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	_ = json.Unmarshal(body, &prm)
	if prm.Resource != "http://localhost/mcp" || !slices.Equal(prm.AuthorizationServers, []string{"http://localhost"}) {
		t.Fatalf("protected resource metadata: %s", body)
	}
	_, _, body = e.raw("GET", "/.well-known/oauth-authorization-server", "", "", nil)
	var as map[string]any
	_ = json.Unmarshal(body, &as)
	if as["issuer"] != "http://localhost" || as["token_endpoint"] != "http://localhost/api/v1/oauth/token" ||
		as["authorization_endpoint"] != "http://localhost/oauth/authorize" || as["authorization_response_iss_parameter_supported"] != true {
		t.Fatalf("authorization server metadata: %s", body)
	}
	if m, _ := as["code_challenge_methods_supported"].([]any); len(m) != 1 || m[0] != "S256" {
		t.Fatalf("PKCE methods: %v", as["code_challenge_methods_supported"])
	}
}

func TestMCPOAuthFlow(t *testing.T) {
	e := newMCPEnv(t)
	dev, _ := e.addUser("dev@test.local", "Developer")

	// Redirect targets: HTTPS anywhere, HTTP only on this machine.
	if status, out := e.registerClient("bad", "http://evil.example/cb"); status != 400 || out["error"] != "invalid_redirect_uri" {
		t.Fatalf("plain HTTP elsewhere: %d %v", status, out)
	}
	if status, out := e.registerClient("bad", "myapp://cb"); status != 400 {
		t.Fatalf("custom scheme: %d %v", status, out)
	}
	if status, _ := e.registerClient("hosted", "https://example.com/cb"); status != 201 {
		t.Fatalf("HTTPS: %d", status)
	}
	_, reg := e.registerClient("Claude Code", testRedirect)
	clientID := reg["client_id"].(string)
	verifier, challenge := pkcePair()
	r := consentRequest{clientID: clientID, redirect: "http://127.0.0.1:5555/callback", challenge: challenge, scope: scopeRead + " " + scopeWrite, state: "xyz"}

	// The consent page needs a session; a loopback redirect may use another port.
	if res := e.client().do("GET", "/oauth/authorize?"+r.query(), nil); res.Status != 401 {
		t.Fatalf("without a session: %d", res.Status)
	}
	var view consentView
	dev.must(200, "GET", "/oauth/authorize?"+r.query(), nil).json(t, &view)
	if view.ClientName != "Claude Code" || !view.Loopback || !view.AllowWrite || view.RedirectHost != "127.0.0.1:5555" || view.Days != 7 {
		t.Fatalf("consent view: %+v", view)
	}
	bad := r
	bad.redirect = "http://127.0.0.1:5555/other"
	dev.must(400, "GET", "/oauth/authorize?"+bad.query(), nil)
	bad = r
	bad.challenge = ""
	dev.must(400, "GET", "/oauth/authorize?"+bad.query(), nil)
	bad = r
	bad.clientID = "made-up"
	dev.must(400, "GET", "/oauth/authorize?"+bad.query(), nil)

	// Refusing sends the client an error, with the state and the issuer.
	back := dev.decide(r, false, "")
	if back.Query().Get("error") != "access_denied" || back.Query().Get("state") != "xyz" || back.Query().Get("iss") != "http://localhost" {
		t.Fatalf("deny: %s", back)
	}

	// A client that asked only to read can't be given changes.
	readOnly := r
	readOnly.scope = scopeRead
	dev.must(400, "POST", "/oauth/authorize", map[string]any{"params": readOnly.params(), "allow": true, "scope": "write"})

	back = dev.decide(r, true, "write")
	code := back.Query().Get("code")
	if code == "" || back.Query().Get("iss") != "http://localhost" || back.Port() != "5555" {
		t.Fatalf("allow: %s", back)
	}
	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {r.redirect}, "client_id": {clientID}, "code_verifier": {verifier}}

	wrong := url.Values{}
	for k, v := range exchange {
		wrong[k] = v
	}
	wrong.Set("code_verifier", strings.Repeat("x", 50))
	if status, out := e.tokenRequest(wrong); status != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", status, out)
	}
	wrong.Set("code_verifier", verifier)
	wrong.Set("redirect_uri", testRedirect)
	if status, _ := e.tokenRequest(wrong); status != 400 {
		t.Fatalf("other redirect: %d", status)
	}
	status, tok := e.tokenRequest(exchange)
	if status != 200 || tok["token_type"] != "Bearer" || tok["scope"] != scopeRead+" "+scopeWrite {
		t.Fatalf("exchange: %d %v", status, tok)
	}
	access, refresh := tok["access_token"].(string), tok["refresh_token"].(string)
	if e.mcpStatus(access) != 200 {
		t.Fatal("new access token refused")
	}

	// A refresh token rotates; the access token it replaces keeps working until it expires.
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}}
	status, tok2 := e.tokenRequest(refreshForm)
	if status != 200 || tok2["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", status, tok2)
	}
	if e.mcpStatus(tok2["access_token"].(string)) != 200 || e.mcpStatus(access) != 200 {
		t.Fatal("tokens refused after a refresh")
	}
	// Another client can't use it.
	_, other := e.registerClient("Other", testRedirect)
	if status, _ := e.tokenRequest(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok2["refresh_token"].(string)}, "client_id": {other["client_id"].(string)}}); status != 400 {
		t.Fatalf("another client's refresh: %d", status)
	}
	// Used again after the grace period, the old refresh token ends the connection.
	old := refreshReuseGrace
	refreshReuseGrace = 0
	t.Cleanup(func() { refreshReuseGrace = old })
	time.Sleep(10 * time.Millisecond)
	if status, _ := e.tokenRequest(refreshForm); status != 400 {
		t.Fatalf("reused refresh token: %d", status)
	}
	if e.mcpStatus(tok2["access_token"].(string)) != 401 {
		t.Fatal("connection still works after its refresh token was reused")
	}
	// So does a code presented twice.
	tokens := dev.mcpConnect("read")
	if status, _ := e.tokenRequest(exchange); status != 400 {
		t.Fatalf("replayed code: %d", status)
	}
	if tokens.scope != scopeRead {
		t.Fatalf("read-only scope: %q", tokens.scope)
	}

	// Revoking the refresh token ends the connection.
	if status, _, _ := e.raw("POST", "/api/v1/oauth/revoke", "application/x-www-form-urlencoded", url.Values{"token": {tokens.refresh}}.Encode(), nil); status != 200 {
		t.Fatalf("revoke: %d", status)
	}
	if e.mcpStatus(tokens.access) != 401 {
		t.Fatal("revoked connection still works")
	}

	admin, _ := e.signInAdmin()
	events := admin.audit("&action=oauth.")
	for _, want := range []string{"oauth.grant", "oauth.deny", "oauth.refresh_reuse", "oauth.revoke"} {
		if !hasEvent(events, want, "success") {
			t.Errorf("no %s record", want)
		}
	}
}

func TestMCPConnectionsEnd(t *testing.T) {
	e := newMCPEnv(t)
	dev, devID := e.addUser("dev@test.local", "Developer")
	other, _ := e.addUser("other@test.local", "Developer")

	first := dev.mcpConnect("write")
	var list struct {
		Grants  []grantView `json:"grants"`
		Enabled bool        `json:"enabled"`
	}
	dev.must(200, "GET", "/oauth/grants", nil).json(t, &list)
	if len(list.Grants) != 1 || list.Grants[0].ClientName != "Claude Code" || list.Grants[0].Scope != "write" || !list.Enabled {
		t.Fatalf("grants: %+v", list)
	}
	id := list.Grants[0].ID
	other.must(404, "DELETE", "/oauth/grants/"+id.String(), nil)
	if e.mcpStatus(first.access) != 200 {
		t.Fatal("someone else revoked the connection")
	}
	dev.must(204, "DELETE", "/oauth/grants/"+id.String(), nil)
	if e.mcpStatus(first.access) != 401 {
		t.Fatal("revoked in Profile but still works")
	}

	// A connection ends after its days.
	second := dev.mcpConnect("read")
	if _, err := e.app.Exec(context.Background(), `UPDATE oauth_grants SET expires_at = now() - interval '1 second' WHERE revoked_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	if e.mcpStatus(second.access) != 401 {
		t.Fatal("expired connection still works")
	}
	if status, _ := e.tokenRequest(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {second.refresh}, "client_id": {second.clientID}}); status != 400 {
		t.Fatalf("expired connection refreshed: %d", status)
	}

	// Disabling the person ends their connections.
	third := dev.mcpConnect("read")
	admin, _ := e.signInAdmin()
	admin.must(204, "PATCH", "/users/"+devID.String(), map[string]any{"disabled": true})
	if e.mcpStatus(third.access) != 401 {
		t.Fatal("disabled user's connection still works")
	}
	var revoked bool
	_ = e.app.QueryRow(context.Background(), `SELECT bool_and(revoked_at IS NOT NULL) FROM oauth_grants WHERE user_id = $1 AND expires_at > now()`, devID).Scan(&revoked)
	if !revoked {
		t.Fatal("disabling didn't revoke the connections")
	}
}

func TestMCPReadTools(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	dev, _ := e.addUser("dev@test.local", "Developer")
	e.createProjectEnv(admin, c, "Secret") // After the developer joined: they can't see it

	s := e.mcpSession(dev.mcpConnect("read").access)
	tools, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
		if feedback := tl.Name == "send_feedback" || tl.Name == "vote_feedback"; tl.Annotations.ReadOnlyHint == feedback {
			t.Errorf("%s is listed to a read-only connection with ReadOnlyHint %v", tl.Name, tl.Annotations.ReadOnlyHint)
		}
	}
	slices.Sort(names)
	want := mcpsrv.ToolNames(false)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("tools: %v, want %v", names, want)
	}

	var who mcpsrv.WhoamiOut
	callTool(t, s, "whoami", nil, false, &who)
	if who.Email != "dev@test.local" || who.CanMakeChanges || who.Client != "Claude Code" {
		t.Fatalf("whoami: %+v", who)
	}

	var projects mcpsrv.ProjectsOut
	callTool(t, s, "list_projects", nil, false, &projects)
	if len(projects.Projects) != 1 || projects.Projects[0].Name != "Shop" || projects.Projects[0].Environments[0].Apps != 1 {
		t.Fatalf("projects: %+v", projects)
	}
	if msg := callTool(t, s, "list_environments", map[string]any{"project": "Secret"}, true, nil); !strings.Contains(msg, `no project named "Secret"`) {
		t.Fatalf("hidden project: %s", msg)
	}

	var envs mcpsrv.EnvironmentsOut
	callTool(t, s, "list_environments", map[string]any{"project": "shop"}, false, &envs)
	if len(envs.Environments) != 1 || envs.Environments[0].Name != "staging" || envs.Environments[0].Cluster != "dev" {
		t.Fatalf("environments: %+v", envs)
	}

	var apps mcpsrv.AppsOut
	callTool(t, s, "list_apps", map[string]any{"project": "Shop", "environment": "staging"}, false, &apps)
	if len(apps.Apps) != 1 || apps.Apps[0].Name != "web" || apps.Apps[0].State != "not deployed" || !apps.Apps[0].PendingChanges ||
		apps.Apps[0].Source != "image nginx:1.27" {
		t.Fatalf("apps: %+v", apps)
	}

	var app mcpsrv.AppOut
	callTool(t, s, "get_app", map[string]any{"project": "Shop", "environment": "staging", "app": "web"}, false, &app)
	if app.Settings["image"] != "nginx:1.27" || len(app.Pending) == 0 || app.DeployedRevision != nil {
		t.Fatalf("app: %+v", app)
	}
	if msg := callTool(t, s, "get_app", map[string]any{"project": "Shop", "environment": "staging", "app": "api"}, true, nil); !strings.Contains(msg, "These exist: web") {
		t.Fatalf("unknown app: %s", msg)
	}
}

// Only routes marked for MCP are reachable, and only with the right scope. Refusals are
// audited like any other.
func TestMCPGuard(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	a := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	dev, devID := e.addUser("dev@test.local", "Developer")
	_ = dev
	user, err := e.srv.q.GetUser(context.Background(), devID)
	if err != nil {
		t.Fatal(err)
	}
	p := &mcpPrincipal{user: user, grantID: uuid.New(), client: "Claude Code", write: true,
		meta: audit.Meta{RequestID: "r1", UserAgent: "mcp/Claude Code grant=12345678"}}
	params := map[string]string{"projectID": c.Project.ID.String(), "environmentID": c.Env.ID.String(), "appID": a.ID.String(), "feedbackID": "1"}
	ctx := context.Background()

	for _, route := range []string{"DELETE " + appPath, "GET /auth/me", "POST /oauth/register", "GET /clusters",
		"PUT /feedback/{feedbackID}/status", "DELETE /feedback/{feedbackID}/vote", "DELETE /feedback/{feedbackID}"} {
		if res := e.srv.dispatch(ctx, p, mcpsrv.Request{Route: route, Params: params}); res.Status != 403 {
			t.Errorf("%s: %d %s", route, res.Status, res.Body)
		}
	}
	if res := e.srv.dispatch(ctx, p, mcpsrv.Request{Route: "GET " + envPath + "/apps", Params: params}); res.Status != 200 {
		t.Fatalf("marked route: %d %s", res.Status, res.Body)
	}
	if res := e.srv.dispatch(ctx, p, mcpsrv.Request{Route: "GET " + envPath + "/apps", Params: map[string]string{"projectID": "../x", "environmentID": "y"}}); res.Status != 400 {
		t.Fatalf("path escape: %d", res.Status)
	}
	var denied struct {
		Changes  json.RawMessage
		Agent    string
		Actor    string
		Severity string
	}
	err = e.app.QueryRow(ctx, `SELECT changes, user_agent, actor_label FROM audit_events WHERE action = 'access.denied' AND target_id = $1`,
		"DELETE "+appPath).Scan(&denied.Changes, &denied.Agent, &denied.Actor)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(denied.Agent, "mcp/Claude Code") || !strings.Contains(string(denied.Changes), "not available over MCP") ||
		!strings.Contains(denied.Actor, "dev@test.local") {
		t.Fatalf("denial record: %s %q %q", denied.Changes, denied.Agent, denied.Actor)
	}

	// A browser can't claim to be an MCP connection.
	req, _ := http.NewRequest("PUT", e.http.URL+"/api/v1/projects/"+c.Project.ID.String()+"/favorite", nil)
	req.Header.Set("X-CSRF-Token", admin.csrf)
	req.Header.Set("User-Agent", "mcp/Claude Code grant=00000000")
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	var ua string
	_ = e.app.QueryRow(ctx, `SELECT user_agent FROM audit_events WHERE action LIKE 'project.favorite%' ORDER BY occurred_at DESC LIMIT 1`).Scan(&ua)
	if !strings.HasPrefix(ua, "claimed mcp/") {
		t.Fatalf("spoofed client recorded as %q", ua)
	}
}

// planOf calls deploy or rollback and returns its plan.
func planOf(t *testing.T, s *mcp.ClientSession, tool string, args map[string]any) mcpsrv.PlanOut {
	t.Helper()
	var p mcpsrv.PlanOut
	callTool(t, s, tool, args, false, &p)
	return p
}

func TestMCPChangeAndDeploy(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if _, err := e.app.Exec(context.Background(), `UPDATE clusters SET agent_version = '0.14.0'`); err != nil {
		t.Fatal(err)
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("write").access)
	at := map[string]any{"project": "Shop", "environment": "staging"}
	app := func(extra map[string]any) map[string]any {
		out := map[string]any{"project": "Shop", "environment": "staging", "app": "db"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	// A full app, piece by piece. Nothing deploys.
	var saved mcpsrv.SavedOut
	callTool(t, s, "create_app", map[string]any{"project": "Shop", "environment": "staging", "name": "db", "image": "postgres:17", "port": 5432}, false, &saved)
	if len(saved.Pending) == 0 {
		t.Fatalf("create: %+v", saved)
	}
	callTool(t, s, "set_volume", app(map[string]any{"mountPath": "/var/lib/postgresql/data", "sizeGi": 5}), false, nil)
	callTool(t, s, "set_config_file", app(map[string]any{"path": "/etc/db/extra.conf", "content": "max_connections = 50\n"}), false, nil)
	callTool(t, s, "set_config_file", app(map[string]any{"path": "/etc/db/other.conf", "content": "a\n"}), false, nil)
	callTool(t, s, "remove_config_file", app(map[string]any{"path": "/etc/db/other.conf"}), false, nil)
	callTool(t, s, "set_variables", app(map[string]any{"set": []map[string]any{
		{"name": "POSTGRES_USER", "value": "shop"}, {"name": "POSTGRES_PASSWORD", "value": "${{ secret(32) }}", "secret": true}}}), false, nil)
	callTool(t, s, "update_app_settings", app(map[string]any{"memory": "512Mi", "appSecurity": map[string]any{"user": 999, "group": 999}}), false, nil)

	var got mcpsrv.AppOut
	callTool(t, s, "get_app", app(nil), false, &got)
	vol, _ := got.Settings["volume"].(map[string]any)
	files, _ := got.Settings["configFiles"].([]any)
	res, _ := got.Settings["resources"].(map[string]any)
	if vol["mountPath"] != "/var/lib/postgresql/data" || vol["sizeGi"] != float64(5) || len(files) != 1 || res["memory"] != "512Mi" ||
		!slices.Equal(got.Secrets, []string{"POSTGRES_PASSWORD"}) || got.DeployedRevision != nil {
		t.Fatalf("app: %+v", got)
	}
	deploy, ok := got.Settings["deploy"].(map[string]any)
	if !ok || deploy["workload"] != "stateful" {
		t.Fatalf("a volume didn't make the app stateful: %v", got.Settings["deploy"])
	}

	// A never-deployed app can't be discarded here: that deletes it.
	if msg := callTool(t, s, "discard_changes", app(nil), true, nil); !strings.Contains(msg, "never deployed") {
		t.Fatalf("discard: %s", msg)
	}

	// The first call only plans.
	plan := planOf(t, s, "deploy", app(nil))
	if plan.Status != "needs_confirmation" || plan.Confirmation == "" || len(plan.Plan) != 1 || plan.Plan[0].App != "db" || len(plan.Plan[0].Changes) == 0 {
		t.Fatalf("plan: %+v", plan)
	}
	if e.deployedRevision(uuid.MustParse(got.ID)) != nil {
		t.Fatal("planning deployed")
	}
	// A change after the plan voids its code.
	callTool(t, s, "set_variables", app(map[string]any{"set": []map[string]any{{"name": "TZ", "value": "UTC"}}}), false, nil)
	stale := planOf(t, s, "deploy", app(map[string]any{"confirmation": plan.Confirmation}))
	if stale.Status != "plan_changed" || stale.Confirmation == plan.Confirmation || e.deployedRevision(uuid.MustParse(got.ID)) != nil {
		t.Fatalf("stale code: %+v", stale)
	}
	done := planOf(t, s, "deploy", app(map[string]any{"confirmation": stale.Confirmation}))
	if done.Status != "deploying" || !slices.Equal(done.Deploying, []string{"db"}) || e.deployedRevision(uuid.MustParse(got.ID)) == nil {
		t.Fatalf("deploy: %+v", done)
	}
	first := *e.deployedRevision(uuid.MustParse(got.ID))

	// The API refuses a fingerprint that no longer matches, even if the tool's check passed.
	appPath := c.envPath() + "/apps/" + got.ID
	if r := dev.do("POST", appPath+"/deploy", map[string]any{"fingerprint": "app:" + got.ID + ":1"}); r.Status != 409 || r.Code() != "plan_changed" {
		t.Fatalf("stale fingerprint: %d %s", r.Status, r.Body)
	}

	// A whole-environment deploy says it ships everyone's changes.
	e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	callTool(t, s, "update_app_settings", app(map[string]any{"cpu": "250m"}), false, nil)
	envPlan := planOf(t, s, "deploy", at)
	if envPlan.Status != "needs_confirmation" || len(envPlan.Plan) != 2 || !slices.ContainsFunc(envPlan.Notes, func(n string) bool { return strings.Contains(n, "other people") }) {
		t.Fatalf("environment plan: %+v", envPlan)
	}
	args := map[string]any{"project": "Shop", "environment": "staging", "message": "from Claude", "confirmation": envPlan.Confirmation}
	if r := planOf(t, s, "deploy", args); r.Status != "deploying" || len(r.Deploying) != 2 {
		t.Fatalf("environment deploy: %+v", r)
	}
	if msg := callTool(t, s, "deploy", app(nil), true, nil); !strings.Contains(msg, "no changes waiting") {
		t.Fatalf("nothing to deploy: %s", msg)
	}

	// Rollback plans too.
	rb := planOf(t, s, "rollback", app(map[string]any{"revision": first}))
	if rb.Status != "needs_confirmation" || len(rb.Notes) == 0 {
		t.Fatalf("rollback plan: %+v", rb)
	}
	if r := planOf(t, s, "rollback", app(map[string]any{"revision": first, "confirmation": rb.Confirmation})); r.Status != "deploying" {
		t.Fatalf("rollback: %+v", r)
	}
	var hist mcpsrv.DeploymentsOut
	callTool(t, s, "list_deployments", app(nil), false, &hist)
	if len(hist.Deployments) < 3 || hist.Deployments[0].Kind != "rollback" {
		t.Fatalf("history: %+v", hist.Deployments)
	}
	var status mcpsrv.DeployStatusOut
	callTool(t, s, "get_deploy_status", app(nil), false, &status)
	if status.Status == "" || len(status.Steps) == 0 {
		t.Fatalf("status: %+v", status)
	}
	var action mcpsrv.ActionOut
	callTool(t, s, "restart", app(nil), false, &action)

	// With approval on, confirming files a request.
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true})
	callTool(t, s, "set_variables", app(map[string]any{"set": []map[string]any{{"name": "TZ", "value": "Europe/Madrid"}}}), false, nil)
	plan = planOf(t, s, "deploy", app(nil))
	if !plan.RequiresApproval {
		t.Fatalf("approval not shown: %+v", plan)
	}
	if r := planOf(t, s, "deploy", app(map[string]any{"confirmation": plan.Confirmation})); r.Status != "requested" {
		t.Fatalf("approval: %+v", r)
	}
	var reqs mcpsrv.RequestsOut
	callTool(t, s, "list_deploy_requests", at, false, &reqs)
	if len(reqs.Requests) != 1 {
		t.Fatalf("requests: %+v", reqs)
	}

	// Activity names the client.
	var act struct {
		Events []activityItem `json:"events"`
	}
	dev.must(200, "GET", "/projects/"+c.Project.ID.String()+"/activity", nil).json(t, &act)
	via := 0
	for _, ev := range act.Events {
		if ev.Via == "Claude Code" {
			via++
		}
	}
	if via == 0 {
		t.Fatalf("no activity via Claude Code: %+v", act.Events)
	}
}

// A volume can't be detached through the partial update, which has no way to say so; the
// web app's PUT does it.
func TestPatchAppKeepsWhatItIsNotTold(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if _, err := e.app.Exec(context.Background(), `UPDATE clusters SET agent_version = '0.14.0'`); err != nil {
		t.Fatal(err)
	}
	a := e.createApp(admin, c, "db", render.AppSpec{Image: "postgres:17", Port: 5432, Variables: map[string]string{"A": "1"},
		ConfigFiles: []render.ConfigFile{{Path: "/etc/a", Content: "a"}}})
	path := c.envPath() + "/apps/" + a.ID.String()
	admin.must(204, "PATCH", path, map[string]any{"volume": map[string]any{"mountPath": "/data", "sizeGi": 2}, "deploy": map[string]any{"workload": "stateful"}})
	admin.must(204, "PATCH", path, map[string]any{"instances": map[string]any{"min": 2, "max": 2}})
	admin.must(204, "PATCH", path, map[string]any{"volume": map[string]any{"sizeGi": 3}})
	admin.must(400, "PATCH", path, map[string]any{"bogus": true})
	_, spec := e.appState(a.ID)
	if spec.Volume == nil || spec.Volume.SizeGi != 3 || spec.Volume.MountPath != "/data" || spec.Instances.Min != 2 ||
		spec.Variables["A"] != "1" || len(spec.ConfigFiles) != 1 || spec.Image != "postgres:17" {
		t.Fatalf("spec: %+v", spec)
	}
	if !hasEvent(admin.audit("&action=app.update"), "app.update", "success") {
		t.Fatal("not audited")
	}
}

// The deploy strategy's own settings can be changed a piece at a time, preview included.
func TestMCPBlueGreenSettings(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if _, err := e.app.Exec(context.Background(), `UPDATE clusters SET agent_version = '0.14.0'`); err != nil {
		t.Fatal(err)
	}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("write").access)
	app := func(deploy map[string]any) map[string]any {
		return map[string]any{"project": "Shop", "environment": "staging", "app": "web", "deploy": deploy}
	}

	// Blue/green settings on a rolling app would be dropped, so they're refused.
	if msg := callTool(t, s, "update_app_settings", app(map[string]any{"blueGreen": map[string]any{"autoPromote": true}}), true, nil); !strings.Contains(msg, "blueGreen strategy") {
		t.Fatalf("blue/green settings on a rolling app: %s", msg)
	}
	callTool(t, s, "update_app_settings", app(map[string]any{"rolling": map[string]any{"maxSurge": "1"}}), false, nil)
	if _, spec := e.appState(web.ID); spec.Deploy.Rolling.MaxSurge != "1" || spec.Deploy.Rolling.MaxUnavailable != render.DefaultUnavailable {
		t.Fatalf("rolling: %+v", spec.Deploy.Rolling)
	}

	// Moving onto blue/green keeps the previous version a while, as the web app does.
	callTool(t, s, "update_app_settings", app(map[string]any{"strategy": "blueGreen"}), false, nil)
	if _, spec := e.appState(web.ID); !spec.Deploy.IsBlueGreen() || spec.Deploy.BlueGreen.ScaleDownDelaySeconds != render.DefaultBlueGreenDelay {
		t.Fatalf("blue/green: %+v", spec.Deploy)
	}
	callTool(t, s, "update_app_settings", app(map[string]any{"blueGreen": map[string]any{"autoPromote": true, "scaleDownDelaySeconds": 600}}), false, nil)

	// The preview alone keeps the rest.
	callTool(t, s, "update_app_settings", app(map[string]any{"blueGreen": map[string]any{"preview": map[string]any{"mode": "header"}}}), false, nil)
	_, spec := e.appState(web.ID)
	bg := spec.Deploy.BlueGreen
	if !bg.AutoPromote || bg.ScaleDownDelaySeconds != 600 || bg.Preview.Mode != render.PreviewHeader ||
		bg.Preview.HeaderName != render.DefaultPreviewHeader || bg.Preview.HeaderValue != render.DefaultPreviewValue {
		t.Fatalf("header preview: %+v", bg)
	}
	callTool(t, s, "update_app_settings", app(map[string]any{"blueGreen": map[string]any{"preview": map[string]any{"mode": "subdomain", "suffix": "next"}}}), false, nil)
	_, spec = e.appState(web.ID)
	if p := spec.Deploy.BlueGreen.Preview; p.Mode != render.PreviewSubdomain || p.Suffix != "next" || p.HeaderName != "" || !spec.Deploy.BlueGreen.AutoPromote {
		t.Fatalf("subdomain preview: %+v", spec.Deploy.BlueGreen)
	}
	if msg := callTool(t, s, "update_app_settings", app(map[string]any{"blueGreen": map[string]any{"preview": map[string]any{"mode": "subdomain", "suffix": "Not OK"}}}), true, nil); !strings.Contains(msg, "suffix") {
		t.Fatalf("bad suffix: %s", msg)
	}

	var got mcpsrv.AppOut
	callTool(t, s, "get_app", map[string]any{"project": "Shop", "environment": "staging", "app": "web"}, false, &got)
	if raw, _ := json.Marshal(got.Settings["deploy"]); !strings.Contains(string(raw), `"suffix":"next"`) {
		t.Fatalf("get_app: %v", got.Settings["deploy"])
	}
}

// A blue/green deploy that waits is previewed and promoted through MCP, after the person
// confirms the plan.
func TestMCPPromote(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Instances: render.Instances{Min: 2, Max: 2},
		Routes: []render.Route{{Host: "web.apps.test", Path: "/"}},
		Deploy: render.DeploySpec{Strategy: render.StrategyBlueGreen, BlueGreen: render.BlueGreenSpec{
			ScaleDownDelaySeconds: 300, Preview: render.PreviewSpec{Mode: render.PreviewSubdomain}}}})
	h := &rolloutHarness{t: t, e: e, admin: admin, agent: agent, c: c, app: app, appPath: c.envPath() + "/apps/" + app.ID.String()}
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	h.nextBundle()
	h.report("blue", 1, true)

	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("write").access)
	args := func(extra map[string]any) map[string]any {
		out := map[string]any{"project": "Shop", "environment": "staging", "app": "web"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	if msg := callTool(t, s, "promote", args(nil), true, nil); !strings.Contains(msg, "no new version") {
		t.Fatalf("nothing waiting: %s", msg)
	}

	// Deploying through MCP says the new version will wait.
	h.setSpec(func(s *render.AppSpec) { s.Image = "nginx:2" })
	plan := planOf(t, s, "deploy", args(nil))
	done := planOf(t, s, "deploy", args(map[string]any{"confirmation": plan.Confirmation}))
	if done.Status != "deploying" || !strings.Contains(done.Next, "promote") {
		t.Fatalf("deploy: %+v", done)
	}
	h.nextBundle()
	var got mcpsrv.AppOut
	callTool(t, s, "get_app", args(nil), false, &got)
	if ro := got.Rollout; ro == nil || ro.State != "starting" || ro.LiveRevision != 1 || ro.NewRevision == nil || *ro.NewRevision != 2 {
		t.Fatalf("starting: %+v", got.Rollout)
	}
	if msg := callTool(t, s, "promote", args(nil), true, nil); !strings.Contains(msg, "isn't ready yet") {
		t.Fatalf("promote before ready: %s", msg)
	}

	h.report("green", 2, true)
	h.waitFor(phaseReady)
	var status mcpsrv.DeployStatusOut
	callTool(t, s, "get_deploy_status", args(nil), false, &status)
	if ro := status.Rollout; ro == nil || ro.State != "waiting" || !slices.Equal(ro.Preview, []string{"https://web-preview.apps.test"}) {
		t.Fatalf("waiting: %+v", status.Rollout)
	}

	// The first call only plans; a wrong code promotes nothing.
	var p mcpsrv.PromoteOut
	callTool(t, s, "promote", args(nil), false, &p)
	if p.Status != "needs_confirmation" || p.Confirmation == "" || len(p.Plan) != 2 ||
		!strings.Contains(p.Plan[0], "revision 1 to revision 2") || !strings.Contains(p.Plan[1], "5 minutes") {
		t.Fatalf("plan: %+v", p)
	}
	var stale mcpsrv.PromoteOut
	callTool(t, s, "promote", args(map[string]any{"confirmation": "0000000000"}), false, &stale)
	if stale.Status != "plan_changed" || h.view().Rollout.Phase != phaseReady {
		t.Fatalf("wrong code: %+v", stale)
	}
	// The API refuses to promote another revision than the one the caller confirmed.
	if r := admin.do("POST", h.appPath+"/rollout/promote", map[string]any{"revision": 1}); r.Status != 409 || r.Code() != "plan_changed" {
		t.Fatalf("stale revision: %d %s", r.Status, r.Body)
	}

	callTool(t, s, "promote", args(map[string]any{"confirmation": p.Confirmation}), false, &p)
	if p.Status != "promoted" {
		t.Fatalf("promote: %+v", p)
	}
	objs := h.nextBundle()
	if !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"green"`) {
		t.Fatal("traffic didn't move")
	}
	if v := h.view(); v.Rollout.Phase != phasePromoted || v.Rollout.LiveRevision != 2 {
		t.Fatalf("after promotion: %+v", v.Rollout)
	}
	if !hasEvent(admin.audit("&action=app.rollout_promote"), "app.rollout_promote", "success") {
		t.Fatal("not audited")
	}
}

func TestMCPDebugTools(t *testing.T) {
	st := newTestStore(t)
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	admin.must(202, "POST", c.envPath()+"/apps/"+web.ID.String()+"/deploy", map[string]any{})
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())
	e.connectAgent(c).serveQueries(st)
	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("read").access)
	at := time.Now().Add(-5 * time.Minute)
	id := web.ID.String()
	st.insert("otel_metrics_histogram",
		histogramRow(id, at, 1, "500", 10, []int{7, 2, 1}),
		histogramRow(id, at, 1, "200", 30, []int{30, 0, 0}))
	st.insert("otel_logs",
		logRow(id, at, "error", "BOOM: connection to db refused"),
		logRow(id, at.Add(time.Second), "info", "started"))
	trace := strings.Repeat("c", 32)
	st.insert("otel_traces",
		map[string]any{"TraceId": trace, "SpanId": "s1", "ParentSpanId": "", "SpanName": "GET /orders/*", "SpanKind": "Server", "ServiceName": id,
			"Timestamp": at.UTC().Format("2006-01-02 15:04:05.000000000"), "Duration": 900 * 1_000_000, "StatusCode": "Error",
			"ResourceAttributes": map[string]string{"k8s.pod.name": "web-abc"},
			"SpanAttributes":     map[string]string{"http.request.method": "GET", "http.route": "/orders/*", "http.response.status_code": "503"}},
		map[string]any{"TraceId": trace, "SpanId": "s2", "ParentSpanId": "s1", "SpanName": "SELECT orders", "SpanKind": "Client", "ServiceName": id,
			"Timestamp": at.Add(10 * time.Millisecond).UTC().Format("2006-01-02 15:04:05.000000000"), "Duration": 700 * 1_000_000, "StatusCode": "Unset",
			"ResourceAttributes": map[string]string{"k8s.pod.name": "web-abc"}, "SpanAttributes": map[string]string{}})
	var alertID string
	err := e.app.QueryRow(context.Background(), `INSERT INTO alerts (project_id, environment_id, app_id, kind, threshold, window_minutes, value, peak)
		VALUES ($1, $2, $3, 'errors', 5, 5, 25, 30) RETURNING id`, c.Project.ID, c.Env.ID, web.ID).Scan(&alertID)
	if err != nil {
		t.Fatal(err)
	}
	app := map[string]any{"project": "Shop", "environment": "staging", "app": "web"}

	var status mcpsrv.AppStatusOut
	callTool(t, s, "get_app_status", app, false, &status)
	if status.LastDeploy == nil || len(status.OpenAlerts) != 1 || !strings.Contains(status.OpenAlerts[0].What, "25.0%") ||
		len(status.RecentErrors) != 1 || !strings.Contains(status.RecentErrors[0].Text, "BOOM") {
		t.Fatalf("status: %+v", status)
	}

	var logs mcpsrv.LogsOut
	callTool(t, s, "get_logs", app, false, &logs)
	if logs.Source != "stored" || len(logs.Lines) != 2 || logs.Lines[0].Level != "error" || logs.Lines[1].Text != "started" {
		t.Fatalf("logs: %+v", logs)
	}
	callTool(t, s, "search_logs", map[string]any{"project": "Shop", "environment": "staging", "text": "refused"}, false, &logs)
	if len(logs.Lines) != 1 || logs.Lines[0].App != "web" {
		t.Fatalf("search: %+v", logs)
	}

	var metrics mcpsrv.MetricsOut
	callTool(t, s, "get_metrics", map[string]any{"project": "Shop", "environment": "staging", "by": "status"}, false, &metrics)
	if metrics.Total == nil || metrics.Total.Requests != 40 || metrics.Total.Errors != 10 || metrics.Total.ErrorPercent != 25 || len(metrics.Groups) != 2 || metrics.Worst == "" {
		t.Fatalf("metrics: %+v", metrics)
	}

	var traces mcpsrv.TracesOut
	callTool(t, s, "list_traces", map[string]any{"project": "Shop", "environment": "staging", "errorsOnly": true}, false, &traces)
	if len(traces.Traces) != 1 || traces.Traces[0].Request != "GET /orders/*" || traces.Traces[0].App != "web" {
		t.Fatalf("traces: %+v", traces)
	}
	var tr mcpsrv.TraceOut
	callTool(t, s, "get_trace", map[string]any{"project": "Shop", "environment": "staging", "traceId": trace}, false, &tr)
	if len(tr.Spans) != 2 || tr.Spans[1].Depth != 1 || tr.Spans[1].StartMs != 10 {
		t.Fatalf("trace: %+v", tr)
	}

	var alerts mcpsrv.AlertsOut
	callTool(t, s, "list_alerts", map[string]any{"project": "Shop", "environment": "staging"}, false, &alerts)
	if len(alerts.Alerts) != 1 || !alerts.Alerts[0].Open || alerts.Alerts[0].App != "web" {
		t.Fatalf("alerts: %+v", alerts)
	}
	// Acknowledging changes something: a read-only connection can't.
	ws := e.mcpSession(dev.mcpConnect("write").access)
	callTool(t, ws, "acknowledge_alert", map[string]any{"project": "Shop", "environment": "staging", "alertId": alertID}, false, nil)
	callTool(t, s, "list_alerts", map[string]any{"project": "Shop", "environment": "staging"}, false, &alerts)
	if !alerts.Alerts[0].Acknowledged {
		t.Fatalf("not acknowledged: %+v", alerts)
	}

	// Live logs: the stand-in agent never streams, so the tail ends empty after its wait.
	callTool(t, s, "get_logs", map[string]any{"project": "Shop", "environment": "staging", "app": "web", "source": "live"}, false, &logs)
	if logs.Source != "live" || len(logs.Lines) != 0 || logs.Note == "" {
		t.Fatalf("live logs: %+v", logs)
	}
}

func TestMCPNetworkRules(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1.27", Port: 8080})
	api := e.createApp(admin, c, "api", render.AppSpec{Image: "nginx:1.27", Port: 9000})
	admin.must(201, "POST", "/network-destinations", destinationRequest{Name: "payments", Description: "Payment provider", CIDRs: []string{"203.0.113.0/24"}})
	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("write").access)
	at := func(extra map[string]any) map[string]any {
		out := map[string]any{"project": "Shop", "environment": "staging"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	spec := func(id uuid.UUID) render.NetworkSpec {
		_, sp := e.appState(id)
		return sp.Network
	}

	callTool(t, s, "connect_apps", at(map[string]any{"from": "web", "to": "api", "ports": []string{"9000"}}), false, nil)
	callTool(t, s, "connect_apps", at(map[string]any{"from": "web", "to": "api", "ports": []string{"9001/TCP"}}), false, nil) // Widens the same rule
	w, a := spec(web.ID), spec(api.ID)
	if len(w.Egress) != 1 || w.Egress[0].Peers[0].App != "api" || len(w.Egress[0].Peers[0].Ports) != 2 {
		t.Fatalf("web egress: %+v", w)
	}
	if len(a.Ingress) != 1 || a.Ingress[0].Peers[0].App != "web" || a.Ingress[0].Peers[0].Kind != render.PeerWorkload {
		t.Fatalf("api ingress: %+v", a)
	}

	callTool(t, s, "allow_destination", at(map[string]any{"app": "web", "destination": "Payments", "ports": []string{"443"}}), false, nil)
	var rules mcpsrv.NetworkOut
	callTool(t, s, "get_network_rules", at(map[string]any{"app": "web"}), false, &rules)
	if len(rules.Rules) != 2 || len(rules.Destinations) != 1 ||
		!slices.ContainsFunc(rules.Rules, func(r mcpsrv.RuleOut) bool { return r.Peer == "destination payments" && r.Ports == "443/TCP" }) {
		t.Fatalf("rules: %+v", rules)
	}
	if msg := callTool(t, s, "allow_destination", at(map[string]any{"app": "web", "destination": "nowhere"}), true, nil); !strings.Contains(msg, "These exist: payments") {
		t.Fatalf("unknown destination: %s", msg)
	}
	if msg := callTool(t, s, "connect_apps", at(map[string]any{"from": "web", "to": "web"}), true, nil); !strings.Contains(msg, "itself") {
		t.Fatalf("self: %s", msg)
	}

	callTool(t, s, "remove_destination", at(map[string]any{"app": "web", "destination": "payments"}), false, nil)
	callTool(t, s, "disconnect_apps", at(map[string]any{"from": "web", "to": "api"}), false, nil)
	w, a = spec(web.ID), spec(api.ID)
	if len(w.Egress) != 0 || len(a.Ingress) != 0 {
		t.Fatalf("after removing: web %+v, api %+v", w, a)
	}
	// Saved, not deployed: the changes list shows them.
	var pending mcpsrv.PendingOut
	callTool(t, s, "list_pending_changes", at(nil), false, &pending)
	if len(pending.Apps) != 2 {
		t.Fatalf("pending: %+v", pending)
	}
}

func TestMCPTemplatesAndRoutes(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	var tv templateView
	admin.must(201, "POST", "/templates", templateInfoRequest{Name: "Queue", Description: "RabbitMQ and a worker"}).json(t, &tv)
	admin.must(200, "PUT", "/templates/"+tv.ID.String()+"/draft", map[string]any{"doc": queueDoc()})
	admin.must(201, "POST", "/templates/"+tv.ID.String()+"/publish", map[string]string{"notes": ""})
	s := e.mcpSession(admin.mcpConnect("write").access)
	at := func(extra map[string]any) map[string]any {
		out := map[string]any{"project": "Shop", "environment": "staging"}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	var list mcpsrv.TemplatesOut
	callTool(t, s, "list_templates", nil, false, &list)
	if len(list.Templates) != 1 || list.Templates[0].Name != "Queue" {
		t.Fatalf("templates: %+v", list)
	}
	var detail mcpsrv.TemplateDetailOut
	callTool(t, s, "get_template", map[string]any{"template": "queue"}, false, &detail)
	q := detail.Services[0]
	if q.Key != "q" || !q.TagInput || len(q.Inputs) != 1 || q.Inputs[0].Name != "RABBITMQ_DEFAULT_USER" || !slices.Equal(q.Generated, []string{"RABBITMQ_DEFAULT_PASS"}) {
		t.Fatalf("template: %+v", detail)
	}

	// Missing inputs and taken names come back readable, and nothing is created.
	if msg := callTool(t, s, "deploy_template", at(map[string]any{"template": "Queue"}), true, nil); !strings.Contains(msg, "service q needs RABBITMQ_DEFAULT_USER") {
		t.Fatalf("missing: %s", msg)
	}
	e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	services := []map[string]any{{"key": "q", "name": "broker", "tag": "4.1-management", "variables": map[string]string{"RABBITMQ_DEFAULT_USER": "admin"}}}
	if msg := callTool(t, s, "deploy_template", at(map[string]any{"template": "Queue", "services": services}), true, nil); !strings.Contains(msg, "service w: an app with that name already exists") {
		t.Fatalf("taken: %s", msg)
	}
	services = append(services, map[string]any{"key": "w", "name": "consumer"})
	var deployed mcpsrv.TemplateDeployedOut
	callTool(t, s, "deploy_template", at(map[string]any{"template": "Queue", "services": services}), false, &deployed)
	slices.Sort(deployed.Created)
	if !slices.Equal(deployed.Created, []string{"broker", "consumer"}) {
		t.Fatalf("deployed: %+v", deployed)
	}

	// External endpoints replace the list; a host off the environment's domains is refused.
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 80})
	callTool(t, s, "set_routes", at(map[string]any{"app": "web", "routes": []map[string]any{{"host": "Shop.apps.test"}, {"host": "shop.apps.test", "path": "/api", "stripPrefix": true}}}), false, nil)
	_, sp := e.appState(web.ID)
	if len(sp.Routes) != 2 || sp.Routes[0].Host != "shop.apps.test" || sp.Routes[0].Path != "/" || !sp.Routes[1].StripPrefix {
		t.Fatalf("routes: %+v", sp.Routes)
	}
	callTool(t, s, "set_routes", at(map[string]any{"app": "web", "routes": []map[string]any{{"host": "evil.example.com"}}}), true, nil)
}

func TestMCPCreatesTemplates(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if _, err := e.app.Exec(context.Background(), `UPDATE clusters SET agent_version = '0.14.0'`); err != nil {
		t.Fatal(err)
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	platform, platformID := e.addUser("platform@test.local", "Platform")
	e.joinDevelopers(platformID) // To work on Shop's apps; the role gives template:create

	// Two apps that talk to each other, one with a secret and a volume.
	ps := e.mcpSession(platform.mcpConnect("write").access)
	callTool(t, ps, "create_app", map[string]any{"project": "Shop", "environment": "staging", "name": "db", "image": "postgres:17", "port": 5432,
		"variables": map[string]string{"POSTGRES_USER": "shop"}}, false, nil)
	callTool(t, ps, "set_variables", map[string]any{"project": "Shop", "environment": "staging", "app": "db",
		"set": []map[string]any{{"name": "POSTGRES_PASSWORD", "value": "hunter2", "secret": true}}}, false, nil)
	callTool(t, ps, "set_volume", map[string]any{"project": "Shop", "environment": "staging", "app": "db", "mountPath": "/var/lib/postgresql/data", "sizeGi": 5}, false, nil)
	callTool(t, ps, "create_app", map[string]any{"project": "Shop", "environment": "staging", "name": "api", "image": "nginx:1.27", "port": 8080,
		"variables": map[string]string{"DB_USER": "${{ db.POSTGRES_USER }}"}}, false, nil)
	callTool(t, ps, "connect_apps", map[string]any{"project": "Shop", "environment": "staging", "from": "api", "to": "db", "ports": []string{"5432"}}, false, nil)

	args := map[string]any{"name": "Shop stack", "category": "Stacks", "fromApps": map[string]any{"project": "Shop", "environment": "staging", "apps": []string{"db", "api"}},
		"connections": []map[string]any{{"from": "api", "to": "cache", "ports": []string{"6379"}}},
		"services": []map[string]any{{"name": "cache", "image": "redis:7.4", "port": 6379, "tagInput": true},
			{"name": "worker", "image": "busybox:1.37", "port": 0, "connectsTo": []map[string]any{{"to": "cache", "ports": []string{"6379"}}}}},
	}
	// A developer can't create templates.
	ds := e.mcpSession(dev.mcpConnect("write").access)
	if msg := callTool(t, ds, "create_template", args, true, nil); !strings.Contains(msg, "template:create") {
		t.Fatalf("developer: %s", msg)
	}
	var draft mcpsrv.TemplateDraftOut
	callTool(t, ps, "create_template", args, false, &draft)
	if len(draft.Services) != 4 || len(draft.Problems) != 0 {
		t.Fatalf("draft: %+v", draft)
	}
	// The draft copies settings and connections, and never a secret's value.
	var tid uuid.UUID
	var raw []byte
	if err := e.app.QueryRow(context.Background(), `SELECT id, draft FROM templates WHERE name = 'Shop stack'`).Scan(&tid, &raw); err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	if strings.Contains(doc, "hunter2") || !strings.Contains(doc, "${{ secret(32) }}") || !strings.Contains(doc, "/var/lib/postgresql/data") ||
		!strings.Contains(doc, `"app": "db"`) || strings.Contains(doc, "data-") || !strings.Contains(doc, "${{ db.POSTGRES_USER }}") {
		t.Fatalf("draft doc: %s", doc)
	}
	// Only its managers can change it.
	if msg := callTool(t, ds, "save_template_draft", map[string]any{"template": "Shop stack", "services": args["services"]}, true, nil); !strings.Contains(msg, "no template you manage") {
		t.Fatalf("not a manager: %s", msg)
	}
	var detail mcpsrv.TemplateDetailOut
	admin.must(201, "POST", "/templates/"+tid.String()+"/publish", map[string]string{"notes": "draft check"}) // So get_template, which reads published versions, sees it
	callTool(t, ps, "get_template", map[string]any{"template": "Shop stack"}, false, &detail)
	calls := map[string][]string{}
	for _, svc := range detail.Services {
		calls[svc.Name] = svc.Calls
	}
	if !slices.Equal(calls["worker"], []string{"cache on 6379/TCP"}) || !slices.Equal(calls["api"], []string{"db on 5432/TCP", "cache on 6379/TCP"}) {
		t.Fatalf("calls: %v", calls)
	}
	var pub mcpsrv.ActionOut
	callTool(t, ps, "publish_template", map[string]any{"template": "Shop stack", "notes": "First version"}, false, &pub)
	if !strings.Contains(pub.Status, "version 2") {
		t.Fatalf("publish: %+v", pub)
	}

	// Published, it deploys into another environment.
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "qa", ClusterID: c.ID})
	var deployed mcpsrv.TemplateDeployedOut
	callTool(t, ps, "deploy_template", map[string]any{"project": "Shop", "environment": "qa", "template": "Shop stack",
		"services": []map[string]any{{"key": "cache", "tag": "7.4"}}}, false, &deployed)
	slices.Sort(deployed.Created)
	if !slices.Equal(deployed.Created, []string{"api", "cache", "db", "worker"}) {
		t.Fatalf("deploy: %+v", deployed)
	}
}

func TestMCPAdminRevokeAndRateLimits(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	dev, devID := e.addUser("dev@test.local", "Developer")
	tok := dev.mcpConnect("read")

	// Admins see someone's connections and can end one; nobody else can.
	var list struct {
		Grants []grantView `json:"grants"`
	}
	admin.must(200, "GET", "/users/"+devID.String()+"/oauth-grants", nil).json(t, &list)
	if len(list.Grants) != 1 || list.Grants[0].ClientName != "Claude Code" {
		t.Fatalf("grants: %+v", list)
	}
	dev.must(403, "GET", "/users/"+devID.String()+"/oauth-grants", nil)
	adminID := uuid.Nil
	_ = e.app.QueryRow(context.Background(), `SELECT id FROM users WHERE email = $1`, adminEmail).Scan(&adminID)
	admin.must(404, "DELETE", "/users/"+adminID.String()+"/oauth-grants/"+list.Grants[0].ID.String(), nil) // Not that user's
	admin.must(204, "DELETE", "/users/"+devID.String()+"/oauth-grants/"+list.Grants[0].ID.String(), nil)
	if e.mcpStatus(tok.access) != 401 {
		t.Fatal("revoked by an admin but still works")
	}
	if !hasEvent(admin.audit("&action=oauth.revoke"), "oauth.revoke", "success") {
		t.Fatal("admin revoke not audited")
	}

	// Registration is limited per address: 10 at once, then 429. mcpConnect used one.
	codes := map[int]int{}
	for range 12 {
		status, _ := e.registerClient("flood", testRedirect)
		codes[status]++
	}
	if codes[201] != 9 || codes[429] != 3 {
		t.Fatalf("register limit: %v", codes)
	}
}

// Projects and environments can be set up over MCP, by people their role and the project
// let do it.
func TestMCPCreatesProjectsAndEnvironments(t *testing.T) {
	e := newMCPEnv(t)
	admin, _ := e.signInAdmin()
	e.setupCluster(admin) // A cluster called dev, running every environment but prod
	dev, _ := e.addUser("dev@test.local", "Developer")
	s := e.mcpSession(dev.mcpConnect("write").access)

	if msg := callTool(t, s, "create_project", map[string]any{"name": "Billing", "team": "Nobody"}, true, nil); !strings.Contains(msg, "These exist: Developers") {
		t.Fatalf("unknown team: %s", msg)
	}
	var p mcpsrv.CreateProjectOut
	callTool(t, s, "create_project", map[string]any{"name": "Billing", "team": "developers"}, false, &p)
	if p.Project != "Billing" || p.Team != "Developers" {
		t.Fatalf("project: %+v", p)
	}

	var cl mcpsrv.ClustersOut
	callTool(t, s, "list_clusters", map[string]any{"project": "Billing"}, false, &cl)
	if len(cl.Clusters) != 1 || cl.Clusters[0].Name != "dev" || !slices.Equal(cl.Clusters[0].Environments, []string{"*"}) {
		t.Fatalf("clusters: %+v", cl)
	}

	// With one cluster that fits, the cluster can be left out.
	var created mcpsrv.CreateEnvironmentOut
	callTool(t, s, "create_environment", map[string]any{"project": "Billing", "name": "dev"}, false, &created)
	if created.Environment.Name != "dev" || created.Environment.Cluster != "dev" || len(created.CopiedApps) != 0 {
		t.Fatalf("environment: %+v", created)
	}
	if msg := callTool(t, s, "create_environment", map[string]any{"project": "Billing", "name": "prod"}, true, nil); !strings.Contains(msg, "no cluster runs prod") {
		t.Fatalf("prod without a cluster for it: %s", msg)
	}
	if msg := callTool(t, s, "create_environment", map[string]any{"project": "Billing", "name": "qa", "cluster": "edge"}, true, nil); !strings.Contains(msg, "These exist: dev") {
		t.Fatalf("unknown cluster: %s", msg)
	}

	// A copy brings the apps along, saved and not deployed.
	callTool(t, s, "create_app", map[string]any{"project": "Billing", "environment": "dev", "name": "web", "image": "nginx:1.27"}, false, nil)
	callTool(t, s, "create_environment", map[string]any{"project": "Billing", "name": "staging", "copyFrom": "dev"}, false, &created)
	if created.Environment.Name != "staging" || !slices.Equal(created.CopiedApps, []string{"web"}) {
		t.Fatalf("copy: %+v", created)
	}
	var apps mcpsrv.AppsOut
	callTool(t, s, "list_apps", map[string]any{"project": "Billing", "environment": "staging"}, false, &apps)
	if len(apps.Apps) != 1 || apps.Apps[0].State != "not deployed" {
		t.Fatalf("copied apps: %+v", apps)
	}

	// Both are recorded as coming from the client.
	var n int
	if err := e.app.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE action IN ('project.create', 'environment.create')
		AND user_agent LIKE 'mcp/Claude Code%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("audited via MCP: %d", n)
	}

	// A read-only connection can see clusters but can't create anything.
	r := e.mcpSession(dev.mcpConnect("read").access)
	callTool(t, r, "list_clusters", map[string]any{"project": "Billing"}, false, nil)
	if _, err := r.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_project", Arguments: map[string]any{"name": "Nope"}}); err == nil {
		t.Fatal("a read-only connection created a project")
	}
}
