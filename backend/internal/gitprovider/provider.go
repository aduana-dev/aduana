// Package gitprovider talks to Git servers. Each provider sits behind one small contract.
package gitprovider

import (
	"aduana/backend/internal/outbound"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ErrNotFound means the repo, branch, or file doesn't exist, or the token can't see it.
var ErrNotFound = errors.New("not found")

// errUnprocessable is GitHub's answer to a commit request for a branch that doesn't exist.
var errUnprocessable = errors.New("the git server returned status 422")

// ErrUnauthorized means the server rejected the token.
var ErrUnauthorized = errors.New("the server rejected the access token")

// ErrNoToken means a write, such as a pull request comment, was asked of a connection
// that reads public repos without a token.
var ErrNoToken = errors.New("this connection has no access token")

// ServerInfo is what a connection test learns about the server.
type ServerInfo struct {
	Product string `json:"product"`
	Version string `json:"version"`
}

// RepoInfo is what aduana needs to know about one repository.
type RepoInfo struct {
	DefaultBranch string `json:"defaultBranch"`
	CloneURL      string `json:"cloneUrl"`
}

// Commit is a commit as the Git server describes it.
type Commit struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

// Provider is what aduana needs from a Git server.
type Provider interface {
	// Check proves the server answers and accepts the token. Without a token, it proves
	// only that the server answers.
	Check(ctx context.Context) (ServerInfo, error)
	Repo(ctx context.Context, repo string) (RepoInfo, error)
	LatestCommit(ctx context.Context, repo, branch string) (Commit, error)
	// CommitByID reads one commit, such as to fill in the message of an older build.
	CommitByID(ctx context.Context, repo, id string) (Commit, error)
	HasFile(ctx context.Context, repo, branch, path string) (bool, error)
	// CommitChecks lists the CI results reported on a commit, for Wait for CI.
	CommitChecks(ctx context.Context, repo, commit string) ([]Check, error)
	GitUsername() string
	// Owners lists the projects (Bitbucket) or the user and organizations (GitHub) the
	// token can see, so a connection can be limited to some of them. It needs a token.
	Owners(ctx context.Context) ([]Owner, error)
	// OpenPullRequests lists the open pull requests that target a branch of repo.
	OpenPullRequests(ctx context.Context, repo, branch string) ([]PullRequest, error)
	// UpsertPRComment adds a comment to a pull request, or edits the one with id. Bitbucket
	// needs the version it last returned to edit it. A comment that is gone is added again.
	UpsertPRComment(ctx context.Context, repo string, number int, id string, version int, body string) (string, int, error)
	// Repos lists the repos the connection can read, to pick one from: those under owner,
	// or every one when owner is empty. Bitbucket needs an owner. It needs credentials.
	Repos(ctx context.Context, owner string) ([]RepoRef, error)
	// CloneToken is the password a build uses to clone repo: the stored token, or for a
	// GitHub App a fresh token that can only read that one repo. Empty means anonymous.
	CloneToken(ctx context.Context, repo string) (string, error)
}

// Auth is how a connection signs in: a token, a GitHub App, or neither for anonymous
// reads of public repos.
type Auth struct {
	Token string
	// AppID and AppKey sign in as a GitHub App. AppKey is the App's private key in PEM.
	AppID  int64
	AppKey []byte
}

// Owner is the first part of a PROJECT/name repo path.
type Owner struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Kind string `json:"kind"` // project, organization, or user
}

// maxOwners stops paging on servers with very many projects.
const maxOwners = 1000

