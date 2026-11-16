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
		c.OIDC = config.OIDC{Issuer: f.srv.URL, ClientID: "aduana", ClientSecret: "s", GroupsClaim: "groups", Label: "SSO"}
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
	admin.must(201, "POST", "/oidc-mappings/roles", roleMappingRequest{"sre", "platform"})
	if r := admin.do("POST", "/oidc-mappings/roles", roleMappingRequest{"devs", "user"}); r.Status != 400 {
		t.Fatalf("mapped the user role: %d", r.Status)
	}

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
	c2 := e.client()
	idp.signIn(c2, map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada Lovelace", "groups": []string{}})
	var role string
	var members int
	if err := e.app.QueryRow(context.Background(), `SELECT role FROM users WHERE id = $1`, userID).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "user" {
		t.Fatalf("IdP role survived leaving the group: %s", role)
	}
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

	// A role set by hand is never changed by a sign-in.
	admin.must(204, "PATCH", "/users/"+userID.String(), updateUserRequest{Role: ptr("admin")})
	idp.signIn(e.client(), map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada", "groups": []string{"sre"}})
	if err := e.app.QueryRow(context.Background(), `SELECT role FROM users WHERE id = $1`, userID).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "admin" {
		t.Fatalf("sign-in changed a manual role to %s", role)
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

func TestOIDCCannotTakeOverLocalAdmin(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	e.signInAdmin()
	c := e.client()
	idp.signIn(c, map[string]any{"sub": "evil", "email": adminEmail, "name": "Evil", "groups": []string{}})
	c.refresh()
	if r := c.do("GET", "/users", nil); r.Status != 403 {
		t.Fatalf("OIDC user with the Admin's email gained access: %d", r.Status)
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
	claims := map[string]any{"sub": "u1", "email": "a@corp.test", "groups": []string{}}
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
