package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"crypto"

	"aduana/backend/internal/config"
	"aduana/backend/internal/store"
)

// fakeIdP is a minimal OIDC provider that checks PKCE and signs real RS256 ID tokens.
type fakeIdP struct {
	t       *testing.T
	srv     *httptest.Server
	key     *rsa.PrivateKey
	mu      sync.Mutex
	claims  map[string]any
	nonce   string
	chall   string
	badAud  bool
	badNonc bool
}

func newIdP(t *testing.T) *fakeIdP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{t: t, key: key}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/auth", "token_endpoint": f.srv.URL + "/token",
			"jwks_uri": f.srv.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		b64 := base64.RawURLEncoding.EncodeToString
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "kid": "k", "alg": "RS256", "use": "sig",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != f.chall {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": f.sign()})
	})
	return f
}

func (f *fakeIdP) sign() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	aud := "aduana"
	if f.badAud {
		aud = "someone-else"
	}
	nonce := f.nonce
	if f.badNonc {
		nonce = "forged"
	}
	claims := map[string]any{"iss": f.srv.URL, "aud": aud, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": nonce}
	for k, v := range f.claims {
		claims[k] = v
	}
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	head := enc(map[string]string{"alg": "RS256", "kid": "k", "typ": "JWT"}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(head))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return head + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func withIdP(f *fakeIdP) func(*config.Config) {
	return func(c *config.Config) {
		c.OIDC.Issuer, c.OIDC.ClientID, c.OIDC.ClientSecret = f.srv.URL, "aduana", "s"
	}
}

// signIn runs the browser's side of the flow and returns where it was sent.
func (f *fakeIdP) signIn(c *client, claims map[string]any) string {
	f.t.Helper()
	f.claims = claims
	req, _ := http.NewRequest("GET", c.e.http.URL+"/api/v1/auth/oidc/start", nil)
	res, err := c.http.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 302 {
		f.t.Fatalf("start: %d", res.StatusCode)
	}
	loc, _ := url.Parse(res.Header.Get("Location"))
	q := loc.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		f.t.Fatalf("PKCE missing: %s", loc)
	}
	f.nonce, f.chall = q.Get("nonce"), q.Get("code_challenge")
	return f.callback(c, q.Get("state"))
}

func (f *fakeIdP) callback(c *client, state string) string {
	f.t.Helper()
	cb := fmt.Sprintf("%s/api/v1/auth/oidc/callback?code=abc&state=%s", c.e.http.URL, url.QueryEscape(state))
	req, _ := http.NewRequest("GET", cb, nil)
	res, err := c.http.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	res.Body.Close()
	return res.Header.Get("Location")
}

// roleOf reads a user's role by email; "" is no role.
func (e *env) roleOf(email string) string {
	e.t.Helper()
	var role *string
	if err := e.app.QueryRow(context.Background(), "SELECT role FROM users WHERE email = $1", email).Scan(&role); err != nil {
		e.t.Fatal(err)
	}
	if role == nil {
		return ""
	}
	return *role
}