// RepoRef is a repo a connection can read, as listed to pick one.
type RepoRef struct {
	Path          string `json:"path"` // PROJECT/name, as apps store it
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"defaultBranch,omitempty"` // GitHub only: Bitbucket's listing doesn't say
	URL           string `json:"url"`                     // A clone URL that finds this server again, as templates keep repos
	// PushedAt is when the repo last got a push, to show the most active first. GitHub only.
	PushedAt time.Time `json:"-"`
}

// maxRepos stops paging when credentials can read very many repos.
const maxRepos = 1000

// OwnerOf is the owner part of a PROJECT/name repo path.
func OwnerOf(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

// OwnerAllowed reports whether a repo path is under one of the allowed owners. An empty
// list allows every owner. Bitbucket keys and GitHub logins are case-insensitive.
func OwnerAllowed(allowed []string, repo string) bool {
	if len(allowed) == 0 {
		return true
	}
	owner := OwnerOf(repo)
	return slices.ContainsFunc(allowed, func(a string) bool { return strings.EqualFold(a, owner) })
}

// New returns the provider for a stored connection. skipTLSVerify accepts any server
// certificate, for servers with self-signed ones. An empty Auth reads public repos
// anonymously.
func New(kind, baseURL string, auth Auth, skipTLSVerify bool) (Provider, error) {
	base := strings.TrimRight(baseURL, "/")
	var plain http.RoundTripper
	if skipTLSVerify {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // Chosen per connection by its owner, and audited.
		plain = transport
	}
	httpClient := &http.Client{Timeout: 15 * time.Second, Transport: outbound.Transport(plain, outbound.Git)}
	c := client{token: auth.Token, http: httpClient}
	switch kind {
	case "bitbucket_dc":
		if auth.AppID != 0 {
			return nil, errors.New("only GitHub connections can sign in as an App")
		}
		return &bitbucket{client: c, base: base}, nil
	case "github":
		g := &github{client: c, api: base}
		if auth.AppID != 0 {
			app, err := newGitHubApp(auth.AppID, auth.AppKey)
			if err != nil {
				return nil, err
			}
			g.app, g.token = app, ""
		}
		return g, nil
	}
	return nil, fmt.Errorf("unknown provider %q", kind)
}

type client struct {
	token string
	http  *http.Client
}

// get calls the server and decodes JSON. Error bodies are read so that the server's own
// message reaches the person, such as which permission a token lacks.
func (c client) get(ctx context.Context, target string, out any) error {
	return c.send(ctx, http.MethodGet, target, nil, out)
}

// send is get for any method, with body sent as JSON when it isn't nil.
func (c client) send(ctx context.Context, method, target string, body, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else if method != http.MethodGet {
		return ErrNoToken
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		detail := serverMessage(res.Body)
		switch res.StatusCode {
		case http.StatusUnauthorized:
			return withDetail(ErrUnauthorized, detail)
		case http.StatusNotFound:
			return withDetail(ErrNotFound, detail)
		case http.StatusUnprocessableEntity:
			return withDetail(errUnprocessable, detail)
		}
		return withDetail(fmt.Errorf("the git server returned status %d", res.StatusCode), detail)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// serverMessage reads Bitbucket's RestErrors and GitHub's {"message"} shapes.
func serverMessage(body io.Reader) string {
	var out struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 64*1024)).Decode(&out); err != nil {
		return ""
	}
	if len(out.Errors) > 0 {
		return out.Errors[0].Message
	}
	return out.Message
}

func withDetail(err error, detail string) error {
	if detail == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, detail)
}

func splitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", errors.New("enter the repo as PROJECT/name")
	}
	return url.PathEscape(owner), url.PathEscape(name), nil
}

// escapePath escapes each segment of a file path but keeps its slashes.
func escapePath(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// bitbucket follows the Bitbucket Data Center 9.4 REST API (/rest/api/latest). HTTP access
// tokens are sent as Bearer tokens, as Atlassian documents for them; the published
// OpenAPI file only declares Basic auth.
type bitbucket struct {
	client
	base string
}

func (b *bitbucket) api(path string) string { return b.base + "/rest/api/latest" + path }

func (b *bitbucket) repoPath(repo string) (string, error) {
	p, r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("/projects/%s/repos/%s", p, r), nil
}

func (b *bitbucket) Check(ctx context.Context) (ServerInfo, error) {
	var props struct {
		DisplayName string `json:"displayName"`
		Version     string `json:"version"`
	}
	// Application properties answer without credentials, so they prove the address only.
	if err := b.get(ctx, b.api("/application-properties"), &props); err != nil {
		return ServerInfo{}, err
	}
	if b.token == "" {
		return ServerInfo{Product: props.DisplayName, Version: props.Version}, nil
	}
	// Listing projects rejects a bad token with 401, and answers with whatever the token
	// may see, which can be nothing for a token scoped to one repository.
	if err := b.get(ctx, b.api("/projects?limit=1"), nil); err != nil {
		return ServerInfo{}, err
	}
	return ServerInfo{Product: props.DisplayName, Version: props.Version}, nil
}

func (b *bitbucket) Repo(ctx context.Context, repo string) (RepoInfo, error) {
	path, err := b.repoPath(repo)
	if err != nil {
		return RepoInfo{}, err
	}
	var r struct {
		Links struct {
			Clone []struct {
				Href string `json:"href"`
				Name string `json:"name"`
			} `json:"clone"`
		} `json:"links"`
	}
	if err := b.get(ctx, b.api(path), &r); err != nil {
		return RepoInfo{}, err
	}
	info := RepoInfo{CloneURL: b.base + "/scm/" + strings.ToLower(repo) + ".git"}
	for _, l := range r.Links.Clone {
		if l.Name == "http" || l.Name == "https" {
			info.CloneURL = l.Href
		}
	}
	var ref struct {
		DisplayID string `json:"displayId"`
	}
	if err := b.get(ctx, b.api(path+"/default-branch"), &ref); err != nil && !errors.Is(err, ErrNotFound) {
		return RepoInfo{}, err
	}
	info.DefaultBranch = ref.DisplayID
	return info, nil
}

func (b *bitbucket) LatestCommit(ctx context.Context, repo, branch string) (Commit, error) {
	path, err := b.repoPath(repo)
	if err != nil {
		return Commit{}, err
	}
	var out struct {
		Values []struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"values"`
	}
	q := url.Values{"until": {"refs/heads/" + branch}, "limit": {"1"}}
	if err := b.get(ctx, b.api(path+"/commits?"+q.Encode()), &out); err != nil {
		return Commit{}, err
	}
	if len(out.Values) == 0 {
		return Commit{}, ErrNotFound
	}
	return Commit{ID: out.Values[0].ID, Message: out.Values[0].Message}, nil
}

