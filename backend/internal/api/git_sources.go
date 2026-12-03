package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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

func (s *Server) gitListFailed(w http.ResponseWriter, what string, err error) {
	writeError(w, http.StatusBadGateway, "git_unavailable", "We couldn't list "+what+": "+describeGitError(err))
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
		s.gitListFailed(w, "projects", err)
		return
	}
	owners = slices.DeleteFunc(owners, func(o gitprovider.Owner) bool { return !gitprovider.OwnerAllowed(c.AllowedOwners, o.Key+"/x") })
	writeJSON(w, http.StatusOK, map[string]any{"owners": owners})
}

// listGitSourceRepos lists the repos the connection can read, under ?owner= when given,
// within the owners it allows.
func (s *Server) listGitSourceRepos(w http.ResponseWriter, r *http.Request) {
	c, p, err := s.gitSourceProvider(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	owner := strings.TrimSpace(r.URL.Query().Get("owner"))
	if owner != "" && !gitprovider.OwnerAllowed(c.AllowedOwners, owner+"/x") {
		s.fail(w, r, badRequest(owner+" isn't allowed on "+c.Name))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitListTimeout)
	defer cancel()
	repos, err := p.Repos(ctx, owner)
	if err != nil {
		s.gitListFailed(w, "repos", err)
		return
	}
	repos = slices.DeleteFunc(repos, func(rr gitprovider.RepoRef) bool { return !gitprovider.OwnerAllowed(c.AllowedOwners, rr.Path) })
	for i := range repos {
		repos[i].URL = gitprovider.WebURL(c.Provider, c.BaseUrl, repos[i].Path)
	}
	slices.SortFunc(repos, func(a, b gitprovider.RepoRef) int {
		return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
	})
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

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
