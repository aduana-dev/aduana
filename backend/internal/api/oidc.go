package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/config"
	"aduana/backend/internal/outbound"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
)

const (
	oidcCookie   = "aduana_oidc"
	oidcStateTTL = 10 * time.Minute
)

// oidcClient discovers the provider on first use, so the backend can start before it.
type oidcClient struct {
	cfg      config.Config
	mu       sync.Mutex
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
	http     *http.Client // Calls to the identity provider, measured
}

func newOIDCClient(cfg config.Config) *oidcClient {
	return &oidcClient{cfg: cfg, http: &http.Client{Transport: outbound.Transport(nil, outbound.OIDC)}}
}

func (c *oidcClient) ready(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.oauth != nil {
		return c.oauth, c.verifier, nil
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, c.http), c.cfg.OIDC.Issuer)
	if err != nil {
		return nil, nil, err
	}
	c.oauth = &oauth2.Config{
		ClientID: c.cfg.OIDC.ClientID, ClientSecret: c.cfg.OIDC.ClientSecret,
		Endpoint: provider.Endpoint(),
		Scopes:   []string{oidc.ScopeOpenID, "profile", "email", c.cfg.OIDC.GroupsClaim},
	}
	c.verifier = provider.Verifier(&oidc.Config{ClientID: c.cfg.OIDC.ClientID})
	return c.oauth, c.verifier, nil
}

type oidcState struct {
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v"`
	Expires  time.Time `json:"e"`
}

var oidcCookieAAD = []byte("oidc-state")

// oidcConfig is the OAuth client for this request. The IdP returns people to the address
// they signed in from, so each address in use must be one of the client's redirect URIs.
func (s *Server) oidcConfig(ctx context.Context, r *http.Request) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	oauth, verifier, err := s.oidc.ready(ctx)
	if err != nil {
		return nil, nil, err
	}
	c := *oauth
	c.RedirectURL = s.requestURL(r) + "/api/v1/auth/oidc/callback"
	return &c, verifier, nil
}

