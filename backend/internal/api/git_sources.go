package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/store"
)

// Git sources are the Git connections as people adding a repo app see them: which server,
// and the projects and repos it can read, to pick from rather than paste a clone URL.
// They're listed per environment to whoever may add apps there, and per template to its
// managers, and never carry secrets.

type gitSource struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Server   string `json:"server"` // The host people know, such as github.com
	// AuthMethod is "app", "token" or "none". Without signing in, repos can't be listed,
	// so the repo is typed in.
	AuthMethod    string   `json:"authMethod"`
	AllowedOwners []string `json:"allowedOwners"`
}

func (s *Server) listGitSources(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListGitConnections(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]gitSource, len(rows))
	for i, c := range rows {
		method := "token"
		switch {
		case c.Anonymous:
			method = "none"
		case c.GithubAppID != nil:
			method = "app"
		}
		out[i] = gitSource{ID: c.ID.String(), Name: c.Name, Provider: c.Provider, Server: serverHost(c.BaseUrl), AuthMethod: method, AllowedOwners: c.AllowedOwners}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": out})
}

// serverHost is a connection's server as people know it: github.com for its API.
func serverHost(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	return strings.TrimPrefix(u.Host, "api.")
}

// gitSourceProvider opens the connection named in the path.
func (s *Server) gitSourceProvider(r *http.Request) (store.GitConnection, gitprovider.Provider, error) {
	id, err := pathUUID(r, "connectionID")
	if err != nil {
		return store.GitConnection{}, nil, err
	}
	c, err := s.q.GetGitConnection(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil, errNotFound
	}
	if err != nil {
		return c, nil, err
	}
	p, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
	return c, p, err
}

// gitListTimeout bounds a listing, which may page through many repos.
const gitListTimeout = 30 * time.Second

func (s *Server) gitListFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	slog.WarnContext(r.Context(), "git: listing "+what, "error", err)
	writeError(w, http.StatusBadGateway, "git_unavailable", "We couldn't list "+what+": "+gitTrouble(err)+".")
}

// listGitSourceOwners lists the projects (Bitbucket) or users and organizations (GitHub)
// the connection can see, within those it allows.
func (s *Server) listGitSourceOwners(w http.ResponseWriter, r *http.Request) {
	c, p, err := s.gitSourceProvider(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitListTimeout)
	defer cancel()
	owners, err := p.Owners(ctx)
	if err != nil {
		s.gitListFailed(w, r, "projects", err)
		return
	}
	owners = slices.DeleteFunc(owners, func(o gitprovider.Owner) bool { return !gitprovider.OwnerAllowed(c.AllowedOwners, o.Key+"/x") })
	writeJSON(w, http.StatusOK, map[string]any{"owners": owners})
}

// listGitSourceRepos lists the repos the connection can read, under ?owner= when given,
// within the owners it allows. With ?limit=, it returns only that many, most recently
// pushed first, whose name holds ?q=: a GitHub App then searches rather than listing
// every repo it can read.
func (s *Server) listGitSourceRepos(w http.ResponseWriter, r *http.Request) {
	c, p, err := s.gitSourceProvider(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	query := r.URL.Query()
	owner := strings.TrimSpace(query.Get("owner"))
	if owner != "" && !gitprovider.OwnerAllowed(c.AllowedOwners, owner+"/x") {
		s.fail(w, r, badRequest(owner+" isn't allowed on "+c.Name))
		return
	}
	limit := 0
	if raw := query.Get("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > maxRepoSearch {
			s.fail(w, r, badRequest(fmt.Sprintf("limit must be between 1 and %d", maxRepoSearch)))
			return
		}
	}
	allowed := func(path string) bool { return gitprovider.OwnerAllowed(c.AllowedOwners, path) }
	ctx, cancel := context.WithTimeout(r.Context(), gitListTimeout)
	defer cancel()
	var repos []gitprovider.RepoRef
	if limit > 0 {
		rq := gitprovider.RepoQuery{Owner: owner, Text: query.Get("q"), Limit: limit, Allow: allowed}
		if searcher, ok := p.(gitprovider.RepoSearcher); ok {
			repos, err = searcher.SearchRepos(ctx, rq)
		} else if repos, err = p.Repos(ctx, owner); err == nil {
			repos = gitprovider.FilterRepos(repos, rq)
		}
	} else if repos, err = p.Repos(ctx, owner); err == nil {
		repos = slices.DeleteFunc(repos, func(rr gitprovider.RepoRef) bool { return !allowed(rr.Path) })
		slices.SortFunc(repos, func(a, b gitprovider.RepoRef) int {
			return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
		})
	}
	if err != nil {
		s.gitListFailed(w, r, "repos", err)
		return
	}
	for i := range repos {
		repos[i].URL = gitprovider.WebURL(c.Provider, c.BaseUrl, repos[i].Path)
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// checkGitSourceDockerfile says whether a branch holds a Dockerfile, so the New app dialog
// can offer the build method that fits. An empty branch is the repo's default one.
func (s *Server) checkGitSourceDockerfile(w http.ResponseWriter, r *http.Request) {
	c, p, err := s.gitSourceProvider(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	repo, branch := strings.TrimSpace(q.Get("repo")), strings.TrimSpace(q.Get("branch"))
	if !repoPathPattern.MatchString(repo) {
		if repo, err = gitprovider.RepoFromURL(c.Provider, c.BaseUrl, repo); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
	}
	if !gitprovider.OwnerAllowed(c.AllowedOwners, repo) {
		s.fail(w, r, badRequest(gitprovider.OwnerOf(repo)+" isn't allowed on "+c.Name))
		return
	}
	file, err := cleanDockerfile(q.Get("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitListTimeout)
	defer cancel()
	if branch == "" {
		info, err := p.Repo(ctx, repo)
		if err != nil {
			s.gitListFailed(w, r, "the repo", err)
			return
		}
		branch = info.DefaultBranch
	}
	found, err := p.HasFile(ctx, repo, branch, file)
	if err != nil {
		s.gitListFailed(w, r, "the repo's files", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"dockerfile": found})
}

// maxRepoSearch is the most repos one search returns.
const maxRepoSearch = 50

// A template's managers pick its repos from the same lists. A template isn't tied to a
// project, so these check that the caller manages it instead.

func (s *Server) listTemplateGitSources(w http.ResponseWriter, r *http.Request) {
	if _, err := s.managedTemplate(r); err != nil {
		s.fail(w, r, err)
		return
	}
	s.listGitSources(w, r)
}

func (s *Server) listTemplateGitSourceOwners(w http.ResponseWriter, r *http.Request) {
	if _, err := s.managedTemplate(r); err != nil {
		s.fail(w, r, err)
		return
	}
	s.listGitSourceOwners(w, r)
}

func (s *Server) listTemplateGitSourceRepos(w http.ResponseWriter, r *http.Request) {
	if _, err := s.managedTemplate(r); err != nil {
		s.fail(w, r, err)
		return
	}
	s.listGitSourceRepos(w, r)
}

// repoPathPattern is a repo picked from a listing, as PROJECT/name. Bitbucket's personal
// projects start with ~.
var repoPathPattern = regexp.MustCompile(`^~?[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
