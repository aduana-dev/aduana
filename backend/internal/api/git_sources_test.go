package api

import (
	"strings"
	"testing"

	"aduana/backend/internal/gitprovider"
)

type gitSourcesList struct {
	Sources []gitSource `json:"sources"`
}

// People adding a repo app pick the server, then the project and repo, from lists.
func TestGitSourcesListProjectsAndRepos(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	base := s.envPath() + "/git-sources"

	var list gitSourcesList
	r := admin.must(200, "GET", base, nil)
	r.json(t, &list)
	if len(list.Sources) != 1 || list.Sources[0].Name != "bb" || list.Sources[0].AuthMethod != "token" || list.Sources[0].Provider != "bitbucket_dc" {
		t.Fatalf("sources: %s", r.Body)
	}
	if containsAny(string(r.Body), "git-token", "ipher") {
		t.Fatalf("sources leak a secret: %s", r.Body)
	}
	src := base + "/" + s.connID.String()
	var owners struct {
		Owners []gitprovider.Owner `json:"owners"`
	}
	admin.must(200, "GET", src+"/owners", nil).json(t, &owners)
	if len(owners.Owners) != 2 {
		t.Fatalf("owners: %+v", owners.Owners)
	}
	var repos struct {
		Repos []gitprovider.RepoRef `json:"repos"`
	}
	admin.must(200, "GET", src+"/repos?owner=SHOP", nil).json(t, &repos)
	if len(repos.Repos) != 2 || repos.Repos[0].Path != "SHOP/api" || repos.Repos[0].Private || !repos.Repos[1].Private {
		t.Fatalf("repos: %+v", repos.Repos)
	}
	// A server that can only list them all is narrowed here.
	admin.must(200, "GET", src+"/repos?owner=SHOP&limit=1&q=we", nil).json(t, &repos)
	if len(repos.Repos) != 1 || repos.Repos[0].Path != "SHOP/web" {
		t.Fatalf("narrowed repos: %+v", repos.Repos)
	}

	// A picked repo is named as PROJECT/name, with its connection.
	admin.must(201, "POST", s.envPath()+"/apps", createAppRequest{Name: "web2", Repo: &repoRequest{ConnectionID: s.connID, Repo: "SHOP/web"}})
	if r := admin.do("POST", s.envPath()+"/apps", createAppRequest{Name: "web3", Repo: &repoRequest{Repo: "SHOP/web"}}); r.Status != 400 {
		t.Fatalf("a repo path without its connection: %d %s", r.Status, r.Body)
	}

	// The connection's allowed owners apply to the lists too.
	admin.must(200, "PUT", "/git-connections/"+s.connID.String(), updateGitConnectionRequest{gitConnectionRequest: gitConnectionRequest{
		Name: "bb", Provider: "bitbucket_dc", BaseURL: s.git.URL, AllowedOwners: []string{"ops"}}})
	admin.must(200, "GET", src+"/owners", nil).json(t, &owners)
	if len(owners.Owners) != 1 || owners.Owners[0].Key != "OPS" {
		t.Fatalf("allowed owners: %+v", owners.Owners)
	}
	if r := admin.do("GET", src+"/repos?owner=SHOP", nil); r.Status != 400 {
		t.Fatalf("listed a project that isn't allowed: %d", r.Status)
	}

	// Without the right to add apps there, nothing is listed. The project stays hidden.
	other, _ := e.addUser("nobody@test.local")
	if r := other.do("GET", base, nil); r.Status != 404 && r.Status != 403 {
		t.Fatalf("listed without app:write: %d", r.Status)
	}
}

func TestGitSourcesListAGitHubAppsRepos(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	gh := newFakeGitHubApp(t)
	admin.must(201, "POST", "/git-connections", gitConnectionRequest{Name: "gh", Provider: "github", BaseURL: gh.URL, AuthMethod: "app", AppID: 42, PrivateKey: gh.pem})
	c := e.setupCluster(admin)
	var list gitSourcesList
	admin.must(200, "GET", c.envPath()+"/git-sources", nil).json(t, &list)
	if len(list.Sources) != 1 || list.Sources[0].AuthMethod != "app" || !strings.HasPrefix(list.Sources[0].Server, "127.0.0.1") {
		t.Fatalf("sources: %+v", list.Sources)
	}
	var repos struct {
		Repos []gitprovider.RepoRef `json:"repos"`
	}
	admin.must(200, "GET", c.envPath()+"/git-sources/"+list.Sources[0].ID+"/repos", nil).json(t, &repos)
	if len(repos.Repos) != 1 || repos.Repos[0].Path != "acme/web" || repos.Repos[0].DefaultBranch != "main" {
		t.Fatalf("repos: %+v", repos.Repos)
	}

	// The picker asks for a few at a time, narrowed by what's typed.
	src := c.envPath() + "/git-sources/" + list.Sources[0].ID + "/repos"
	admin.must(200, "GET", src+"?limit=5&q=WE", nil).json(t, &repos)
	if len(repos.Repos) != 1 || repos.Repos[0].Path != "acme/web" || repos.Repos[0].URL == "" {
		t.Fatalf("search: %+v", repos.Repos)
	}
	admin.must(200, "GET", src+"?limit=5&q=nothing", nil).json(t, &repos)
	if len(repos.Repos) != 0 {
		t.Fatalf("search for nothing: %+v", repos.Repos)
	}
	for _, limit := range []string{"0", "51", "many"} {
		if r := admin.do("GET", src+"?limit="+limit, nil); r.Status != 400 {
			t.Fatalf("limit %s: %d", limit, r.Status)
		}
	}
}

// A template's managers pick its repos from the same lists. Its URL finds the server again
// when the template is deployed.
func TestTemplateManagersListGitSources(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	var tv struct {
		ID string `json:"id"`
	}
	admin.must(201, "POST", "/templates", templateInfoRequest{Name: "Queue"}).json(t, &tv)
	base := "/templates/" + tv.ID + "/git-sources"
	var list gitSourcesList
	admin.must(200, "GET", base, nil).json(t, &list)
	if len(list.Sources) != 1 {
		t.Fatalf("sources: %+v", list.Sources)
	}
	var repos struct {
		Repos []gitprovider.RepoRef `json:"repos"`
	}
	admin.must(200, "GET", base+"/"+s.connID.String()+"/repos?owner=SHOP", nil).json(t, &repos)
	if len(repos.Repos) != 2 || repos.Repos[1].URL != s.git.URL+"/scm/shop/web.git" {
		t.Fatalf("repos: %+v", repos.Repos)
	}
	if path, err := gitprovider.RepoFromURL("bitbucket_dc", s.git.URL, repos.Repos[1].URL); err != nil || !strings.EqualFold(path, "SHOP/web") {
		t.Fatalf("the URL doesn't find the repo again: %q, %v", path, err)
	}
	other, _ := e.addUser("nobody@test.local")
	for _, p := range []string{base, base + "/" + s.connID.String() + "/owners", base + "/" + s.connID.String() + "/repos?owner=SHOP"} {
		if r := other.do("GET", p, nil); r.Status != 404 && r.Status != 403 {
			t.Fatalf("%s listed for someone who doesn't manage the template: %d", p, r.Status)
		}
	}
}