func (b *bitbucket) CommitByID(ctx context.Context, repo, id string) (Commit, error) {
	path, err := b.repoPath(repo)
	if err != nil {
		return Commit{}, err
	}
	var out Commit
	if err := b.get(ctx, b.api(path+"/commits/"+url.PathEscape(id)), &out); err != nil {
		return Commit{}, err
	}
	return out, nil
}

func (b *bitbucket) HasFile(ctx context.Context, repo, branch, file string) (bool, error) {
	path, err := b.repoPath(repo)
	if err != nil {
		return false, err
	}
	// type=true returns only the entry's type, so the file isn't downloaded.
	q := url.Values{"at": {"refs/heads/" + branch}, "type": {"true"}}
	var out struct {
		Type string `json:"type"`
	}
	err = b.get(ctx, b.api(path+"/browse/"+escapePath(file)+"?"+q.Encode()), &out)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return out.Type == "" || out.Type == "FILE", nil
}

func (b *bitbucket) GitUsername() string { return "x-token-auth" }

func (b *bitbucket) CloneToken(context.Context, string) (string, error) { return b.token, nil }

func (b *bitbucket) Repos(ctx context.Context, owner string) ([]RepoRef, error) {
	if b.token == "" {
		return nil, ErrNoToken
	}
	if owner == "" {
		return nil, errors.New("choose a project")
	}
	repos := []RepoRef{}
	start := 0
	for len(repos) < maxRepos {
		var page struct {
			Values []struct {
				Slug    string `json:"slug"`
				Name    string `json:"name"`
				Public  bool   `json:"public"`
				Project struct {
					Key string `json:"key"`
				} `json:"project"`
			} `json:"values"`
			IsLastPage    bool `json:"isLastPage"`
			NextPageStart int  `json:"nextPageStart"`
		}
		q := url.Values{"limit": {"100"}, "start": {fmt.Sprint(start)}}
		if err := b.get(ctx, b.api("/projects/"+url.PathEscape(owner)+"/repos?"+q.Encode()), &page); err != nil {
			return nil, err
		}
		for _, r := range page.Values {
			key := cmp.Or(r.Project.Key, owner)
			repos = append(repos, RepoRef{Path: key + "/" + r.Slug, Owner: key, Name: cmp.Or(r.Name, r.Slug), Private: !r.Public})
		}
		if page.IsLastPage || page.NextPageStart <= start {
			break
		}
		start = page.NextPageStart
	}
	return repos, nil
}

