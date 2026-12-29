package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/config"
	"aduana/backend/internal/store"
)

// Admins define roles: each is a set of global permissions, plus whether it reaches every
// project. Admin itself is fixed, and admin and user can't be deleted. Who holds a role
// comes from the IdP groups named in ADUANA_ROLE_<ROLE>_SG, shown here as Groups.

type roleView struct {
	Name        string             `json:"name"`
	Label       string             `json:"label"`
	Description string             `json:"description"`
	Permissions []authz.Permission `json:"permissions"`
	AllProjects bool               `json:"allProjects"`
	UserCount   int32              `json:"userCount"`
	Locked      bool               `json:"locked"`    // Admin: can't be changed
	Permanent   bool               `json:"permanent"` // Admin and user: can't be deleted
	EnvVar      string             `json:"envVar"`    // Names the IdP groups that grant the role
	Groups      []string           `json:"groups"`    // From EnvVar; empty when nobody can get the role
}

func (s *Server) viewRole(r store.Role, users int32) roleView {
	groups := s.cfg.OIDC.RoleGroups[r.Name]
	if groups == nil {
		groups = []string{}
	}
	return roleView{
		EnvVar: config.RoleEnv(r.Name), Groups: groups,
		Name: r.Name, Label: r.Label, Description: r.Description,
		Permissions: authz.RolePermissions(r), AllProjects: authz.RoleReachesAll(r), UserCount: users,
		Locked:    authz.Role(r.Name) == authz.RoleAdmin,
		Permanent: authz.Role(r.Name) == authz.RoleAdmin || authz.Role(r.Name) == authz.RoleUser,
	}
}

func (s *Server) listRoles(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListRoles(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]roleView, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.viewRole(store.Role{Name: row.Name, Label: row.Label, Description: row.Description,
			Permissions: row.Permissions, AllProjects: row.AllProjects}, row.UserCount))
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": out})
}

type roleRequest struct {
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Permissions []string `json:"permissions"`
	AllProjects bool     `json:"allProjects"`
}

// clean checks the request and puts its permissions in catalog order.
func (req roleRequest) clean() (roleRequest, error) {
	req.Label = strings.TrimSpace(req.Label)
	if req.Label == "" || len(req.Label) > 64 {
		return req, badRequest("enter a role name of up to 64 characters")
	}
	req.Description = strings.TrimSpace(req.Description)
	if len(req.Description) > 280 {
		return req, badRequest("keep the description under 280 characters")
	}
	for _, p := range req.Permissions {
		if authz.Reserved(authz.Permission(p)) {
			return req, badRequest(truncate(p, 64) + " belongs to admins alone")
		}
		if !authz.Assignable(p) {
			return req, badRequest("unknown role permission: " + truncate(p, 64))
		}
	}
	perms := []string{}
	for _, d := range authz.Catalog {
		if slices.Contains(req.Permissions, string(d.Name)) {
			perms = append(perms, string(d.Name))
		}
	}
	req.Permissions = perms
	return req, nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// roleSlug turns a label into the role's fixed name.
func roleSlug(label string) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(label), "-"), "-")
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	return slug
}

func (s *Server) createRole(w http.ResponseWriter, r *http.Request) {
	var req roleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req, err := req.clean()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	name := roleSlug(req.Label)
	if name == "" {
		s.fail(w, r, badRequest("give the role a name with letters or digits"))
		return
	}
	ctx := r.Context()
	var row store.Role
	ev := audit.Event{Action: "role.create", TargetType: "role", TargetID: name, Changes: map[string]any{
		"label": req.Label, "description": req.Description, "permissions": req.Permissions, "allProjects": req.AllProjects,
	}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		var err error
		row, err = q.CreateRole(ctx, store.CreateRoleParams{Name: name, Label: req.Label, Description: req.Description,
			Permissions: req.Permissions, AllProjects: req.AllProjects})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, s.viewRole(row, 0))
}

func (s *Server) updateRole(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "roleName")
	if authz.Role(name) == authz.RoleAdmin {
		s.fail(w, r, conflict("the admin role always holds everything"))
		return
	}
	var req roleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req, err := req.clean()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var row store.Role
	ev := audit.Event{Action: "role.update", TargetType: "role", TargetID: name}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		before, err := q.GetRole(ctx, name)
		if err != nil {
			return err
		}
		row, err = q.UpdateRole(ctx, store.UpdateRoleParams{Name: name, Label: req.Label, Description: req.Description,
			Permissions: req.Permissions, AllProjects: req.AllProjects})
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{
			"before": map[string]any{"label": before.Label, "description": before.Description,
				"permissions": authz.RolePermissions(before), "allProjects": before.AllProjects},
			"after": map[string]any{"label": row.Label, "description": row.Description,
				"permissions": authz.RolePermissions(row), "allProjects": row.AllProjects},
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	users, err := s.q.CountRoleUsers(ctx, &name)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.viewRole(row, int32(users)))
}

func (s *Server) deleteRole(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "roleName")
	if authz.Role(name) == authz.RoleAdmin || authz.Role(name) == authz.RoleUser {
		s.fail(w, r, conflict("the admin and user roles can't be deleted"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "role.delete", TargetType: "role", TargetID: name}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		row, err := q.GetRole(ctx, name)
		if err != nil {
			return err
		}
		users, err := q.CountRoleUsers(ctx, &name)
		if err != nil {
			return err
		}
		// Holders are left with no role, so they're signed out until their groups map
		// to another one.
		if err := q.DeleteRoleSessions(ctx, &name); err != nil {
			return err
		}
		ev.Changes = map[string]any{"label": row.Label, "permissions": authz.RolePermissions(row), "allProjects": row.AllProjects,
			"holders": users}
		_, err = q.DeleteRole(ctx, name)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CheckRoleGroups warns about ADUANA_ROLE_<ROLE>_SG variables naming a role that doesn't
// exist. Sign-in ignores them, and the role can still be created later.
func (s *Server) CheckRoleGroups(ctx context.Context) {
	for name := range s.cfg.OIDC.RoleGroups {
		if _, err := s.q.GetRole(ctx, name); errors.Is(err, pgx.ErrNoRows) {
			slog.WarnContext(ctx, "no such role; its groups grant nothing until it's created", "variable", config.RoleEnv(name), "role", name)
		} else if err != nil {
			slog.ErrorContext(ctx, "checking role groups", "error", err)
			return
		}
	}
}
