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
}

func newOIDCClient(cfg config.Config) *oidcClient { return &oidcClient{cfg: cfg} }

func (c *oidcClient) ready(ctx context.Context) (*oauth2.Config, *oidc.IDTokenVerifier, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.oauth != nil {
		return c.oauth, c.verifier, nil
	}
	provider, err := oidc.NewProvider(ctx, c.cfg.OIDC.Issuer)
	if err != nil {
		return nil, nil, err
	}
	c.oauth = &oauth2.Config{
		ClientID: c.cfg.OIDC.ClientID, ClientSecret: c.cfg.OIDC.ClientSecret,
		Endpoint:    provider.Endpoint(),
		RedirectURL: c.cfg.PublicURL + "/api/v1/auth/oidc/callback",
		Scopes:      []string{oidc.ScopeOpenID, "profile", "email", c.cfg.OIDC.GroupsClaim},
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

func (s *Server) oidcFail(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, s.cfg.PublicURL+"/login?error="+url.QueryEscape(code), http.StatusFound)
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	if s.oidc == nil {
		writeError(w, http.StatusNotFound, "not_found", "single sign-on is not configured")
		return
	}
	oauth, _, err := s.oidc.ready(r.Context())
	if err != nil {
		slog.Error("oidc: discovery failed", "error", err)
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
		MaxAge: int(oidcStateTTL.Seconds()), HttpOnly: true, Secure: s.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode,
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
	if s.oidc == nil {
		writeError(w, http.StatusNotFound, "not_found", "single sign-on is not configured")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Path: "/api/v1/auth/oidc", MaxAge: -1, HttpOnly: true, Secure: s.cfg.SecureCookies(), SameSite: http.SameSiteLaxMode})
	ctx := r.Context()
	ev := audit.Event{Action: "auth.login", TargetType: "user", TargetID: "unknown", Changes: map[string]any{"method": "oidc"}}
	reject := func(code string, cause error) {
		slog.Warn("oidc: sign-in rejected", "reason", code, "error", cause)
		ev.Outcome = audit.OutcomeFailed
		ev.Changes = map[string]any{"method": "oidc", "reason": code}
		if err := s.audit.Record(ctx, ev); err != nil {
			slog.Error("oidc: audit failed", "error", err)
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
	oauth, verifier, err := s.oidc.ready(ctx)
	if err != nil {
		reject("provider_unavailable", err)
		return
	}
	tok, err := oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(st.Verifier))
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

	// Identity is the issuer and subject. An email match never links to an existing
	// account, so an IdP user can't take over the local Admin.
	user, err := s.q.GetOIDCUser(ctx, store.GetOIDCUserParams{OidcIssuer: &idToken.Issuer, OidcSubject: &idToken.Subject})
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

	var token string
	var expires time.Time
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if known {
			if err := q.UpdateOIDCUserProfile(ctx, store.UpdateOIDCUserProfileParams{ID: user.ID, Email: email, DisplayName: name}); err != nil {
				return err
			}
		} else {
			u, err := q.CreateOIDCUser(ctx, store.CreateOIDCUserParams{
				Email: email, DisplayName: name, OidcIssuer: &idToken.Issuer, OidcSubject: &idToken.Subject,
			})
			if err != nil {
				return err
			}
			user = u
			ev.TargetID = u.ID.String()
		}
		added, removed, err := syncOIDCGroups(ctx, q, user.ID, groups)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"method": "oidc", "created": !known, "groupsAdded": added, "groupsRemoved": removed}
		token, expires, err = newSession(ctx, q, user, stageFull)
		return err
	})
	if err != nil {
		slog.Error("oidc: sign-in failed", "error", err)
		s.oidcFail(w, r, "internal")
		return
	}
	s.setSessionCookie(w, token, expires)
	http.Redirect(w, r, s.cfg.PublicURL+"/", http.StatusFound)
}

// syncOIDCGroups applies the IdP's groups. It only touches memberships that came from
// OIDC, so a manual membership is never removed by a sign-in.
func syncOIDCGroups(ctx context.Context, q *store.Queries, userID uuid.UUID, claims []string) (added, removed []uuid.UUID, err error) {
	want, err := q.GroupsForClaims(ctx, claims)
	if err != nil {
		return nil, nil, err
	}
	have, err := q.UserOIDCGroups(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	wanted := map[uuid.UUID]bool{}
	for _, id := range want {
		wanted[id] = true
	}
	for _, id := range have {
		if wanted[id] {
			delete(wanted, id)
			continue
		}
		if err := ensureAdminRemains(ctx, q, id, userID); err != nil {
			continue // Keep the last Admin rather than lock everyone out.
		}
		if _, err := q.RemoveGroupMember(ctx, store.RemoveGroupMemberParams{GroupID: id, UserID: userID}); err != nil {
			return nil, nil, err
		}
		removed = append(removed, id)
	}
	for id := range wanted {
		if err := q.AddOIDCGroupMember(ctx, store.AddOIDCGroupMemberParams{GroupID: id, UserID: userID}); err != nil {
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
