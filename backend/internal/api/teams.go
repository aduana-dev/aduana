package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Teams decide who works on which project. A project has teams; each member of a team
// holds their own project permissions in every project of the team, and maintainers
// manage the team. Admin and platform manage every team.

func (s *Server) effective(r *http.Request) (*authz.Effective, error) {
	return authz.Load(r.Context(), s.q, sessionFrom(r.Context()).UserID)
}

// managedTeam reads the team in the URL and checks that the caller manages it.
func (s *Server) managedTeam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := pathUUID(r, "teamID")
	if err != nil {
		s.fail(w, r, err)
		return id, false
	}
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return id, false
	}
	if !eff.ManagesTeam(id) {
		if !eff.InTeam(id) {
			s.fail(w, r, errNotFound)
		} else {
			s.fail(w, r, forbidden("only the team's maintainers can change it"))
		}
		return id, false
	}
	return id, true
}

func cleanProjectPermissions(names []string) ([]string, error) {
	out := []string{}
	for _, p := range names {
		if !authz.ProjectPermission(p) {
			return nil, badRequest("unknown project permission: " + truncate(p, 64))
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *Server) listTeams(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	type teamRow struct {
		store.Team
		MemberCount  int64 `json:"memberCount"`
		ProjectCount int64 `json:"projectCount"`
	}
	out := []teamRow{}
	if eff.Can(authz.TeamManage, nil) {
		rows, err := s.q.ListTeams(ctx)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		for _, t := range rows {
			out = append(out, teamRow{store.Team{ID: t.ID, Name: t.Name, DefaultPermissions: t.DefaultPermissions,
				CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, CreatedBy: t.CreatedBy}, t.MemberCount, t.ProjectCount})
		}
	} else {
		rows, err := s.q.ListUserTeamsDetail(ctx, sessionFrom(ctx).UserID)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		for _, t := range rows {
			out = append(out, teamRow{store.Team{ID: t.ID, Name: t.Name, DefaultPermissions: t.DefaultPermissions,
				CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, CreatedBy: t.CreatedBy}, t.MemberCount, t.ProjectCount})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": out})
}

type teamMemberView struct {
	store.ListTeamMembersRow
	Permissions []authz.ProjectGrant `json:"permissions"`
}

func (s *Server) getTeam(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "teamID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !eff.InTeam(id) && !eff.Can(authz.TeamManage, nil) {
		s.fail(w, r, errNotFound)
		return
	}
	t, err := s.q.GetTeam(ctx, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	members, err1 := s.q.ListTeamMembers(ctx, id)
	perms, err2 := s.q.ListTeamMemberPermissions(ctx, id)
	projects, err3 := s.q.ListTeamProjects(ctx, id)
	if err := errors.Join(err1, err2, err3); err != nil {
		s.internal(w, r, err)
		return
	}
	byUser := map[uuid.UUID][]authz.ProjectGrant{}
	for _, p := range perms {
		byUser[p.UserID] = append(byUser[p.UserID], authz.ProjectGrant{Name: authz.Permission(p.Permission), Environments: p.Environments})
	}
	out := make([]teamMemberView, len(members))
	for i, m := range members {
		out[i] = teamMemberView{m, byUser[m.ID]}
		if out[i].Permissions == nil {
			out[i].Permissions = []authz.ProjectGrant{}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"team": t, "members": out, "projects": projects, "canManage": eff.ManagesTeam(id),
	})
}

type createTeamRequest struct {
	Name               string   `json:"name"`
	DefaultPermissions []string `json:"defaultPermissions"`
}

// createTeam makes a team. Someone without team:manage becomes its first maintainer, so
// they can run it.
func (s *Server) createTeam(w http.ResponseWriter, r *http.Request) {
	var req createTeamRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := cleanName(req.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defaults, err := cleanProjectPermissions(req.DefaultPermissions)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	creator := sessionFrom(ctx).UserID
	join := !eff.Can(authz.TeamManage, nil)
	var t store.Team
	ev := audit.Event{Action: "team.create", TargetType: "team", TargetID: name,
		Changes: map[string]any{"name": name, "defaultPermissions": defaults}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		t, err = q.CreateTeam(ctx, store.CreateTeamParams{Name: name, DefaultPermissions: defaults, CreatedBy: &creator})
		if err != nil {
			return err
		}
		ev.TargetID = t.ID.String()
		if !join {
			return nil
		}
		if _, err := q.AddTeamMember(ctx, store.AddTeamMemberParams{TeamID: t.ID, UserID: creator, Source: "manual", Maintainer: true}); err != nil {
			return err
		}
		return q.SeedMemberPermissions(ctx, store.SeedMemberPermissionsParams{UserID: creator, TeamID: t.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) renameTeam(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedTeam(w, r)
	if !ok {
		return
	}
	var req nameRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := cleanName(req.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "team.rename", TargetType: "team", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		t, err := q.GetTeamForUpdate(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"before": t.Name, "after": name}
		return q.RenameTeam(ctx, store.RenameTeamParams{ID: id, Name: name})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedTeam(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "team.delete", TargetType: "team", TargetID: id.String()}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		t, err := q.GetTeamForUpdate(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": t.Name}
		return q.DeleteTeam(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type teamDefaultsRequest struct {
	Permissions []string `json:"permissions"`
}

func (s *Server) setTeamDefaults(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedTeam(w, r)
	if !ok {
		return
	}
	var req teamDefaultsRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	perms, err := cleanProjectPermissions(req.Permissions)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "team.defaults_update", TargetType: "team", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		t, err := q.GetTeamForUpdate(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"team": t.Name, "before": t.DefaultPermissions, "after": perms}
		return q.SetTeamDefaults(ctx, store.SetTeamDefaultsParams{ID: id, DefaultPermissions: perms})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type memberRequest struct {
	UserID     uuid.UUID `json:"userId"`
	Maintainer bool      `json:"maintainer"`
}

// addTeamMember adds someone with the team's default permissions.
func (s *Server) addTeamMember(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedTeam(w, r)
	if !ok {
		return
	}
	var req memberRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "team.member_add", TargetType: "team", TargetID: id.String(),
		Changes: map[string]any{"userId": req.UserID, "maintainer": req.Maintainer}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if _, err := q.GetUser(ctx, req.UserID); err != nil {
			return err
		}
		if _, err := q.GetTeamForUpdate(ctx, id); err != nil {
			return err
		}
		if _, err := q.GetTeamMember(ctx, store.GetTeamMemberParams{TeamID: id, UserID: req.UserID}); err == nil {
			return conflict("they're already in this team")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err := q.AddTeamMember(ctx, store.AddTeamMemberParams{TeamID: id, UserID: req.UserID, Source: "manual", Maintainer: req.Maintainer}); err != nil {
			return err
		}
		return q.SeedMemberPermissions(ctx, store.SeedMemberPermissionsParams{UserID: req.UserID, TeamID: id})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type memberPermissionsRequest struct {
	Maintainer  bool                 `json:"maintainer"`
	Permissions []authz.ProjectGrant `json:"permissions"`
}

// updateTeamMember replaces one member's permissions in the team.
func (s *Server) updateTeamMember(w http.ResponseWriter, r *http.Request) {
	id, ok := s.managedTeam(w, r)
	if !ok {
		return
	}
	userID, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req memberPermissionsRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	grants := map[authz.Permission][]string{}
	for _, g := range req.Permissions {
		if !authz.ProjectPermission(string(g.Name)) {
			s.fail(w, r, badRequest("unknown project permission: "+truncate(string(g.Name), 64)))
			return
		}
		envs := []string{}
		for _, e := range g.Environments {
			e = strings.TrimSpace(e)
			if err := render.ValidName(e, 22); err != nil {
				s.fail(w, r, badRequest("environment "+truncate(e, 64)+": "+err.Error()))
				return
			}
			if !slices.Contains(envs, e) {
				envs = append(envs, e)
			}
		}
		if len(envs) > 0 && !authz.EnvScoped(g.Name) {
			s.fail(w, r, badRequest(string(g.Name)+" applies to the whole project and can't be limited to environments"))
			return
		}
		slices.Sort(envs)
		grants[g.Name] = envs
	}
	ctx := r.Context()
	ev := audit.Event{Action: "team.member_update", TargetType: "team", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.GetTeamForUpdate(ctx, id); err != nil {
			return err
		}
		if _, err := q.GetTeamMember(ctx, store.GetTeamMemberParams{TeamID: id, UserID: userID}); err != nil {
			return err
		}
		if err := q.SetTeamMaintainer(ctx, store.SetTeamMaintainerParams{TeamID: id, UserID: userID, Maintainer: req.Maintainer}); err != nil {
			return err
		}
		if err := q.ClearMemberPermissions(ctx, store.ClearMemberPermissionsParams{TeamID: id, UserID: userID}); err != nil {
			return err
		}
		after := map[string][]string{}
		for p, envs := range grants {
			if err := q.AddMemberPermission(ctx, store.AddMemberPermissionParams{TeamID: id, UserID: userID, Permission: string(p), Environments: envs}); err != nil {
				return err
			}
			after[string(p)] = envs
		}
		ev.Changes = map[string]any{"userId": userID, "maintainer": req.Maintainer, "permissions": after}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// removeTeamMember takes someone out of a team. Anyone may leave a team themselves.
func (s *Server) removeTeamMember(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "teamID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	userID, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if userID != sessionFrom(r.Context()).UserID {
		if _, ok := s.managedTeam(w, r); !ok {
			return
		}
	}
	ctx := r.Context()
	ev := audit.Event{Action: "team.member_remove", TargetType: "team", TargetID: id.String(), Changes: map[string]any{"userId": userID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.RemoveTeamMember(ctx, store.RemoveTeamMemberParams{TeamID: id, UserID: userID})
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

func (s *Server) listProjectTeams(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListProjectTeams(r.Context(), projectID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": rows})
}

type projectTeamRequest struct {
	TeamID uuid.UUID `json:"teamId"`
}

// addProjectTeam lets a team work on a project. Only a team the caller is in can be
// added, unless they manage every team, so no one hands a project to strangers.
func (s *Server) addProjectTeam(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req projectTeamRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	eff, err := s.effective(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !eff.InTeam(req.TeamID) && !eff.Can(authz.TeamManage, nil) {
		s.fail(w, r, forbidden("you can only add a team you're in"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "project.team_add", TargetType: "project", TargetID: projectID.String(), ProjectID: &projectID,
		Changes: map[string]any{"teamId": req.TeamID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		t, err := q.GetTeam(ctx, req.TeamID)
		if errors.Is(err, pgx.ErrNoRows) {
			return badRequest("that team no longer exists")
		}
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"teamId": t.ID, "team": t.Name}
		_, err = q.AddProjectTeam(ctx, store.AddProjectTeamParams{ProjectID: projectID, TeamID: t.ID})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeProjectTeam(w http.ResponseWriter, r *http.Request) {
	projectID, err := projectIDFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	teamID, err := pathUUID(r, "teamID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "project.team_remove", TargetType: "project", TargetID: projectID.String(), ProjectID: &projectID,
		Changes: map[string]any{"teamId": teamID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.RemoveProjectTeam(ctx, store.RemoveProjectTeamParams{ProjectID: projectID, TeamID: teamID})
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

func cleanClaim(v string) (string, error) {
	claim := strings.TrimSpace(v)
	if claim == "" || len(claim) > 256 {
		return "", badRequest("enter the IdP group name")
	}
	return claim, nil
}

func (s *Server) listOIDCRoleMappings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListOIDCRoleMappings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mappings": rows})
}

type roleMappingRequest struct {
	ClaimValue string `json:"claimValue"`
	Role       string `json:"role"`
}

func (s *Server) createOIDCRoleMapping(w http.ResponseWriter, r *http.Request) {
	var req roleMappingRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	claim, err := cleanClaim(req.ClaimValue)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if req.Role == string(authz.RoleUser) {
		s.fail(w, r, badRequest("everyone not mapped is a user; map the group to another role"))
		return
	}
	if _, err := s.q.GetRole(ctx, req.Role); errors.Is(err, pgx.ErrNoRows) {
		s.fail(w, r, badRequest("unknown role"))
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	var m store.OidcRoleMapping
	ev := audit.Event{Action: "oidc_mapping.create", TargetType: "oidc_mapping", TargetID: claim,
		Changes: map[string]any{"claimValue": claim, "role": req.Role}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		m, err = q.CreateOIDCRoleMapping(ctx, store.CreateOIDCRoleMappingParams{ClaimValue: claim, Role: req.Role})
		if err == nil {
			ev.TargetID = m.ID.String()
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) deleteOIDCRoleMapping(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "mappingID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "oidc_mapping.delete", TargetType: "oidc_mapping", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.DeleteOIDCRoleMapping(ctx, id)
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

func (s *Server) listOIDCTeamMappings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListOIDCTeamMappings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mappings": rows})
}

type teamMappingRequest struct {
	ClaimValue string    `json:"claimValue"`
	TeamID     uuid.UUID `json:"teamId"`
}

func (s *Server) createOIDCTeamMapping(w http.ResponseWriter, r *http.Request) {
	var req teamMappingRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	claim, err := cleanClaim(req.ClaimValue)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var m store.OidcTeamMapping
	ev := audit.Event{Action: "oidc_mapping.create", TargetType: "oidc_mapping", TargetID: claim,
		Changes: map[string]any{"claimValue": claim, "teamId": req.TeamID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.GetTeam(ctx, req.TeamID); err != nil {
			return err
		}
		var err error
		m, err = q.CreateOIDCTeamMapping(ctx, store.CreateOIDCTeamMappingParams{ClaimValue: claim, TeamID: req.TeamID})
		if err == nil {
			ev.TargetID = m.ID.String()
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) deleteOIDCTeamMapping(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "mappingID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "oidc_mapping.delete", TargetType: "oidc_mapping", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.DeleteOIDCTeamMapping(ctx, id)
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
