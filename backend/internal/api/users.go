package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/store"
)

var errLastAdmin = conflict("this would leave no active admin")

// ensureAdminRemains refuses a change that would take userID out of the active admins
// when no one else is left. It locks the other admins' rows, so two concurrent changes
// can't each count the other as the survivor.
func ensureAdminRemains(ctx context.Context, q *store.Queries, userID uuid.UUID) error {
	u, err := q.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if u.Role != string(authz.RoleAdmin) || u.DisabledAt != nil {
		return nil
	}
	others, err := q.LockOtherActiveAdmins(ctx, userID)
	if err != nil {
		return err
	}
	if len(others) == 0 {
		return errLastAdmin
	}
	return nil
}

// listPermissions describes the catalog, for the team and role pages.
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

// userDirectory lists active people by name only, so team maintainers can add members
// without seeing the user admin page.
func (s *Server) userDirectory(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.UserDirectory(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": rows})
}

type updateUserRequest struct {
	Disabled *bool   `json:"disabled,omitempty"`
	Role     *string `json:"role,omitempty"`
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
	if (req.Disabled == nil) == (req.Role == nil) {
		s.fail(w, r, badRequest("change either the role or whether the account is disabled"))
		return
	}
	if req.Role != nil {
		s.setUserRole(w, r, id, *req.Role)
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
		u, err := q.GetUser(ctx, id)
		if err != nil {
			return err
		}
		var at *time.Time
		if *req.Disabled {
			if err := ensureAdminRemains(ctx, q, id); err != nil {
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

// setUserRole changes a role by hand. It takes the role over from the IdP, so a later
// sign-in leaves it alone.
func (s *Server) setUserRole(w http.ResponseWriter, r *http.Request, id uuid.UUID, role string) {
	ctx := r.Context()
	eff, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !eff.Can(authz.RoleManage, nil) {
		s.fail(w, r, forbidden("only admins change roles"))
		return
	}
	if _, err := s.q.GetRole(ctx, role); errors.Is(err, pgx.ErrNoRows) {
		s.fail(w, r, badRequest("unknown role"))
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	ev := audit.Event{Action: "user.role_update", TargetType: "user", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		u, err := q.GetUser(ctx, id)
		if err != nil {
			return err
		}
		if u.Role == string(authz.RoleAdmin) && role != u.Role {
			if err := ensureAdminRemains(ctx, q, id); err != nil {
				return err
			}
		}
		ev.Changes = map[string]any{"email": u.Email, "before": u.Role, "after": role}
		return q.SetUserRole(ctx, store.SetUserRoleParams{ID: id, Role: role, RoleSource: "manual"})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
