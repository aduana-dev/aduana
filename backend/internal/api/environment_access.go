package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

// Environment access: an environment may set the permissions a team or one person holds
// in it, replacing what they'd hold there otherwise (see authz). Only environment-scoped
// permissions can be set. A PR environment follows its base environment's access.

type environmentTeamAccess struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	MemberCount int64     `json:"memberCount"`
	// OnProject is set when the team works on the whole project. A team that doesn't
	// reaches only the environments that set its access.
	OnProject bool `json:"onProject"`
	// Permissions is what its members hold here, or null when each holds their own
	// permissions from the team.
	Permissions []authz.Permission `json:"permissions"`
}

type environmentUserAccess struct {
	ID          uuid.UUID          `json:"id"`
	Email       string             `json:"email"`
	DisplayName string             `json:"displayName"`
	Permissions []authz.Permission `json:"permissions"`
}

type environmentAccessView struct {
	Teams []environmentTeamAccess `json:"teams"`
	Users []environmentUserAccess `json:"users"`
}

func (s *Server) environmentAccess(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	onProject, err := s.q.ListProjectTeams(ctx, env.ProjectID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	set, err := s.q.ListEnvironmentAccess(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := environmentAccessView{Teams: []environmentTeamAccess{}, Users: []environmentUserAccess{}}
	for _, t := range onProject {
		out.Teams = append(out.Teams, environmentTeamAccess{ID: t.ID, Name: t.Name, MemberCount: t.MemberCount, OnProject: true})
	}
	for _, a := range set {
		perms := authz.EnvPermissions(a.Permissions)
		if a.UserID != nil {
			out.Users = append(out.Users, environmentUserAccess{ID: *a.UserID, Email: a.Email, DisplayName: a.DisplayName, Permissions: perms})
			continue
		}
		i := slices.IndexFunc(out.Teams, func(t environmentTeamAccess) bool { return t.ID == *a.TeamID })
		if i < 0 {
			out.Teams = append(out.Teams, environmentTeamAccess{ID: *a.TeamID, Name: a.TeamName, MemberCount: a.MemberCount, OnProject: a.OnProject})
			i = len(out.Teams) - 1
		}
		out.Teams[i].Permissions = perms
	}
	writeJSON(w, http.StatusOK, out)
}

type environmentAccessRequest struct {
	Permissions []string `json:"permissions"`
}

// check validates what's asked for, against what was set before. Someone without full
// access to the project may only give permissions they hold in the environment, so
// managing access can't raise their own.
func (req environmentAccessRequest) check(eff *authz.Effective, env store.Environment, previous []string) ([]authz.Permission, error) {
	for _, name := range req.Permissions {
		if !authz.ProjectPermission(name) || !authz.EnvScoped(authz.Permission(name)) {
			return nil, badRequest(fmt.Sprintf("%q can't be set for an environment", name))
		}
	}
	perms := authz.EnvPermissions(req.Permissions)
	for _, p := range perms {
		if !slices.Contains(previous, string(p)) && !eff.CanIn(p, env.ProjectID, env.Name) {
			return nil, forbidden(fmt.Sprintf("you can only give permissions you hold in %s, and you don't hold %s", env.Name, p))
		}
	}
	return perms, nil
}

// accessEnvironment reads the environment a route names, refusing a PR environment.
func (s *Server) accessEnvironment(ctx context.Context, r *http.Request) (store.Environment, error) {
	env, err := s.environmentFrom(r)
	if err != nil {
		return env, err
	}
	pr, err := s.q.IsPREnvironment(ctx, &env.ID)
	if err != nil {
		return env, err
	}
	if pr {
		return env, badRequest("a PR environment has the same access as the environment it copies")
	}
	return env, nil
}

func permissionNames(ps []authz.Permission) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return out
}

func (s *Server) setEnvironmentTeamAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.accessEnvironment(ctx, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	teamID, err := pathUUID(r, "teamID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req environmentAccessRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "environment.access_set", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		t, err := q.GetTeam(ctx, teamID)
		if errors.Is(err, pgx.ErrNoRows) {
			return badRequest("that team no longer exists")
		}
		if err != nil {
			return err
		}
		previous, err := q.GetEnvironmentTeamAccess(ctx, store.GetEnvironmentTeamAccessParams{EnvironmentID: env.ID, TeamID: &teamID})
		had := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !had {
			teams, err := q.ListProjectTeams(ctx, env.ProjectID)
			if err != nil {
				return err
			}
			onProject := slices.ContainsFunc(teams, func(pt store.ListProjectTeamsRow) bool { return pt.ID == teamID })
			// As when adding a team to the project: only one you're in, unless you manage every team.
			if !onProject && !eff.InTeam(teamID) && !eff.Can(authz.TeamManage, nil) {
				return forbidden("you can only add a team you're in")
			}
		}
		perms, err := req.check(eff, env, previous)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"environment": env.Name, "teamId": t.ID, "team": t.Name, "permissions": perms, "previous": previous}
		return q.SetEnvironmentTeamAccess(ctx, store.SetEnvironmentTeamAccessParams{
			EnvironmentID: env.ID, TeamID: &teamID, Permissions: permissionNames(perms), CreatedBy: &by,
		})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeEnvironmentTeamAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.accessEnvironment(ctx, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	teamID, err := pathUUID(r, "teamID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ev := audit.Event{Action: "environment.access_remove", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"environment": env.Name, "teamId": teamID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.DeleteEnvironmentTeamAccess(ctx, store.DeleteEnvironmentTeamAccessParams{EnvironmentID: env.ID, TeamID: &teamID})
		if err == nil && n == 0 {
			return errNotFound
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setEnvironmentUserAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.accessEnvironment(ctx, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	userID, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req environmentAccessRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "environment.access_set", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		u, err := q.GetUser(ctx, userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return badRequest("that person no longer exists")
		}
		if err != nil {
			return err
		}
		previous, err := q.GetEnvironmentUserAccess(ctx, store.GetEnvironmentUserAccessParams{EnvironmentID: env.ID, UserID: &userID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		perms, err := req.check(eff, env, previous)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"environment": env.Name, "userId": u.ID, "email": u.Email, "permissions": perms, "previous": previous}
		return q.SetEnvironmentUserAccess(ctx, store.SetEnvironmentUserAccessParams{
			EnvironmentID: env.ID, UserID: &userID, Permissions: permissionNames(perms), CreatedBy: &by,
		})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeEnvironmentUserAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	env, err := s.accessEnvironment(ctx, r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	userID, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ev := audit.Event{Action: "environment.access_remove", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"environment": env.Name, "userId": userID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.DeleteEnvironmentUserAccess(ctx, store.DeleteEnvironmentUserAccessParams{EnvironmentID: env.ID, UserID: &userID})
		if err == nil && n == 0 {
			return errNotFound
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
