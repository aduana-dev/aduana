package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

type nameRequest struct {
	Name string `json:"name"`
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return "", badRequest("use a name of 1 to 64 characters")
	}
	return name, nil
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	eff, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	rows, err := s.q.ListProjects(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	user := sessionFrom(ctx).UserID
	favorites, err := s.q.ListFavoriteProjects(ctx, user)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// Only the projects this person can see are read, so the cost follows what they work
	// on, not the size of the installation.
	ids := make([]uuid.UUID, 0, len(rows))
	for _, p := range rows {
		if eff.CanSee(p.ID) {
			ids = append(ids, p.ID)
		}
	}
	// ?overview=false leaves out the environments, apps and last activity, for callers
	// that only need the projects' names, as MCP tools do to find one.
	var activity []store.ProjectsLastActivityRow
	var overview []store.ProjectsOverviewRow
	if r.URL.Query().Get("overview") != "false" {
		if activity, err = s.q.ProjectsLastActivity(ctx, ids); err != nil {
			s.internal(w, r, err)
			return
		}
		if overview, err = s.q.ProjectsOverview(ctx, ids); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	starred := map[uuid.UUID]bool{}
	for _, id := range favorites {
		starred[id] = true
	}
	last := map[uuid.UUID]time.Time{}
	for _, a := range activity {
		last[a.ProjectID] = a.LastActivity
	}
	envs := map[uuid.UUID][]*projectEnvironment{}
	byID := map[uuid.UUID]*projectEnvironment{}
	for _, row := range overview {
		e := byID[row.EnvironmentID]
		if e == nil {
			e = &projectEnvironment{ID: row.EnvironmentID, Name: row.EnvironmentName, Production: row.Production, Apps: []projectApp{}}
			byID[row.EnvironmentID] = e
			envs[row.ProjectID] = append(envs[row.ProjectID], e)
		}
		if row.AppID == nil {
			continue
		}
		app := projectApp{ID: *row.AppID, Name: *row.AppName, Image: row.Image, FromRepo: row.FromRepo, Tech: row.Tech, State: appState(row)}
		e.Apps = append(e.Apps, app)
		if app.State == "online" {
			e.Online++
		}
	}
	visible := make([]projectView, 0, len(rows))
	for i := range rows {
		p := rows[i]
		if !eff.CanSee(p.ID) {
			continue
		}
		v := projectView{Project: p, Favorite: starred[p.ID], LastActivity: p.CreatedAt, Environments: []*projectEnvironment{}}
		if t, ok := last[p.ID]; ok {
			v.LastActivity = t
		}
		for _, e := range envs[p.ID] {
			if eff.SeesEnvironment(p.ID, e.Name) {
				v.Environments = append(v.Environments, e)
			}
		}
		visible = append(visible, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": visible})
}

// The projects page shows each project's apps by environment, with how many are online.
type projectView struct {
	store.Project
	Favorite     bool                  `json:"favorite"`
	LastActivity time.Time             `json:"lastActivity"`
	Environments []*projectEnvironment `json:"environments"`
}

type projectEnvironment struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Online int       `json:"online"`
	// Production is set on the prod environment.
	Production bool         `json:"production"`
	Apps       []projectApp `json:"apps"`
}

type projectApp struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	Image    string    `json:"image"`
	FromRepo bool      `json:"fromRepo"`
	Tech     string    `json:"tech,omitempty"` // What its image runs, such as laravel, once a scan has told
	State    string    `json:"state"`          // online, deploying, failing, or new
}

func appState(row store.ProjectsOverviewRow) string {
	switch {
	case row.DeployedRevision == nil:
		return "new"
	case row.DeployStatus == "failed" || (row.Phase != nil && *row.Phase == "degraded"):
		return "failing"
	case row.Phase != nil && *row.Phase == "healthy":
		return "online"
	}
	return "deploying"
}

// setFavorite stars or unstars a project for the person asking.
func (s *Server) setFavorite(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "projectID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	user := sessionFrom(ctx).UserID
	star := r.Method == http.MethodPut
	action := "project.favorite"
	if !star {
		action = "project.unfavorite"
	}
	ev := audit.Event{Action: action, TargetType: "project", TargetID: id.String(), ProjectID: &id}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.GetProject(ctx, id); err != nil {
			return err
		}
		if star {
			return q.AddFavoriteProject(ctx, store.AddFavoriteProjectParams{UserID: user, ProjectID: id})
		}
		return q.RemoveFavoriteProject(ctx, store.RemoveFavoriteProjectParams{UserID: user, ProjectID: id})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

// slugify keeps slugs short: a namespace is <project>-<environment>, at most 63 characters.
func slugify(name string) string {
	s := strings.Trim(slugPattern.ReplaceAllString(strings.ToLower(name), "-"), "-")
	return strings.TrimRight(truncate(s, 40), "-")
}

type createProjectRequest struct {
	Name string `json:"name"`
	// TeamID is a team of the creator's that works on the project from the start.
	TeamID *uuid.UUID `json:"teamId,omitempty"`
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var req createProjectRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := cleanName(req.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	slug := slugify(name)
	if slug == "" || (slug[0] >= '0' && slug[0] <= '9') {
		s.fail(w, r, badRequest("start the name with a letter"))
		return
	}
	ctx := r.Context()
	creator := sessionFrom(ctx).UserID
	if req.TeamID != nil {
		eff, err := authz.Load(ctx, s.q, creator)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if !eff.InTeam(*req.TeamID) && !eff.Can(authz.TeamManage, nil) {
			s.fail(w, r, forbidden("you can only give the project to a team you're in"))
			return
		}
	}
	var p store.Project
	changes := map[string]any{"name": name, "slug": slug}
	if req.TeamID != nil {
		changes["teamId"] = *req.TeamID
	}
	ev := audit.Event{Action: "project.create", TargetType: "project", TargetID: slug, Changes: changes}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		p, err = q.CreateProject(ctx, store.CreateProjectParams{Name: name, Slug: slug, CreatedBy: &creator})
		if err != nil {
			return err
		}
		id := p.ID
		ev.TargetID, ev.ProjectID = id.String(), &id
		if req.TeamID != nil {
			if _, err := q.GetTeam(ctx, *req.TeamID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return badRequest("that team no longer exists")
				}
				return err
			}
			_, err = q.AddProjectTeam(ctx, store.AddProjectTeamParams{ProjectID: id, TeamID: *req.TeamID})
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "projectID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "project.delete", TargetType: "project", TargetID: id.String(), ProjectID: &id}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		p, err := q.GetProject(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": p.Name, "slug": p.Slug}
		return q.DeleteProject(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
