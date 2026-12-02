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
		if !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s is listed to a read-only connection but isn't read-only", tl.Name)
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
	params := map[string]string{"projectID": c.Project.ID.String(), "environmentID": c.Env.ID.String(), "appID": a.ID.String()}
	ctx := context.Background()

	for _, route := range []string{"DELETE " + appPath, "GET /auth/me", "POST /oauth/register", "GET /clusters"} {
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
