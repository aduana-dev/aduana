package gitprovider

import (
	"context"
	"fmt"
	"net/url"
)

// Check states, as aduana reads them from any provider.
const (
	CheckPending = "pending"
	CheckSuccess = "success"
	CheckFailure = "failure"
)

// Check is one CI result reported on a commit: a commit status, a Bitbucket build status,
// or a GitHub check run.
type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
}

// CIState is what a commit's checks add up to.
type CIState string

const (
	CINone    CIState = "none" // Nothing reported yet
	CIPending CIState = "pending"
	CISuccess CIState = "success"
	CIFailure CIState = "failure"
)

// Summarize adds checks up: one failure fails the commit, then anything still running
// keeps it pending. A commit with no checks at all has nothing to pass.
func Summarize(checks []Check) CIState {
	if len(checks) == 0 {
		return CINone
	}
	state := CISuccess
	for _, c := range checks {
		switch c.State {
		case CheckFailure:
			return CIFailure
		case CheckSuccess:
		default:
			state = CIPending
		}
	}
	return state
}

// Bitbucket Data Center 9.4 has no current resource that lists all build statuses of a
// commit: the repository-scoped .../commits/{id}/builds reads one status by key. The
// resource deprecated in 7.14 still lists them, newest first, capped at the latest 100.
func (b *bitbucket) CommitChecks(ctx context.Context, repo, commit string) ([]Check, error) {
	if _, err := b.repoPath(repo); err != nil {
		return nil, err
	}
	var out struct {
		Values []struct {
			Key   string `json:"key"`
			Name  string `json:"name"`
			State string `json:"state"`
			URL   string `json:"url"`
		} `json:"values"`
	}
	q := url.Values{"limit": {"100"}, "orderBy": {"NEWEST"}}
	if err := b.get(ctx, b.base+"/rest/build-status/latest/commits/"+url.PathEscape(commit)+"?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	checks := []Check{}
	seen := map[string]bool{} // A key reported again counts once, at its newest state.
	for _, v := range out.Values {
		if seen[v.Key] {
			continue
		}
		seen[v.Key] = true
		name := v.Name
		if name == "" {
			name = v.Key
		}
		state := CheckPending // INPROGRESS and UNKNOWN
		switch v.State {
		case "SUCCESSFUL":
			state = CheckSuccess
		case "FAILED", "CANCELLED":
			state = CheckFailure
		}
		checks = append(checks, Check{Name: name, State: state, URL: v.URL})
	}
	return checks, nil
}

// GitHub reports CI two ways: commit statuses, and check runs, which GitHub Actions uses.
// Both count.
func (g *github) CommitChecks(ctx context.Context, repo, commit string) ([]Check, error) {
	o, r, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	c, err := g.forRepo(ctx, o, r)
	if err != nil {
		return nil, err
	}
	base := fmt.Sprintf("%s/repos/%s/%s/commits/%s", g.api, o, r, url.PathEscape(commit))
	// The combined status reports "pending" when there are no statuses at all, so only the
	// list of statuses, already one per context, is read.
	var combined struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			TargetURL string `json:"target_url"`
		} `json:"statuses"`
	}
	if err := c.get(ctx, base+"/status?per_page=100", &combined); err != nil {
		return nil, err
	}
	checks := []Check{}
	for _, s := range combined.Statuses {
		state := CheckPending
		switch s.State {
		case "success":
			state = CheckSuccess
		case "failure", "error":
			state = CheckFailure
		}
		checks = append(checks, Check{Name: s.Context, State: state, URL: s.TargetURL})
	}
	var runs struct {
		CheckRuns []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			HTMLURL    string `json:"html_url"`
		} `json:"check_runs"`
	}
	// filter=latest, the default, keeps the newest run of each name.
	if err := c.get(ctx, base+"/check-runs?per_page=100&filter=latest", &runs); err != nil {
		return nil, err
	}
	for _, c := range runs.CheckRuns {
		state := CheckPending
		if c.Status == "completed" {
			switch c.Conclusion {
			case "success", "neutral", "skipped":
				state = CheckSuccess
			default:
				state = CheckFailure
			}
		}
		checks = append(checks, Check{Name: c.Name, State: state, URL: c.HTMLURL})
	}
	return checks, nil
}
