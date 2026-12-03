package gitprovider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// PullRequest is an open pull request as the Git server describes it.
type PullRequest struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Author string `json:"author"`
	// AuthorIsBot is true for GitHub's bot accounts and Bitbucket's service users.
	AuthorIsBot bool `json:"authorIsBot"`
	Draft       bool `json:"draft"`
	// FromFork is true when the PR's branch lives in another repo.
	FromFork   bool   `json:"fromFork"`
	HeadBranch string `json:"headBranch"`
	HeadSHA    string `json:"headSha"`
}

// maxPullPages stops paging on repos with very many open pull requests.
const maxPullPages = 10

func (g *github) OpenPullRequests(ctx context.Context, repo, branch string) ([]PullRequest, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	c, err := g.forRepo(ctx, o, r)
	if err != nil {
		return nil, err
	}
	out := []PullRequest{}
	for page := 1; page <= maxPullPages; page++ {
		var pulls []struct {
			Number  int    `json:"number"`
			Title   string `json:"title"`
			HTMLURL string `json:"html_url"`
			Draft   bool   `json:"draft"`
			User    struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"user"`
			Head struct {
				Ref  string `json:"ref"`
				SHA  string `json:"sha"`
				Repo *struct {
					FullName string `json:"full_name"`
				} `json:"repo"` // null when the fork was deleted
			} `json:"head"`
		}
		q := url.Values{"state": {"open"}, "base": {branch}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := c.get(ctx, fmt.Sprintf("%s/repos/%s/%s/pulls?%s", g.api, o, r, q.Encode()), &pulls); err != nil {
			return nil, err
		}
		for _, p := range pulls {
			out = append(out, PullRequest{
				Number: p.Number, Title: p.Title, URL: p.HTMLURL, Author: p.User.Login, Draft: p.Draft,
				AuthorIsBot: p.User.Type == "Bot" || strings.HasSuffix(p.User.Login, "[bot]"),
				FromFork:    p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, repo),
				HeadBranch:  p.Head.Ref, HeadSHA: p.Head.SHA,
			})
		}
		if len(pulls) < 100 {
			break
		}
	}
	return out, nil
}

func (g *github) UpsertPRComment(ctx context.Context, repo string, number int, id string, _ int, body string) (string, int, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return "", 0, err
	}
	c, err := g.forRepo(ctx, o, r)
	if err != nil {
		return "", 0, err
	}
	payload := map[string]string{"body": body}
	if id != "" {
		err := c.send(ctx, "PATCH", fmt.Sprintf("%s/repos/%s/%s/issues/comments/%s", g.api, o, r, url.PathEscape(id)), payload, nil)
		if !errors.Is(err, ErrNotFound) {
			return id, 0, err
		}
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := c.send(ctx, "POST", fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", g.api, o, r, number), payload, &created); err != nil {
		return "", 0, err
	}
	return strconv.FormatInt(created.ID, 10), 0, nil
}

func (b *bitbucket) OpenPullRequests(ctx context.Context, repo, branch string) ([]PullRequest, error) {
	path, err := b.repoPath(repo)
	if err != nil {
		return nil, err
	}
	out := []PullRequest{}
	start := 0
	for range maxPullPages {
		var page struct {
			Values []struct {
				ID     int    `json:"id"`
				Title  string `json:"title"`
				Draft  bool   `json:"draft"` // Bitbucket 8.18 and later; false before
				Author struct {
					User struct {
						Name string `json:"name"`
						Slug string `json:"slug"`
						Type string `json:"type"` // NORMAL or SERVICE
					} `json:"user"`
				} `json:"author"`
				FromRef struct {
					DisplayID    string `json:"displayId"`
					LatestCommit string `json:"latestCommit"`
					Repository   struct {
						Slug    string `json:"slug"`
						Project struct {
							Key string `json:"key"`
						} `json:"project"`
					} `json:"repository"`
				} `json:"fromRef"`
				Links struct {
					Self []struct {
						Href string `json:"href"`
					} `json:"self"`
				} `json:"links"`
			} `json:"values"`
			IsLastPage    bool `json:"isLastPage"`
			NextPageStart int  `json:"nextPageStart"`
		}
		q := url.Values{"state": {"OPEN"}, "direction": {"INCOMING"}, "at": {"refs/heads/" + branch}, "limit": {"100"}, "start": {strconv.Itoa(start)}}
		if err := b.get(ctx, b.api(path+"/pull-requests?"+q.Encode()), &page); err != nil {
			return nil, err
		}
		for _, p := range page.Values {
			pr := PullRequest{
				Number: p.ID, Title: p.Title, Draft: p.Draft, Author: p.Author.User.Name,
				AuthorIsBot: p.Author.User.Type == "SERVICE",
				FromFork:    !strings.EqualFold(p.FromRef.Repository.Project.Key+"/"+p.FromRef.Repository.Slug, repo),
				HeadBranch:  p.FromRef.DisplayID, HeadSHA: p.FromRef.LatestCommit,
			}
			if len(p.Links.Self) > 0 {
				pr.URL = p.Links.Self[0].Href
			}
			out = append(out, pr)
		}
		if page.IsLastPage || page.NextPageStart <= start {
			break
		}
		start = page.NextPageStart
	}
	return out, nil
}

func (b *bitbucket) UpsertPRComment(ctx context.Context, repo string, number int, id string, version int, body string) (string, int, error) {
	path, err := b.repoPath(repo)
	if err != nil {
		return "", 0, err
	}
	comments := b.api(fmt.Sprintf("%s/pull-requests/%d/comments", path, number))
	type comment struct {
		ID      int64 `json:"id"`
		Version int   `json:"version"`
	}
	if id != "" {
		target := comments + "/" + url.PathEscape(id)
		var out comment
		err := b.send(ctx, "PUT", target, map[string]any{"text": body, "version": version}, &out)
		if err != nil && !errors.Is(err, ErrNotFound) {
			// Someone else edited it, so the version moved on. Read it and try once more.
			var current comment
			if b.get(ctx, target, &current) == nil {
				err = b.send(ctx, "PUT", target, map[string]any{"text": body, "version": current.Version}, &out)
			}
		}
		if err == nil {
			return id, out.Version, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return id, version, err
		}
	}
	var created comment
	if err := b.send(ctx, "POST", comments, map[string]string{"text": body}, &created); err != nil {
		return "", 0, err
	}
	return strconv.FormatInt(created.ID, 10), created.Version, nil
}
