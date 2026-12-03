package api

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeGitHubApp answers what aduana asks GitHub when a connection signs in as a GitHub
// App installed on acme. Calls about repos must use an installation token; the /app
// calls a JWT, which isn't verified here (the gitprovider tests do that).
type fakeGitHubApp struct {
	*httptest.Server
	pem    string
	mu     sync.Mutex
	scoped []string // Bodies of token requests narrowed to some repos
}

func newFakeGitHubApp(t *testing.T) *fakeGitHubApp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGitHubApp{pem: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		jwt := strings.Count(auth, ".") == 2
		expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		switch {
		case r.URL.Path == "/app" && jwt:
			fmt.Fprint(w, `{"name":"aduana-test"}`)
		case r.URL.Path == "/app/installations" && jwt:
			fmt.Fprint(w, `[{"id":7,"account":{"login":"acme","type":"Organization"}}]`)
		case r.URL.Path == "/repos/acme/web/installation" && jwt:
			fmt.Fprint(w, `{"id":7}`)
		case r.URL.Path == "/app/installations/7/access_tokens" && jwt && r.Method == "POST":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body == nil {
				fmt.Fprintf(w, `{"token":"installation-token","expires_at":%q}`, expires)
				return
			}
			raw, _ := json.Marshal(body)
			f.mu.Lock()
			f.scoped = append(f.scoped, string(raw))
			f.mu.Unlock()
			fmt.Fprintf(w, `{"token":"clone-token","expires_at":%q}`, expires)
		case auth != "installation-token":
			w.WriteHeader(401)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
		case r.URL.Path == "/installation/repositories":
			fmt.Fprint(w, `{"repositories":[{"full_name":"acme/web","name":"web","private":true,"default_branch":"main","owner":{"login":"acme"}}]}`)
		case r.URL.Path == "/repos/acme/web":
			fmt.Fprintf(w, `{"default_branch":"main","clone_url":"%s/acme/web.git"}`, "http://"+r.Host)
		case r.URL.Path == "/repos/acme/web/commits/main":
			fmt.Fprintf(w, `{"sha":%q,"commit":{"message":"Change"}}`, strings.Repeat("c", 40))
		case r.URL.Path == "/repos/acme/web/contents/Dockerfile":
			fmt.Fprint(w, `{"type":"file"}`)
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestGitHubAppConnectionBuildsWithAOneRepoToken(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	gh := newFakeGitHubApp(t)
	app := gitConnectionRequest{Name: "gh", Provider: "github", BaseURL: gh.URL, AuthMethod: "app", AppID: 42, PrivateKey: gh.pem}

	// Testing shows the App's name and the owners it's installed on.
	var res testResult
	admin.must(200, "POST", "/git-connections/test", testGitConnectionRequest{gitConnectionRequest: app, Repo: gh.URL + "/acme/web.git"}).json(t, &res)
	if !res.OK || !strings.Contains(res.Message, "the App can read acme/web") || len(res.Owners) != 1 || res.Owners[0].Key != "acme" {
		t.Fatalf("test: %+v", res)
	}

	var conn struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", "/git-connections", app).json(t, &conn)
	var list struct {
		Connections []struct {
			Anonymous   bool   `json:"anonymous"`
			GithubAppID *int64 `json:"githubAppId"`
		} `json:"connections"`
	}
	r := admin.must(200, "GET", "/git-connections", nil)
	r.json(t, &list)
	if len(list.Connections) != 1 || list.Connections[0].Anonymous || list.Connections[0].GithubAppID == nil || *list.Connections[0].GithubAppID != 42 {
		t.Fatalf("listing: %s", r.Body)
	}
	if strings.Contains(string(r.Body), "PRIVATE KEY") {
		t.Fatalf("listing leaks the key: %s", r.Body)
	}

	// A build clones with a token that can only read its repo, never the key.
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/registry", registryRequest{Host: "reg.test:5000", Username: "u", Password: "p", Insecure: true})
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Repo: &repoRequest{Repo: gh.URL + "/acme/web.git"}})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	e.tick()
	p, creds := agent.readBuild()
	if string(creds["git_token"]) != "clone-token" || p.GitAuth != "basic" || p.GitUsername != "x-access-token" {
		t.Fatalf("build: auth %q user %q token %q", p.GitAuth, p.GitUsername, creds["git_token"])
	}
	gh.mu.Lock()
	scoped := gh.scoped
	gh.mu.Unlock()
	if len(scoped) == 0 || scoped[len(scoped)-1] != `{"permissions":{"contents":"read"},"repositories":["web"]}` {
		t.Fatalf("clone token scope: %q", scoped)
	}

	// Edits keep the stored key, but switching to a token needs one, and back needs a key.
	path := "/git-connections/" + conn.ID.String()
	keep := app
	keep.PrivateKey = ""
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: keep})
	toToken := keep
	toToken.AuthMethod = "token"
	if r := admin.do("PUT", path, updateGitConnectionRequest{gitConnectionRequest: toToken}); r.Status != 400 {
		t.Fatalf("token sign-in kept the App's key as a token: %d %s", r.Status, r.Body)
	}
	toToken.Token = "ghp_token"
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: toToken})
	if r := admin.do("PUT", path, updateGitConnectionRequest{gitConnectionRequest: keep}); r.Status != 400 {
		t.Fatalf("App sign-in kept the token as a key: %d %s", r.Status, r.Body)
	}
	admin.must(200, "PUT", path, updateGitConnectionRequest{gitConnectionRequest: app})

	// The key is never audited.
	for _, ev := range admin.audit("&action=git.") {
		if containsAny(string(ev.Changes), "PRIVATE KEY", "ghp_token") {
			t.Fatalf("audit leaks a secret: %s", ev.Changes)
		}
	}

	// Bad requests: no key, a key that isn't one, no App ID, or an App on Bitbucket.
	for name, bad := range map[string]gitConnectionRequest{
		"no key":    {Name: "x", Provider: "github", BaseURL: gh.URL, AuthMethod: "app", AppID: 42},
		"bad key":   {Name: "x", Provider: "github", BaseURL: gh.URL, AuthMethod: "app", AppID: 42, PrivateKey: "ghp_nope"},
		"no app id": {Name: "x", Provider: "github", BaseURL: gh.URL, AuthMethod: "app", PrivateKey: gh.pem},
		"bitbucket": {Name: "x", Provider: "bitbucket_dc", BaseURL: gh.URL, AuthMethod: "app", AppID: 42, PrivateKey: gh.pem},
		"unknown":   {Name: "x", Provider: "github", BaseURL: gh.URL, AuthMethod: "oauth", Token: "t"},
	} {
		if r := admin.do("POST", "/git-connections", bad); r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
}