func TestOIDCSignInMapsRolesAndTeams(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	admin, _ := e.signInAdmin()
	var shop store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Shop"}).json(t, &shop)
	var team, ops store.Team
	admin.must(201, "POST", "/teams", createTeamRequest{Name: "Engineers", DefaultPermissions: []string{"app:read"}}).json(t, &team)
	admin.must(201, "POST", "/teams", createTeamRequest{Name: "Ops"}).json(t, &ops)
	admin.must(204, "POST", "/projects/"+shop.ID.String()+"/teams", projectTeamRequest{TeamID: team.ID})
	admin.must(201, "POST", "/oidc-mappings/teams", teamMappingRequest{"engineers", team.ID})

	// sre maps to platform in the environment (see testRoleGroups).
	c := e.client()
	loc := idp.signIn(c, map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada", "groups": []string{"engineers", "sre", "unmapped"}})
	if loc != "http://aduana.test/" {
		t.Fatalf("redirected to %s", loc)
	}
	c.refresh()
	var list struct{ Projects []store.Project }
	c.must(200, "GET", "/projects", nil).json(t, &list)
	if len(list.Projects) != 1 {
		t.Fatalf("mapped member sees %+v", list.Projects)
	}
	c.must(200, "GET", "/audit", nil) // Platform

	// The profile shows the IdP's groups and what each grants, and can't be edited.
	var prof struct {
		Email  string            `json:"email"`
		Role   map[string]string `json:"role"`
		Groups []profileGroup    `json:"groups"`
		Teams  []store.ProfileTeamsRow
	}
	c.must(200, "GET", "/auth/profile", nil).json(t, &prof)
	grants := map[string]profileGroup{}
	for _, g := range prof.Groups {
		grants[g.Name] = g
	}
	if prof.Email != "ada@corp.test" || prof.Role["label"] != "Platform" || len(prof.Groups) != 3 ||
		len(grants["sre"].Roles) != 1 || len(grants["engineers"].Teams) != 1 || len(grants["unmapped"].Roles) != 0 ||
		len(prof.Teams) != 1 || prof.Teams[0].Source != "oidc" {
		t.Fatalf("profile: %+v", prof)
	}
	for _, m := range []string{"PUT", "PATCH", "POST"} {
		if r := c.do(m, "/auth/profile", map[string]any{"displayName": "x"}); r.Status != 405 && r.Status != 404 {
			t.Fatalf("%s /auth/profile: %d", m, r.Status)
		}
	}
	var userID uuid.UUID
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM users WHERE email = 'ada@corp.test'").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	var perms int
	if err := e.app.QueryRow(context.Background(), `SELECT count(*) FROM team_member_permissions WHERE user_id = $1 AND team_id = $2`, userID, team.ID).Scan(&perms); err != nil {
		t.Fatal(err)
	}
	if perms != 1 {
		t.Fatalf("mapped member got %d permissions, want the team's defaults", perms)
	}

	// Leaving the IdP groups takes effect at next sign-in, but a manual membership stays.
	admin.must(204, "POST", "/teams/"+ops.ID.String()+"/members", memberRequest{UserID: userID})
	idp.signIn(e.client(), map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada Lovelace", "groups": []string{"everyone"}})
	if role := e.roleOf("ada@corp.test"); role != "user" {
		t.Fatalf("IdP role survived leaving the group: %s", role)
	}
	var members int
	if err := e.app.QueryRow(context.Background(), `SELECT count(*) FROM team_members WHERE user_id = $1 AND team_id = $2`, userID, team.ID).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 0 {
		t.Fatal("stale OIDC membership survived")
	}
	if err := e.app.QueryRow(context.Background(), `SELECT count(*) FROM team_members WHERE user_id = $1 AND team_id = $2`, userID, ops.ID).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 1 {
		t.Fatal("sign-in removed a manual membership")
	}

	logins := admin.audit("&action=auth.login&outcome=success")
	found := false
	for _, l := range logins {
		if strings.Contains(l.ActorLabel, "ada@corp.test") && strings.Contains(string(l.Changes), `"oidc"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("OIDC login missing from audit: %+v", logins)
	}
}

// Groups that map to no role keep someone out, and take away what they had.
func TestOIDCWithoutMappedGroupIsRefused(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	admin, _ := e.signInAdmin()

	c := e.client()
	if loc := idp.signIn(c, map[string]any{"sub": "u1", "email": "new@corp.test", "groups": []string{"unmapped"}}); !strings.Contains(loc, "error=no_role") {
		t.Fatalf("unmapped newcomer redirected to %s", loc)
	}
	if r := c.do("GET", "/auth/me", nil); r.Status != 401 {
		t.Fatal("unmapped newcomer got a session")
	}
	var n int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM users WHERE email = 'new@corp.test'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("an account was created for an unmapped newcomer")
	}

	// Someone who had a role loses it, and their open session, once the IdP drops them.
	claims := map[string]any{"sub": "u2", "email": "old@corp.test", "groups": []string{"admins"}}
	first := e.client()
	idp.signIn(first, claims)
	first.refresh()
	first.must(200, "GET", "/users", nil)
	claims["groups"] = []string{}
	if loc := idp.signIn(e.client(), claims); !strings.Contains(loc, "error=no_role") {
		t.Fatalf("dropped user redirected to %s", loc)
	}
	if role := e.roleOf("old@corp.test"); role != "" {
		t.Fatalf("dropped user kept role %s", role)
	}
	if r := first.do("GET", "/users", nil); r.Status != 401 {
		t.Fatalf("dropped user's session survived: %d", r.Status)
	}
	if !hasEvent(admin.audit("&action=auth.login"), "auth.login", "failed") {
		t.Fatal("refused sign-in was not audited")
	}
}

// With several mapped roles, sign-in picks the most powerful.
func TestOIDCPicksStrongestMappedRole(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp), func(c *config.Config) {
		c.OIDC.RoleGroups = map[string][]string{"admin": {"admins"}, "platform": {"sre"}, "viewer": {"viewers"}, "ghost": {"ghosts"}}
	})
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/roles", roleRequest{Label: "Viewer", Permissions: []string{"audit:read"}})
	idp.signIn(e.client(), map[string]any{"sub": "u1", "email": "ada@corp.test", "groups": []string{"viewers", "sre"}})
	if role := e.roleOf("ada@corp.test"); role != "platform" {
		t.Fatalf("got role %s, want platform", role)
	}
	idp.signIn(e.client(), map[string]any{"sub": "u1", "email": "ada@corp.test", "groups": []string{"viewers", "ghosts"}})
	if role := e.roleOf("ada@corp.test"); role != "viewer" {
		t.Fatalf("got role %s, want viewer (ghost doesn't exist)", role)
	}

	// The role page shows where each role's holders come from.
	var out struct{ Roles []roleView }
	admin.must(200, "GET", "/roles", nil).json(t, &out)
	for _, r := range out.Roles {
		if r.Name == "viewer" && (r.EnvVar != "ADUANA_ROLE_VIEWER_SG" || len(r.Groups) != 1 || r.Groups[0] != "viewers") {
			t.Fatalf("viewer shows %+v", r)
		}
	}

	// Deleting a role signs its holders out, with no role until a group maps again.
	c := e.client()
	idp.signIn(c, map[string]any{"sub": "u1", "email": "ada@corp.test", "groups": []string{"viewers"}})
	c.refresh()
	admin.must(204, "DELETE", "/roles/viewer", nil)
	if r := c.do("GET", "/auth/me", nil); r.Status != 401 {
		t.Fatalf("holder of a deleted role still signed in: %d", r.Status)
	}
	if role := e.roleOf("ada@corp.test"); role != "" {
		t.Fatalf("holder of a deleted role has %s", role)
	}
}

// An email match never links to an existing account, so an IdP user can't take one over.
func TestOIDCCannotTakeOverByEmail(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	e.signInAdmin()
	c := e.client()
	idp.signIn(c, map[string]any{"sub": "evil", "email": adminEmail, "name": "Evil", "groups": []string{"everyone"}})
	c.refresh()
	if r := c.do("GET", "/users", nil); r.Status != 403 {
		t.Fatalf("IdP user with the Admin's email gained access: %d", r.Status)
	}
}

func TestOIDCRejectsBadResponses(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	claims := map[string]any{"sub": "u1", "email": "a@corp.test", "groups": []string{}}
	expectRejected := func(name, reason, loc string, c *client) {
		t.Helper()
		if !strings.Contains(loc, "error="+reason) {
			t.Fatalf("%s: redirected to %s", name, loc)
		}
		if r := c.do("GET", "/auth/me", nil); r.Status != 401 {
			t.Fatalf("%s: a session was created", name)
		}
	}

	idp.badAud = true
	c := e.client()
	expectRejected("wrong audience", "invalid_token", idp.signIn(c, claims), c)
	idp.badAud = false

	idp.badNonc = true
	c = e.client()
	expectRejected("forged nonce", "invalid_nonce", idp.signIn(c, claims), c)
	idp.badNonc = false

	// A callback with no matching state cookie is a login CSRF attempt.
	c = e.client()
	expectRejected("no state cookie", "invalid_state", idp.callback(c, "made-up"), c)

	c = e.client()
	expectRejected("no email", "email_missing", idp.signIn(c, map[string]any{"sub": "u2"}), c)

	admin, _ := e.signInAdmin()
	if !hasEvent(admin.audit("&action=auth.login"), "auth.login", "failed") {
		t.Fatal("rejected OIDC sign-ins were not audited")
	}
}

func TestDisabledOIDCUserCannotSignIn(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	admin, _ := e.signInAdmin()
	claims := map[string]any{"sub": "u1", "email": "a@corp.test", "groups": []string{"everyone"}}
	idp.signIn(e.client(), claims)
	var id string
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM users WHERE email = 'a@corp.test'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "PATCH", "/users/"+id, updateUserRequest{Disabled: ptr(true)})
	c := e.client()
	if loc := idp.signIn(c, claims); !strings.Contains(loc, "account_disabled") {
		t.Fatalf("disabled user redirected to %s", loc)
	}
}

// Opened at an alternate address, sign-in returns there, with cookies that suit its
// scheme. Any other Host gets the public URL.
func TestOIDCSignInReturnsToTheAddressInUse(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp), func(c *config.Config) {
		c.PublicURL = "https://aduana.test"
		c.AlternateURLs = []string{"http://localhost:5173"}
	})
	c := e.client()
	get := func(path, host string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest("GET", e.http.URL+path, nil)
		req.Host = host
		res, err := c.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	secure := func(res *http.Response, name string) bool {
		for _, ck := range res.Cookies() {
			if ck.Name == name {
				return ck.Secure
			}
		}
		t.Fatalf("no %s cookie", name)
		return false
	}

	res := get("/api/v1/auth/oidc/start", "forged.example")
	loc, _ := url.Parse(res.Header.Get("Location"))
	if loc.Query().Get("redirect_uri") != "https://aduana.test/api/v1/auth/oidc/callback" || !secure(res, oidcCookie) {
		t.Fatalf("public URL: %s", loc)
	}

	res = get("/api/v1/auth/oidc/start", "localhost:5173")
	loc, _ = url.Parse(res.Header.Get("Location"))
	q := loc.Query()
	if q.Get("redirect_uri") != "http://localhost:5173/api/v1/auth/oidc/callback" || secure(res, oidcCookie) {
		t.Fatalf("alternate URL: %s", loc)
	}
	idp.claims = map[string]any{"sub": "u9", "email": "ann@corp.test", "name": "Ann", "groups": []string{"sre"}}
	idp.nonce, idp.chall = q.Get("nonce"), q.Get("code_challenge")
	res = get("/api/v1/auth/oidc/callback?code=abc&state="+url.QueryEscape(q.Get("state")), "localhost:5173")
	if res.Header.Get("Location") != "http://localhost:5173/" || secure(res, sessionCookie) {
		t.Fatalf("callback: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
}
