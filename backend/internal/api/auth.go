package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
)

// People sign in only through the IdP (see oidc.go). This file holds the session itself.

func (s *Server) authConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"oidcLabel": s.cfg.OIDC.Label})
}

// requestURL is the address the person opened aduana at: ADUANA_PUBLIC_URL, or one of
// ADUANA_ALTERNATE_URLS. Sign-in redirects and cookies follow it.
func (s *Server) requestURL(r *http.Request) string { return s.cfg.URLFor(r.Host) }

// secureCookies is true unless the address in use is plain HTTP, as in development.
func (s *Server) secureCookies(r *http.Request) bool {
	return strings.HasPrefix(s.requestURL(r), "https://")
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires,
		HttpOnly: true, Secure: s.secureCookies(r), SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.secureCookies(r), SameSite: http.SameSiteLaxMode,
	})
}

func newSession(ctx context.Context, q *store.Queries, u store.User) (string, time.Time, error) {
	token, err := secure.NewToken()
	if err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().Add(sessionTTL)
	_, err = q.CreateSession(ctx, store.CreateSessionParams{UserID: u.ID, TokenHash: secure.HashToken(token), ExpiresAt: expires})
	return token, expires, err
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	ev := audit.Event{Action: "auth.logout", TargetType: "user", TargetID: sess.UserID.String()}
	err := s.audit.Mutate(r.Context(), ev, func(q *store.Queries, _ *audit.Event) error {
		return q.DeleteSession(r.Context(), sess.ID)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	sess := sessionFrom(r.Context())
	eff, err := authz.Load(r.Context(), s.q, sess.UserID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":      map[string]any{"id": sess.User.ID, "email": sess.User.Email, "displayName": sess.User.DisplayName},
		"csrfToken": s.keys.CSRFToken(sess.Token), "access": eff.Access(),
	})
}

type profileGroup struct {
	Name  string   `json:"name"`
	Roles []string `json:"roles"` // Roles this group maps to, from ADUANA_ROLE_<ROLE>_SG
	Teams []string `json:"teams"` // Teams this group puts people in
}

// profile is the signed-in person's own record, read-only: everything here comes from
// the IdP or from the people who manage teams.
func (s *Server) profile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := sessionFrom(ctx).User
	teams, err := s.q.ProfileTeams(ctx, u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	mapped, err := s.q.TeamMappingsForClaims(ctx, u.IdpGroups)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	groups := make([]profileGroup, 0, len(u.IdpGroups))
	for _, g := range u.IdpGroups {
		pg := profileGroup{Name: g, Roles: s.cfg.OIDC.RolesFor([]string{g}), Teams: []string{}}
		for _, m := range mapped {
			if m.ClaimValue == g {
				pg.Teams = append(pg.Teams, m.TeamName)
			}
		}
		groups = append(groups, pg)
	}
	role := map[string]string{"name": "", "label": ""}
	if u.Role != nil {
		role["name"], role["label"] = *u.Role, *u.Role
		if row, err := s.q.GetRole(ctx, *u.Role); err == nil {
			role["label"] = row.Label
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "email": u.Email, "displayName": u.DisplayName, "issuer": u.OidcIssuer, "subject": u.OidcSubject,
		"role": role, "groups": groups, "teams": teams, "lastLoginAt": u.LastLoginAt, "createdAt": u.CreatedAt,
	})
}

// CleanSessions removes expired sessions, and OAuth codes, tokens and connections that
// ended, until ctx ends.
func (s *Server) CleanSessions(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "sessions", func(ctx context.Context) {
				if err := s.q.DeleteExpiredSessions(ctx); err != nil && ctx.Err() == nil {
					slog.ErrorContext(ctx, "cleaning sessions", "error", err)
				}
				if err := s.cleanOAuth(ctx); err != nil && ctx.Err() == nil {
					slog.ErrorContext(ctx, "cleaning OAuth tokens", "error", err)
				}
			})
		}
	}
}
