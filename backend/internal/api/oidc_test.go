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

	"crypto"

	"aduana/backend/internal/config"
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

func TestOIDCSignInMapsGroups(t *testing.T) {
	idp := newIdP(t)
	e := newEnv(t, withIdP(idp))
	admin, _ := e.signInAdmin()
	dev := e.groupID("Developer")
	admin.must(201, "POST", "/oidc-mappings", mappingRequest{"engineers", dev})

	c := e.client()
	loc := idp.signIn(c, map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada", "groups": []string{"engineers", "unmapped"}})
	if loc != "http://aduana.test/" {
		t.Fatalf("redirected to %s", loc)
	}
	c.refresh()
	c.must(200, "GET", "/projects", nil) // Developer holds project:read
	if r := c.do("GET", "/audit", nil); r.Status != 403 {
		t.Fatalf("mapped developer read audit: %d", r.Status)
	}

	// Leaving the IdP group takes effect at next sign-in, but a manual grant stays.
	var userID string
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM users WHERE email = 'ada@corp.test'").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	platform := e.groupID("Platform")
	admin.must(204, "POST", "/groups/"+platform.String()+"/members", map[string]string{"userId": userID})
	c2 := e.client()
	idp.signIn(c2, map[string]any{"sub": "u1", "email": "ada@corp.test", "name": "Ada Lovelace", "groups": []string{}})
	var members int
	if err := e.app.QueryRow(context.Background(), `SELECT count(*) FROM group_members WHERE user_id = $1 AND group_id = $2`, userID, dev).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 0 {
		t.Fatal("stale OIDC membership survived")
	}
	if err := e.app.QueryRow(context.Background(), `SELECT count(*) FROM group_members WHERE user_id = $1 AND group_id = $2`, userID, platform).Scan(&members); err != nil {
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
	admin.must(204, "PATCH", "/users/"+id, updateUserRequest{ptr(true)})
	c := e.client()
	if loc := idp.signIn(c, claims); !strings.Contains(loc, "account_disabled") {
		t.Fatalf("disabled user redirected to %s", loc)
	}
}