func (b *bitbucket) Owners(ctx context.Context) ([]Owner, error) {
	if b.token == "" {
		return nil, ErrNoToken
	}
	var owners []Owner
	start := 0
	for len(owners) < maxOwners {
		var page struct {
			Values []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"values"`
			IsLastPage    bool `json:"isLastPage"`
			NextPageStart int  `json:"nextPageStart"`
		}
		q := url.Values{"limit": {"100"}, "start": {fmt.Sprint(start)}}
		if err := b.get(ctx, b.api("/projects?"+q.Encode()), &page); err != nil {
			return nil, err
		}
		for _, p := range page.Values {
			owners = append(owners, Owner{Key: p.Key, Name: p.Name, Kind: "project"})
		}
		if page.IsLastPage || page.NextPageStart <= start {
			break
		}
		start = page.NextPageStart
	}
	return owners, nil
}

// github signs in with a token, as a GitHub App, or not at all. Each call about a repo
// goes through forRepo, which picks the credential for that repo's owner.
type github struct {
	client
	api string
	app *githubApp // Set when the connection signs in as a GitHub App
}

// forRepo is the client to call the API about a repo with. A GitHub App uses the token of
// its installation on the repo's owner.
func (g *github) forRepo(ctx context.Context, owner, name string) (client, error) {
	if g.app == nil {
		return g.client, nil
	}
	id, err := g.installation(ctx, owner, name)
	if err != nil {
		return client{}, err
	}
	token, err := g.installationToken(ctx, id)
	if err != nil {
		return client{}, err
	}
	return client{token: token, http: g.http}, nil
}

func (g *github) Check(ctx context.Context) (ServerInfo, error) {
	if g.app != nil {
		return g.checkApp(ctx)
	}
	// /user needs a token. /rate_limit answers anyone, and doesn't count against the limit.
	path := "/user"
	if g.token == "" {
		path = "/rate_limit"
	}
	if err := g.get(ctx, g.api+path, nil); err != nil {
		return ServerInfo{}, err
	}
	return ServerInfo{Product: "GitHub"}, nil
}

func (g *github) Repo(ctx context.Context, repo string) (RepoInfo, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return RepoInfo{}, err
	}
	c, err := g.forRepo(ctx, o, r)
	if err != nil {
		return RepoInfo{}, err
	}
	var out struct {
		DefaultBranch string `json:"default_branch"`
		CloneURL      string `json:"clone_url"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/repos/%s/%s", g.api, o, r), &out); err != nil {
		return RepoInfo{}, err
	}
	return RepoInfo{DefaultBranch: out.DefaultBranch, CloneURL: out.CloneURL}, nil
}

func (g *github) LatestCommit(ctx context.Context, repo, branch string) (Commit, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return Commit{}, err
	}
	c, err := g.forRepo(ctx, o, r)
	if err != nil {
		return Commit{}, err
	}
	var out struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/repos/%s/%s/commits/%s", g.api, o, r, url.PathEscape(branch)), &out); errors.Is(err, errUnprocessable) {
		return Commit{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	} else if err != nil {
		return Commit{}, err
	}
	return Commit{ID: out.SHA, Message: out.Commit.Message}, nil
}

// CommitByID uses the same resource as LatestCommit, which takes a SHA as well as a branch.
func (g *github) CommitByID(ctx context.Context, repo, id string) (Commit, error) {
	return g.LatestCommit(ctx, repo, id)
}

