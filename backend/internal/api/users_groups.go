package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"ek8s/backend/internal/audit"
	"ek8s/backend/internal/authz"
	"ek8s/backend/internal/store"
)

var errLastAdmin = conflict("this would leave no active member in the Admin group")

// ensureAdminRemains refuses a change that would take userID out of the Admin group's
// active members when no one else is left. It locks the group row, so two concurrent
// removals can't each see the other as the survivor. groupID may be any group.
func ensureAdminRemains(ctx context.Context, q *store.Queries, groupID, userID uuid.UUID) error {
	admin, err := q.GetAdminGroupForUpdate(ctx)
	if err != nil {
		return err
	}
	if groupID != admin.ID {
		return nil
	}
	isMember, err := q.IsGroupMember(ctx, store.IsGroupMemberParams{GroupID: admin.ID, UserID: userID})
	if err != nil || !isMember {
		return err
	}
	others, err := q.CountActiveMembersExcept(ctx, store.CountActiveMembersExceptParams{GroupID: admin.ID, ID: userID})
	if err != nil {
		return err
	}
	if others == 0 {
		return errLastAdmin
	}
	return nil
}

func (s *Server) listPermissions(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"permissions": authz.Catalog})
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": rows})
}

type updateUserRequest struct {
	Disabled *bool `json:"disabled"`
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req updateUserRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Disabled == nil {
		s.fail(w, r, badRequest("nothing to change"))
		return
	}
	if *req.Disabled && id == sessionFrom(r.Context()).UserID {
		s.fail(w, r, conflict("you can't disable your own account"))
		return
	}
	ctx := r.Context()
	action := "user.enable"
	if *req.Disabled {
		action = "user.disable"
	}
	ev := audit.Event{Action: action, TargetType: "user", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		admin, err := q.GetAdminGroupForUpdate(ctx)
		if err != nil {
			return err
		}
		u, err := q.GetUser(ctx, id)
		if err != nil {
			return err
		}
		var at *time.Time
		if *req.Disabled {
			if err := ensureAdminRemains(ctx, q, admin.ID, id); err != nil {
				return err
			}
			now := time.Now()
			at = &now
			if err := q.DeleteUserSessions(ctx, id); err != nil {
				return err
			}
		}
		ev.Changes = map[string]any{"email": u.Email, "disabled": *req.Disabled}
		return q.SetUserDisabled(ctx, store.SetUserDisabledParams{ID: id, DisabledAt: at})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListGroups(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": rows})
}

func (s *Server) getGroup(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	g, err := s.q.GetGroup(ctx, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	perms, err1 := s.q.ListGroupPermissions(ctx, id)
	scopes, err2 := s.q.ListGroupScopes(ctx, id)
	members, err3 := s.q.ListGroupMembers(ctx, id)
	if err := errors.Join(err1, err2, err3); err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"group": g, "permissions": perms, "projectIds": scopes, "members": members})
}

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

func (s *Server) createGroup(w http.ResponseWriter, r *http.Request) {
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
	creator := sessionFrom(ctx).UserID
	var g store.Group
	ev := audit.Event{Action: "group.create", TargetType: "group", TargetID: name, Changes: map[string]any{"name": name}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		g, err = q.CreateGroup(ctx, store.CreateGroupParams{Name: name, CreatedBy: &creator})
		if err == nil {
			ev.TargetID = g.ID.String()
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, g)
}

func (s *Server) renameGroup(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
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
	ev := audit.Event{Action: "group.rename", TargetType: "group", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		g, err := q.GetGroupForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if g.IsSystem {
			return conflict("default groups can't be renamed")
		}
		ev.Changes = map[string]any{"before": g.Name, "after": name}
		return q.RenameGroup(ctx, store.RenameGroupParams{ID: id, Name: name})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "group.delete", TargetType: "group", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		g, err := q.GetGroupForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if g.IsSystem {
			return conflict("default groups can't be deleted")
		}
		ev.Changes = map[string]any{"name": g.Name}
		return q.DeleteGroup(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type permissionsRequest struct {
	Permissions []string `json:"permissions"`
}

func (s *Server) setGroupPermissions(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req permissionsRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	seen := map[string]bool{}
	for _, p := range req.Permissions {
		if !authz.Known(p) {
			s.fail(w, r, badRequest("unknown permission: "+truncate(p, 64)))
			return
		}
		seen[p] = true
	}
	ctx := r.Context()
	ev := audit.Event{Action: "group.permissions_update", TargetType: "group", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		g, err := q.GetGroupForUpdate(ctx, id)
		if err != nil {
			return err
		}
		if g.IsSystem && g.Name == "Admin" && (!seen[string(authz.GroupManage)] || !seen[string(authz.UserManage)]) {
			return conflict("the Admin group must keep group:manage and user:manage")
		}
		before, err := q.ListGroupPermissions(ctx, id)
		if err != nil {
			return err
		}
		if err := q.ClearGroupPermissions(ctx, id); err != nil {
			return err
		}
		after := make([]string, 0, len(seen))
		for p := range seen {
			if err := q.AddGroupPermission(ctx, store.AddGroupPermissionParams{GroupID: id, Permission: p}); err != nil {
				return err
			}
			after = append(after, p)
		}
		ev.Changes = map[string]any{"group": g.Name, "before": before, "after": after}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type scopeRequest struct {
	AllProjects bool        `json:"allProjects"`
	ProjectIDs  []uuid.UUID `json:"projectIds"`
}

func (s *Server) setGroupScope(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req scopeRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "group.scope_update", TargetType: "group", TargetID: id.String(),
		Changes: map[string]any{"allProjects": req.AllProjects, "projectIds": req.ProjectIDs}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if _, err := q.GetGroupForUpdate(ctx, id); err != nil {
			return err
		}
		if err := q.ClearGroupScopes(ctx, id); err != nil {
			return err
		}
		if !req.AllProjects {
			for _, p := range req.ProjectIDs {
				if _, err := q.GetProject(ctx, p); err != nil {
					return badRequest("one of those projects no longer exists")
				}
				if err := q.AddGroupScope(ctx, store.AddGroupScopeParams{GroupID: id, ProjectID: p}); err != nil {
					return err
				}
			}
		}
		return q.SetGroupAllProjects(ctx, store.SetGroupAllProjectsParams{ID: id, AllProjects: req.AllProjects})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type memberRequest struct {
	UserID uuid.UUID `json:"userId"`
}

func (s *Server) addGroupMember(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req memberRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "group.member_add", TargetType: "group", TargetID: id.String(), Changes: map[string]any{"userId": req.UserID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if _, err := q.GetUser(ctx, req.UserID); err != nil {
			return err
		}
		if _, err := q.GetGroupForUpdate(ctx, id); err != nil {
			return err
		}
		return q.AddGroupMember(ctx, store.AddGroupMemberParams{GroupID: id, UserID: req.UserID, Source: "manual"})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeGroupMember(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "groupID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	userID, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "group.member_remove", TargetType: "group", TargetID: id.String(), Changes: map[string]any{"userId": userID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := ensureAdminRemains(ctx, q, id, userID); err != nil {
			return err
		}
		n, err := q.RemoveGroupMember(ctx, store.RemoveGroupMemberParams{GroupID: id, UserID: userID})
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

func (s *Server) listOIDCMappings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListOIDCMappings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mappings": rows})
}

type mappingRequest struct {
	ClaimValue string    `json:"claimValue"`
	GroupID    uuid.UUID `json:"groupId"`
}

func (s *Server) createOIDCMapping(w http.ResponseWriter, r *http.Request) {
	var req mappingRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	claim := strings.TrimSpace(req.ClaimValue)
	if claim == "" || len(claim) > 256 {
		s.fail(w, r, badRequest("enter the IdP group name"))
		return
	}
	ctx := r.Context()
	var m store.OidcGroupMapping
	ev := audit.Event{Action: "oidc_mapping.create", TargetType: "oidc_mapping", TargetID: claim,
		Changes: map[string]any{"claimValue": claim, "groupId": req.GroupID}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if _, err := q.GetGroup(ctx, req.GroupID); err != nil {
			return err
		}
		var err error
		m, err = q.CreateOIDCMapping(ctx, store.CreateOIDCMappingParams{ClaimValue: claim, GroupID: req.GroupID})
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

func (s *Server) deleteOIDCMapping(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "mappingID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "oidc_mapping.delete", TargetType: "oidc_mapping", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		n, err := q.DeleteOIDCMapping(ctx, id)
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
	visible := make([]store.Project, 0, len(rows))
	for i := range rows {
		if eff.Can(authz.ProjectRead, &rows[i].ID) {
			visible = append(visible, rows[i])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": visible})
}

var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

// slugify keeps slugs short: a namespace is <project>-<environment>, at most 63 characters.
func slugify(name string) string {
	s := strings.Trim(slugPattern.ReplaceAllString(strings.ToLower(name), "-"), "-")
	return strings.TrimRight(truncate(s, 40), "-")
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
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
	slug := slugify(name)
	if slug == "" || (slug[0] >= '0' && slug[0] <= '9') {
		s.fail(w, r, badRequest("start the name with a letter"))
		return
	}
	ctx := r.Context()
	creator := sessionFrom(ctx).UserID
	var p store.Project
	ev := audit.Event{Action: "project.create", TargetType: "project", TargetID: slug, Changes: map[string]any{"name": name, "slug": slug}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		p, err = q.CreateProject(ctx, store.CreateProjectParams{Name: name, Slug: slug, CreatedBy: &creator})
		if err == nil {
			id := p.ID
			ev.TargetID, ev.ProjectID = id.String(), &id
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

type auditRow struct {
	ID         uuid.UUID       `json:"id"`
	Seq        int64           `json:"seq"`
	OccurredAt time.Time       `json:"occurredAt"`
	ActorType  string          `json:"actorType"`
	ActorID    *uuid.UUID      `json:"actorId"`
	ActorLabel string          `json:"actorLabel"`
	Action     string          `json:"action"`
	TargetType string          `json:"targetType"`
	TargetID   string          `json:"targetId"`
	ProjectID  *uuid.UUID      `json:"projectId"`
	Outcome    string          `json:"outcome"`
	Changes    json.RawMessage `json:"changes"`
	RequestID  string          `json:"requestId"`
	IP         string          `json:"ip"`
	UserAgent  string          `json:"userAgent"`
}

func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func optionalUUID(v string) (*uuid.UUID, error) {
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, badRequest("that filter is not a valid ID")
	}
	return &id, nil
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	actor, err1 := optionalUUID(query.Get("actorId"))
	project, err2 := optionalUUID(query.Get("projectId"))
	if err := errors.Join(err1, err2); err != nil {
		s.fail(w, r, badRequest("that filter is not a valid ID"))
		return
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit < 1 || limit > 200 {
		limit = 50
	}
	var before *int64
	if v, err := strconv.ParseInt(query.Get("before"), 10, 64); err == nil {
		before = &v
	}
	rows, err := s.q.ListAuditEvents(r.Context(), store.ListAuditEventsParams{
		BeforeSeq: before, Action: optional(query.Get("action")), ActorID: actor, ProjectID: project,
		Outcome: optional(query.Get("outcome")), PageSize: int32(limit),
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.internal(w, r, err)
		return
	}
	out := make([]auditRow, len(rows))
	for i, e := range rows {
		out[i] = auditRow{e.ID, e.Seq, e.OccurredAt, e.ActorType, e.ActorID, e.ActorLabel, e.Action, e.TargetType, e.TargetID,
			e.ProjectID, e.Outcome, e.Changes, e.RequestID, e.Ip, e.UserAgent}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

func (s *Server) auditIntegrity(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"integrity": s.jobs.Last()})
}
