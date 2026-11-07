// Package gitprovider talks to Git servers. Each provider sits behind one small contract.
package gitprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrNotFound means the repo, branch, or file doesn't exist.
var ErrNotFound = errors.New("not found")

// Provider is what ek8s needs from a Git server.
type Provider interface {
	LatestCommit(ctx context.Context, repo, branch string) (string, error)
	HasFile(ctx context.Context, repo, branch, path string) (bool, error)
	CloneURL(repo string) string
	GitUsername() string
}

// New returns the provider for a stored connection.
func New(kind, baseURL, token string) (Provider, error) {
	base := strings.TrimRight(baseURL, "/")
	c := client{token: token, http: &http.Client{Timeout: 15 * time.Second}}
	switch kind {
	case "bitbucket_dc":
		return &bitbucket{client: c, base: base}, nil
	case "github":
		return &github{client: c, api: base}, nil
	}
	return nil, fmt.Errorf("unknown provider %q", kind)
}

type client struct {
	token string
	http  *http.Client
}

func (c client) get(ctx context.Context, target string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case res.StatusCode >= 300:
		return fmt.Errorf("git server returned status %d", res.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func splitRepo(repo string) (string, string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", errors.New("enter the repo as PROJECT/name")
	}
	return url.PathEscape(owner), url.PathEscape(name), nil
}

// bitbucket speaks the Bitbucket Data Center REST API, using an HTTP access token.
type bitbucket struct {
	client
	base string
}

func (b *bitbucket) repoURL(repo string) (string, error) {
	p, r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/rest/api/1.0/projects/%s/repos/%s", b.base, p, r), nil
}

func (b *bitbucket) LatestCommit(ctx context.Context, repo, branch string) (string, error) {
	u, err := b.repoURL(repo)
	if err != nil {
		return "", err
	}
	var out struct {
		Values []struct {
			ID string `json:"id"`
		} `json:"values"`
	}
	q := url.Values{"until": {"refs/heads/" + branch}, "limit": {"1"}}
	if err := b.get(ctx, u+"/commits?"+q.Encode(), &out); err != nil {
		return "", err
	}
	if len(out.Values) == 0 {
		return "", ErrNotFound
	}
	return out.Values[0].ID, nil
}

func (b *bitbucket) HasFile(ctx context.Context, repo, branch, path string) (bool, error) {
	u, err := b.repoURL(repo)
	if err != nil {
		return false, err
	}
	err = b.get(ctx, u+"/browse/"+strings.TrimLeft(path, "/")+"?"+url.Values{"at": {"refs/heads/" + branch}}.Encode(), nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (b *bitbucket) CloneURL(repo string) string {
	return b.base + "/scm/" + strings.ToLower(repo) + ".git"
}

func (b *bitbucket) GitUsername() string { return "x-token-auth" }

// github uses a token for now. A GitHub App with short-lived tokens is planned.
type github struct {
	client
	api string
}

func (g *github) LatestCommit(ctx context.Context, repo, branch string) (string, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return "", err
	}
	var out struct {
		SHA string `json:"sha"`
	}
	if err := g.get(ctx, fmt.Sprintf("%s/repos/%s/%s/commits/%s", g.api, o, r, url.PathEscape(branch)), &out); err != nil {
		return "", err
	}
	return out.SHA, nil
}

func (g *github) HasFile(ctx context.Context, repo, branch, path string) (bool, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return false, err
	}
	err = g.get(ctx, fmt.Sprintf("%s/repos/%s/%s/contents/%s?ref=%s", g.api, o, r, strings.TrimLeft(path, "/"), url.QueryEscape(branch)), nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (g *github) CloneURL(repo string) string {
	host := strings.Replace(g.api, "://api.", "://", 1)
	return host + "/" + repo + ".git"
}

func (g *github) GitUsername() string { return "x-access-token" }
