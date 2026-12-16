package gitprovider

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHubApp answers the GitHub App endpoints aduana calls, and checks each JWT
// against the App's public key.
type fakeGitHubApp struct {
	*httptest.Server
	key      *rsa.PrivateKey
	pem      []byte
	mu       sync.Mutex
	minted   []string // Bodies of token requests, "" for an unscoped token
	lookups  int      // Installation lookups
	installs map[string]int64
	searches []string // Search queries, as sent
}

func newFakeGitHubApp(t *testing.T) *fakeGitHubApp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGitHubApp{key: key, installs: map[string]int64{"acme": 7, "Solo": 8}}
	f.pem = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		app := strings.HasPrefix(r.URL.Path, "/app") || strings.HasSuffix(r.URL.Path, "/installation")
		if app && !f.validJWT(t, auth) || !app && !strings.HasPrefix(auth, "inst-") {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/app":
			fmt.Fprint(w, `{"name":"aduana-test"}`)
		case r.URL.Path == "/app/installations":
			fmt.Fprint(w, `[{"id":7,"account":{"login":"acme","type":"Organization"},"repository_selection":"all"},{"id":8,"account":{"login":"Solo","type":"User"},"repository_selection":"selected"},
				{"id":9,"account":{"login":"gone","type":"Organization"},"suspended_at":"2026-01-01T00:00:00Z"}]`)
		case strings.HasSuffix(r.URL.Path, "/installation"):
			f.lookups++
			owner := strings.Split(r.URL.Path, "/")[2]
			id, ok := f.installs[owner]
			if !ok {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d}`, id)
		case strings.HasPrefix(r.URL.Path, "/app/installations/") && r.Method == "POST":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw := ""
			if body != nil {
				b, _ := json.Marshal(body)
				raw = string(b)
			}
			f.minted = append(f.minted, raw)
			id := strings.Split(r.URL.Path, "/")[3]
			fmt.Fprintf(w, `{"token":"inst-%s-%d","expires_at":%q}`, id, len(f.minted), now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.URL.Path == "/installation/repositories":
			repo := map[string]string{"7": `{"full_name":"acme/web","name":"web","private":true,"default_branch":"main","owner":{"login":"acme"}}`,
				"8": `{"full_name":"Solo/dots","name":"dots","private":false,"default_branch":"trunk","pushed_at":"2026-12-05T00:00:00Z","owner":{"login":"Solo"}}`}[strings.Split(auth, "-")[1]]
			fmt.Fprintf(w, `{"total_count":1,"repositories":[%s]}`, repo)
		case r.URL.Path == "/search/repositories":
			q := r.URL.Query()
			f.searches = append(f.searches, q.Get("q")+" sort="+q.Get("sort")+" per_page="+q.Get("per_page"))
			items := []string{
				`{"full_name":"acme/api","name":"api","private":true,"default_branch":"main","pushed_at":"2026-12-10T00:00:00Z","owner":{"login":"acme"}}`,
				`{"full_name":"acme/web","name":"web","private":true,"default_branch":"main","pushed_at":"2026-12-01T00:00:00Z","owner":{"login":"acme"}}`,
			}
			if strings.Contains(q.Get("q"), "web in:name") {
				items = items[1:]
			}
			fmt.Fprintf(w, `{"total_count":%d,"items":[%s]}`, len(items), strings.Join(items, ","))
		case r.URL.Path == "/repos/acme/web":
			fmt.Fprintf(w, `{"default_branch":"main","clone_url":"https://github.com/acme/web.git","auth":%q}`, auth)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// validJWT checks the signature with the App's public key, and the claims GitHub needs.
func (f *fakeGitHubApp) validJWT(t *testing.T, token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&f.key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
		return false
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iat, Exp int64
		Iss      string
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Errorf("claims: %v", err)
		return false
	}
	n := now().Unix()
	if claims.Iss != "42" || claims.Iat > n || claims.Exp <= n || claims.Exp-claims.Iat > 600 {
		t.Errorf("claims: %+v at %d", claims, n)
		return false
	}
	return true
}

func (f *fakeGitHubApp) provider(t *testing.T) Provider {
	t.Helper()
	p, err := New("github", f.URL, Auth{AppID: 42, AppKey: f.pem}, false)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGitHubAppSignsInAndListsInstallations(t *testing.T) {
	f := newFakeGitHubApp(t)
	ctx := context.Background()
	p := f.provider(t)
	info, err := p.Check(ctx)
	if err != nil || info.Product != "GitHub App aduana-test" {
		t.Fatalf("check: %+v, %v", info, err)
	}
	owners, err := p.Owners(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []Owner{{"acme", "acme", "organization"}, {"Solo", "Solo", "user"}}
	if fmt.Sprint(owners) != fmt.Sprint(want) {
		t.Fatalf("owners: %v, want %v", owners, want)
	}

	// A key that isn't the App's is refused, and says so.
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	wrong := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(other)})
	bad, _ := New("github", f.URL, Auth{AppID: 42, AppKey: wrong}, false)
	if _, err := bad.Check(ctx); !errors.Is(err, ErrAppRejected) || !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestGitHubAppUsesAnInstallationTokenPerOwner(t *testing.T) {
	f := newFakeGitHubApp(t)
	ctx := context.Background()
	p := f.provider(t)
	for range 3 {
		info, err := p.Repo(ctx, "acme/web")
		if err != nil || info.DefaultBranch != "main" {
			t.Fatalf("repo: %+v, %v", info, err)
		}
	}
	// A new provider, as each poll makes, reuses the cached installation and token.
	if _, err := f.provider(t).Repo(ctx, "ACME/web"); err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	f.mu.Lock()
	if f.lookups != 1 || len(f.minted) != 1 || f.minted[0] != "" {
		t.Fatalf("lookups %d, minted %q", f.lookups, f.minted)
	}
	f.mu.Unlock()

	// Near its expiry, the token is replaced.
	defer func(old func() time.Time) { now = old }(now)
	later := time.Now().Add(56 * time.Minute)
	now = func() time.Time { return later }
	if _, err := p.Repo(ctx, "acme/web"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	if len(f.minted) != 2 {
		t.Fatalf("token not refreshed: %q", f.minted)
	}
	f.mu.Unlock()

	// An owner without the App gets a clear error, not "not found".
	_, err := p.Repo(ctx, "other/web")
	if !errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), "installed on other") {
		t.Fatalf("not installed: %v", err)
	}
}

func TestGitHubAppCloneTokenReadsOneRepo(t *testing.T) {
	f := newFakeGitHubApp(t)
	ctx := context.Background()
	p := f.provider(t)
	for range 2 {
		tok, err := p.CloneToken(ctx, "acme/web")
		if err != nil || !strings.HasPrefix(tok, "inst-7-") {
			t.Fatalf("clone token: %q, %v", tok, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Each build gets its own token, limited to the repo and to reading it.
	want := `{"permissions":{"contents":"read"},"repositories":["web"]}`
	if len(f.minted) != 2 || f.minted[0] != want || f.minted[1] != want {
		t.Fatalf("minted %q", f.minted)
	}
	if p.GitUsername() != "x-access-token" {
		t.Fatal(p.GitUsername())
	}
}

func TestParseAppKey(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(key)
	for name, raw := range map[string][]byte{
		"pkcs1": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
		"pkcs8": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}),
	} {
		if _, err := ParseAppKey(append([]byte("\n  "), raw...)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range []string{"", "ghp_abc", "-----BEGIN RSA PRIVATE KEY-----\nbm9wZQ==\n-----END RSA PRIVATE KEY-----\n"} {
		if _, err := ParseAppKey([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := New("bitbucket_dc", "https://bb.example.com", Auth{AppID: 1, AppKey: []byte("x")}, false); err == nil {
		t.Error("bitbucket accepted an App")
	}
	if _, err := New("github", "https://api.github.com", Auth{AppID: 1, AppKey: []byte("x")}, false); err == nil {
		t.Error("a bad key was accepted")
	}
}

func TestGitHubAppListsTheReposOfEachInstallation(t *testing.T) {
	f := newFakeGitHubApp(t)
	ctx := context.Background()
	p := f.provider(t)
	repos, err := p.Repos(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []RepoRef{{Path: "acme/web", Owner: "acme", Name: "web", Private: true, DefaultBranch: "main"}, {Path: "Solo/dots", Owner: "Solo", Name: "dots", DefaultBranch: "trunk", PushedAt: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)}}
	if fmt.Sprint(repos) != fmt.Sprint(want) {
		t.Fatalf("repos: %+v", repos)
	}
	// One owner's repos come from its installation alone.
	repos, err = p.Repos(ctx, "solo")
	if err != nil || len(repos) != 1 || repos[0].Path != "Solo/dots" {
		t.Fatalf("solo: %+v, %v", repos, err)
	}
}

func TestGitHubAppSearchesReposWithoutListingThemAll(t *testing.T) {
	f := newFakeGitHubApp(t)
	ctx := context.Background()
	p := f.provider(t).(RepoSearcher)
	paths := func(repos []RepoRef) string {
		out := []string{}
		for _, r := range repos {
			out = append(out, r.Path)
		}
		return strings.Join(out, " ")
	}

	// The most recently pushed, across installations: acme's through search, since it can
	// read all of acme's repos, and Solo's from the few it was given.
	repos, err := p.SearchRepos(ctx, RepoQuery{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(repos); got != "acme/api Solo/dots" {
		t.Fatalf("latest: %s", got)
	}
	if got := strings.Join(f.searches, "|"); got != "org:acme fork:true sort=updated per_page=2" {
		t.Fatalf("searches: %s", got)
	}

	// Text narrows both: GitHub's search for acme, and Solo's list here.
	repos, err = p.SearchRepos(ctx, RepoQuery{Text: "web", Limit: 5})
	if err != nil || paths(repos) != "acme/web" {
		t.Fatalf("web: %s, %v", paths(repos), err)
	}
	if got := f.searches[len(f.searches)-1]; got != "web in:name org:acme fork:true sort=updated per_page=5" {
		t.Fatalf("search: %s", got)
	}

	// Owners the connection doesn't allow aren't asked at all.
	before := len(f.searches)
	repos, err = p.SearchRepos(ctx, RepoQuery{Limit: 5, Allow: func(path string) bool { return strings.HasPrefix(path, "Solo/") }})
	if err != nil || paths(repos) != "Solo/dots" || len(f.searches) != before {
		t.Fatalf("allowed: %s, %v, %d searches", paths(repos), err, len(f.searches)-before)
	}
}
