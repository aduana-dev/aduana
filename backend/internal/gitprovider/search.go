package gitprovider

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// RepoQuery asks for a few repos to pick from, rather than every one a connection can read.
type RepoQuery struct {
	Owner string // Only this owner's repos, when set
	Text  string // Part of the repo's name; empty for the most recently pushed
	Limit int
	// Allow drops repos the connection may not build from, before counting them toward the
	// limit. Nil allows every repo.
	Allow func(path string) bool
}

// RepoSearcher is a provider that can find repos by name, most recently pushed first,
// without listing all of them.
type RepoSearcher interface {
	SearchRepos(ctx context.Context, q RepoQuery) ([]RepoRef, error)
}

// SearchRepos finds a GitHub App's repos. An installation that can read all of its owner's
// repos is asked through GitHub's search, so an organization's thousands of repos are never
// listed. One given only some repos lists those, which are few, and filters them here. A
// token's repos are listed and filtered.
func (g *github) SearchRepos(ctx context.Context, q RepoQuery) ([]RepoRef, error) {
	if g.app == nil {
		repos, err := g.Repos(ctx, q.Owner)
		if err != nil {
			return nil, err
		}
		return FilterRepos(repos, q), nil
	}
	installs, err := g.appInstallations(ctx)
	if err != nil {
		return nil, err
	}
	allow := q.Allow
	if allow == nil {
		allow = func(string) bool { return true }
	}
	found := []RepoRef{}
	for _, in := range installs {
		if q.Owner != "" && !strings.EqualFold(q.Owner, in.owner.Key) || !allow(in.owner.Key+"/x") {
			continue
		}
		token, err := g.installationToken(ctx, in.id)
		if err != nil {
			return nil, err
		}
		c := client{token: token, http: g.http}
		var repos []RepoRef
		if in.all {
			repos, err = g.searchInstallation(ctx, c, in.owner, q.Text, q.Limit)
		} else {
			repos, err = g.pickedRepos(ctx, c, q.Text)
		}
		if err != nil {
			return nil, err
		}
		for _, r := range repos {
			if allow(r.Path) {
				found = append(found, r)
			}
		}
	}
	return newestFirst(found, q.Limit), nil
}

// searchInstallation asks GitHub's search for an owner's repos whose name holds text, most
// recently changed first. Forks are left out of search unless asked for.
func (g *github) searchInstallation(ctx context.Context, c client, owner Owner, text string, limit int) ([]RepoRef, error) {
	qualifier := "org:"
	if owner.Kind == "user" {
		qualifier = "user:"
	}
	terms := qualifier + owner.Key + " fork:true"
	if text = strings.TrimSpace(text); text != "" {
		terms = text + " in:name " + terms
	}
	params := url.Values{"q": {terms}, "sort": {"updated"}, "order": {"desc"}, "per_page": {fmt.Sprint(min(max(limit, 1), 100))}}
	var out struct {
		Items []githubRepo `json:"items"`
	}
	if err := c.get(ctx, g.api+"/search/repositories?"+params.Encode(), &out); err != nil {
		return nil, err
	}
	repos := make([]RepoRef, len(out.Items))
	for i, r := range out.Items {
		repos[i] = r.ref()
	}
	return repos, nil
}

// pickedRepos lists the repos an installation was given, keeping those whose path holds text.
func (g *github) pickedRepos(ctx context.Context, c client, text string) ([]RepoRef, error) {
	text = strings.ToLower(strings.TrimSpace(text))
	repos := []RepoRef{}
	for page := 1; page*100 <= maxRepos; page++ {
		var out struct {
			Repositories []githubRepo `json:"repositories"`
		}
		if err := c.get(ctx, fmt.Sprintf("%s/installation/repositories?per_page=100&page=%d", g.api, page), &out); err != nil {
			return nil, err
		}
		for _, r := range out.Repositories {
			if strings.Contains(strings.ToLower(r.FullName), text) {
				repos = append(repos, r.ref())
			}
		}
		if len(out.Repositories) < 100 {
			break
		}
	}
	return repos, nil
}

// FilterRepos is SearchRepos for a provider that can only list every repo: the listing is
// narrowed to q here.
func FilterRepos(repos []RepoRef, q RepoQuery) []RepoRef {
	text := strings.ToLower(strings.TrimSpace(q.Text))
	out := []RepoRef{}
	for _, r := range repos {
		if (q.Allow == nil || q.Allow(r.Path)) && strings.Contains(strings.ToLower(r.Path), text) {
			out = append(out, r)
		}
	}
	return newestFirst(out, q.Limit)
}

// newestFirst orders repos by their last push, then by path, and keeps the first limit.
func newestFirst(repos []RepoRef, limit int) []RepoRef {
	slices.SortStableFunc(repos, func(a, b RepoRef) int {
		if c := b.PushedAt.Compare(a.PushedAt); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
	})
	if limit > 0 && len(repos) > limit {
		repos = repos[:limit]
	}
	return repos
}