func (s *Server) oidcFail(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, s.requestURL(r)+"/login?error="+url.QueryEscape(code), http.StatusFound)
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	oauth, _, err := s.oidcConfig(r.Context(), r)
	if err != nil {
		slog.ErrorContext(r.Context(), "oidc: discovery failed", "error", err)
		s.oidcFail(w, r, "provider_unavailable")
		return
	}
	state, err1 := secure.NewToken()
	nonce, err2 := secure.NewToken()
	if err := errors.Join(err1, err2); err != nil {
		s.internal(w, r, err)
		return
	}
	verifier := oauth2.GenerateVerifier()
	st := oidcState{State: state, Nonce: nonce, Verifier: verifier, Expires: time.Now().Add(oidcStateTTL)}
	raw, _ := json.Marshal(st)
	sealed, err := s.keys.Seal(raw, oidcCookieAAD)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: oidcCookie, Value: base64.RawURLEncoding.EncodeToString(sealed), Path: "/api/v1/auth/oidc",
		MaxAge: int(oidcStateTTL.Seconds()), HttpOnly: true, Secure: s.secureCookies(r), SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (s *Server) readOIDCState(r *http.Request) (*oidcState, error) {
	c, err := r.Cookie(oidcCookie)
	if err != nil {
		return nil, err
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return nil, err
	}
	raw, err := s.keys.Open(sealed, oidcCookieAAD)
	if err != nil {
		return nil, err
	}
	var st oidcState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if time.Now().After(st.Expires) {
		return nil, errors.New("state expired")
	}
	return &st, nil
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Path: "/api/v1/auth/oidc", MaxAge: -1, HttpOnly: true, Secure: s.secureCookies(r), SameSite: http.SameSiteLaxMode})
	ctx := r.Context()
	ev := audit.Event{Action: "auth.login", TargetType: "user", TargetID: "unknown", Changes: map[string]any{"method": "oidc"}}
	reject := func(code string, cause error) {
		slog.WarnContext(ctx, "oidc: sign-in rejected", "reason", code, "error", cause)
		ev.Outcome = audit.OutcomeFailed
		ev.Changes = map[string]any{"method": "oidc", "reason": code}
		if err := s.audit.Record(ctx, ev); err != nil {
			slog.ErrorContext(ctx, "oidc: audit failed", "error", err)
		}
		s.oidcFail(w, r, code)
	}
	st, err := s.readOIDCState(r)
	if err != nil || r.URL.Query().Get("state") != st.State {
		reject("invalid_state", err)
		return
	}
	if e := r.URL.Query().Get("error"); e != "" {
		reject("provider_denied", errors.New(truncate(e, 100)))
		return
	}
	oauth, verifier, err := s.oidcConfig(ctx, r)
	if err != nil {
		reject("provider_unavailable", err)
		return
	}
	tok, err := oauth.Exchange(oidc.ClientContext(ctx, s.oidc.http), r.URL.Query().Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		reject("exchange_failed", err)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	idToken, err := verifier.Verify(ctx, rawID)
	if err != nil {
		reject("invalid_token", err)
		return
	}
	if idToken.Nonce != st.Nonce {
		reject("invalid_nonce", nil)
		return
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		reject("invalid_token", err)
		return
	}
	email, _ := claims["email"].(string)
	name, _ := claims["name"].(string)
	if email == "" {
		reject("email_missing", nil)
		return
	}
	if name == "" {
		name = email
	}
	groups := stringList(claims[s.cfg.OIDC.GroupsClaim])

	// Identity is the issuer and subject. An email match never links to another account.
	user, err := s.q.GetOIDCUser(ctx, store.GetOIDCUserParams{OidcIssuer: idToken.Issuer, OidcSubject: idToken.Subject})
	known := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		reject("internal", err)
		return
	}
	if known {
		ev.TargetID = user.ID.String()
		ctx = audit.WithActor(ctx, actorFor(user))
		if user.DisabledAt != nil {
			reject("account_disabled", nil)
			return
		}
	} else {
		ctx = audit.WithActor(ctx, audit.Actor{Type: "anonymous", Label: fmt.Sprintf("%s <%s>", name, email)})
	}

	// The role comes from the groups alone. Someone whose groups map to no role doesn't
	// get in, and loses any role and session they had.
	role, err := s.q.StrongestRole(ctx, s.cfg.OIDC.RolesFor(groups))
	if errors.Is(err, pgx.ErrNoRows) {
		if known {
			ev.Outcome = audit.OutcomeFailed
			ev.Changes = map[string]any{"method": "oidc", "reason": "no_role", "groups": groups}
			err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
				if err := q.SetUserRole(ctx, store.SetUserRoleParams{ID: user.ID, Role: nil}); err != nil {
					return err
				}
				if err := q.RevokeUserOAuthGrants(ctx, store.RevokeUserOAuthGrantsParams{UserID: user.ID}); err != nil {
					return err
				}
				return q.DeleteUserSessions(ctx, user.ID)
			})
			if err != nil {
				slog.ErrorContext(ctx, "oidc: removing role", "error", err)
			}
			slog.WarnContext(ctx, "oidc: sign-in rejected", "reason", "no_role", "groups", groups)
			s.oidcFail(w, r, "no_role")
			return
		}
		reject("no_role", fmt.Errorf("groups %v map to no role", groups))
		return
	}
	if err != nil {
		reject("internal", err)
		return
	}

	var token string
	var expires time.Time
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		changes := map[string]any{"method": "oidc", "created": !known}
		if known {
			if err := q.UpdateOIDCUserProfile(ctx, store.UpdateOIDCUserProfileParams{ID: user.ID, Email: email, DisplayName: name, IdpGroups: groups}); err != nil {
				return err
			}
			if user.Role == nil || *user.Role != role {
				if err := q.SetUserRole(ctx, store.SetUserRoleParams{ID: user.ID, Role: &role}); err != nil {
					return err
				}
				changes["role"] = map[string]any{"before": user.Role, "after": role}
			}
		} else {
			u, err := q.CreateOIDCUser(ctx, store.CreateOIDCUserParams{
				Email: email, DisplayName: name, OidcIssuer: idToken.Issuer, OidcSubject: idToken.Subject, Role: &role, IdpGroups: groups,
			})
			if err != nil {
				return err
			}
			user = u
			ev.TargetID = u.ID.String()
			changes["role"] = map[string]any{"before": nil, "after": role}
		}
		added, removed, err := syncOIDCTeams(ctx, q, user, groups)
		if err != nil {
			return err
		}
		changes["teamsAdded"], changes["teamsRemoved"] = added, removed
		ev.Changes = changes
		token, expires, err = newSession(ctx, q, user)
		return err
	})
	if err != nil {
		slog.ErrorContext(ctx, "oidc: sign-in failed", "error", err)
		s.oidcFail(w, r, "internal")
		return
	}
	s.setSessionCookie(w, r, token, expires)
	http.Redirect(w, r, s.requestURL(r)+"/", http.StatusFound)
}

// syncOIDCTeams applies the IdP's groups to the user's teams. It only changes memberships
// that came from the IdP, so nothing set by hand is undone by a sign-in.
func syncOIDCTeams(ctx context.Context, q *store.Queries, user store.User, claims []string) ([]uuid.UUID, []uuid.UUID, error) {
	want, err := q.TeamsForClaims(ctx, claims)
	if err != nil {
		return nil, nil, err
	}
	have, err := q.UserOIDCTeams(ctx, user.ID)
	if err != nil {
		return nil, nil, err
	}
	wanted := map[uuid.UUID]bool{}
	for _, id := range want {
		wanted[id] = true
	}
	added, removed := []uuid.UUID{}, []uuid.UUID{}
	for _, id := range have {
		if wanted[id] {
			delete(wanted, id)
			continue
		}
		if _, err := q.RemoveTeamMember(ctx, store.RemoveTeamMemberParams{TeamID: id, UserID: user.ID}); err != nil {
			return nil, nil, err
		}
		removed = append(removed, id)
	}
	for id := range wanted {
		n, err := q.AddOIDCTeamMember(ctx, store.AddOIDCTeamMemberParams{TeamID: id, UserID: user.ID})
		if err != nil {
			return nil, nil, err
		}
		if n == 0 {
			continue // Already a member by hand.
		}
		if err := q.SeedMemberPermissions(ctx, store.SeedMemberPermissionsParams{UserID: user.ID, TeamID: id}); err != nil {
			return nil, nil, err
		}
		added = append(added, id)
	}
	return added, removed, nil
}

func stringList(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return []string{}
}