func (g *github) HasFile(ctx context.Context, repo, branch, path string) (bool, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return false, err
	}
	c, err := g.forRepo(ctx, o, r)
	if err != nil {
		return false, err
	}
	err = c.get(ctx, fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s", g.api, o, r, escapePath(path), url.QueryEscape(branch)), nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (g *github) GitUsername() string { return "x-access-token" }

// githubRepo is a repo as GitHub's listings describe it.
type githubRepo struct {
	FullName      string    `json:"full_name"`
	Name          string    `json:"name"`
	Private       bool      `json:"private"`
	DefaultBranch string    `json:"default_branch"`
	PushedAt      time.Time `json:"pushed_at"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
}

func (r githubRepo) ref() RepoRef {
	return RepoRef{Path: r.FullName, Owner: r.Owner.Login, Name: r.Name, Private: r.Private, DefaultBranch: r.DefaultBranch, PushedAt: r.PushedAt}
}

// Repos lists what a GitHub App's installations were given, or what a token's user can
// read: their own repos, and those of their organizations and collaborations.
func (g *github) Repos(ctx context.Context, owner string) ([]RepoRef, error) {
	if g.app != nil {
		return g.appRepos(ctx, owner)
	}
	if g.token == "" {
		return nil, ErrNoToken
	}
	repos := []RepoRef{}
	for page := 1; len(repos) < maxRepos; page++ {
		var out []githubRepo
		q := url.Values{"per_page": {"100"}, "page": {fmt.Sprint(page)}, "sort": {"full_name"}}
		if err := g.get(ctx, g.api+"/user/repos?"+q.Encode(), &out); err != nil {
			return nil, err
		}
		for _, r := range out {
			if owner == "" || strings.EqualFold(owner, r.Owner.Login) {
				repos = append(repos, r.ref())
			}
		}
		if len(out) < 100 {
			break
		}
	}
	return repos, nil
}

func (g *github) CloneToken(ctx context.Context, repo string) (string, error) {
	if g.app == nil {
		return g.token, nil
	}
	return g.appCloneToken(ctx, repo)
}

// Owners lists the token's own user and its organizations. A fine-grained token may list
// no organizations even when it can read their repos, so its user is always included. A
// GitHub App lists the users and organizations it's installed on.
func (g *github) Owners(ctx context.Context) ([]Owner, error) {
	if g.app != nil {
		return g.appOwners(ctx)
	}
	if g.token == "" {
		return nil, ErrNoToken
	}
	var user struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := g.get(ctx, g.api+"/user", &user); err != nil {
		return nil, err
	}
	owners := []Owner{{Key: user.Login, Name: cmp.Or(user.Name, user.Login), Kind: "user"}}
	for page := 1; len(owners) < maxOwners; page++ {
		var orgs []struct {
			Login string `json:"login"`
		}
		if err := g.get(ctx, fmt.Sprintf("%s/user/orgs?per_page=100&page=%d", g.api, page), &orgs); err != nil {
			return nil, err
		}
		for _, o := range orgs {
			owners = append(owners, Owner{Key: o.Login, Name: o.Login, Kind: "organization"})
		}
		if len(orgs) < 100 {
			break
		}
	}
	return owners, nil
}

// RepoFromURL turns a clone or browser URL into the PROJECT/name form the APIs use. The
// host must be the connection's own server, so a URL can't point a token elsewhere.
func RepoFromURL(kind, baseURL, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	base, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil {
		return "", err
	}
	var host, path string
	if strings.HasPrefix(raw, "git@") && !strings.Contains(raw, "://") {
		// scp-style: git@host:owner/repo.git
		rest := strings.TrimPrefix(raw, "git@")
		h, p, ok := strings.Cut(rest, ":")
		if !ok {
			return "", errors.New("that isn't a clone URL")
		}
		host, path = h, p
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "", errors.New("paste the repo's clone URL, such as https://bitbucket.example.com/scm/PROJECT/app.git")
		}
		host, path = u.Hostname(), u.Path
	}
	if !strings.EqualFold(host, base.Hostname()) && !(kind == "github" && strings.EqualFold("api."+host, base.Hostname())) {
		return "", fmt.Errorf("that URL isn't on %s", base.Hostname())
	}
	// Bitbucket may live under a context path, such as /bitbucket.
	path = strings.TrimPrefix(path, strings.TrimRight(base.Path, "/"))
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	trim := func(s string) string { return strings.TrimSuffix(s, ".git") }
	switch {
	case kind == "bitbucket_dc" && len(parts) >= 4 && parts[0] == "projects" && parts[2] == "repos":
		return parts[1] + "/" + parts[3], nil // Browser URL
	case kind == "bitbucket_dc" && len(parts) == 3 && parts[0] == "scm":
		return parts[1] + "/" + trim(parts[2]), nil // HTTP clone URL
	case len(parts) == 2:
		return parts[0] + "/" + trim(parts[1]), nil // SSH clone URL, or GitHub
	}
	return "", errors.New("that doesn't look like a repo URL")
}

// WebURL is the repo's address as people know it, worked out without calling the server.
func WebURL(kind, baseURL, repo string) string {
	base := strings.TrimRight(baseURL, "/")
	switch kind {
	case "bitbucket_dc":
		return base + "/scm/" + strings.ToLower(repo) + ".git"
	case "github":
		if u, err := url.Parse(base); err == nil && strings.HasPrefix(u.Host, "api.") {
			return u.Scheme + "://" + strings.TrimPrefix(u.Host, "api.") + "/" + repo
		}
		return strings.TrimSuffix(base, "/api/v3") + "/" + repo
	}
	return repo
}
