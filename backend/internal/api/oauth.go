package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
)

// aduana is the OAuth 2.1 authorization server for its own MCP endpoint. People sign in as
// usual (OIDC, a cookie session); the consent page then hands an MCP client a code, which
// the client exchanges here for tokens. Clients are public (PKCE, no secret) and aren't
// stored: a client ID is the client's registration, sealed with the master key.

const (
	scopeRead  = "aduana:read"
	scopeWrite = "aduana:write"

	accessTokenTTL = time.Hour
	oauthCodeTTL   = time.Minute

	maxClientName   = 100
	maxRedirectURIs = 5
	maxRedirectURI  = 512
)

// A refresh token used again within this long after its rotation is taken as the client
// retrying a response it lost, not as a stolen token. A variable so tests can shorten it.
var refreshReuseGrace = 30 * time.Second

var oauthClientAAD = []byte("oauth-client")

// oauthClient is what a client registered. Its ID carries it, sealed.
type oauthClient struct {
	Name         string   `json:"n"`
	RedirectURIs []string `json:"r"`
	IssuedAt     int64    `json:"t"`
}

func (s *Server) mcpResource() string { return s.cfg.PublicURL + "/mcp" }

// mcpOn reports whether the MCP endpoint and its OAuth server are served.
func (s *Server) mcpOn() bool { return s.cfg.MCP.Enabled && s.cfg.MCPUnavailable() == "" }

func (s *Server) sealClient(c oauthClient) (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sealed, err := s.keys.Seal(raw, oauthClientAAD)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Server) openClient(id string) (oauthClient, bool) {
	var c oauthClient
	sealed, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return c, false
	}
	raw, err := s.keys.Open(sealed, oauthClientAAD)
	if err != nil || json.Unmarshal(raw, &c) != nil || len(c.RedirectURIs) == 0 {
		return oauthClient{}, false
	}
	return c, true
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// checkRedirectURI accepts HTTPS on any host and plain HTTP on the local machine, which
// is where command-line clients such as Claude Code receive their code.
func checkRedirectURI(raw string) error {
	if raw == "" || len(raw) > maxRedirectURI {
		return errors.New("a redirect URI is empty or too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("%q is not a valid redirect URI", raw)
	}
	switch {
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && loopbackHost(u.Hostname()):
		return nil
	}
	return fmt.Errorf("%q must use HTTPS, or HTTP on localhost", raw)
}

// redirectMatches compares a redirect URI with a registered one. They must be equal,
// except that a loopback URI may use any port (RFC 8252 §7.3): command-line clients pick
// a free port each time they sign in.
func redirectMatches(registered, got string) bool {
	if registered == got {
		return true
	}
	a, err1 := url.Parse(registered)
	b, err2 := url.Parse(got)
	if err1 != nil || err2 != nil || a.Scheme != "http" || !loopbackHost(a.Hostname()) {
		return false
	}
	return a.Scheme == b.Scheme && a.Hostname() == b.Hostname() && a.EscapedPath() == b.EscapedPath() &&
		a.RawQuery == b.RawQuery && b.User == nil && b.Fragment == ""
}

func cleanClientName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" {
		return "MCP client"
	}
	if r := []rune(name); len(r) > maxClientName {
		name = string(r[:maxClientName])
	}
	return name
}

// oauthError writes an error in the shape OAuth clients read (RFC 6749 §5.2).
func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, map[string]string{"error": code, "error_description": description})
}

// authServerMetadata is RFC 8414's document, at /.well-known/oauth-authorization-server.
func (s *Server) authServerMetadata(w http.ResponseWriter, _ *http.Request) {
	base := s.cfg.PublicURL
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         base,
		"authorization_endpoint":                         base + "/oauth/authorize",
		"token_endpoint":                                 base + "/api/v1/oauth/token",
		"registration_endpoint":                          base + "/api/v1/oauth/register",
		"revocation_endpoint":                            base + "/api/v1/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{scopeRead, scopeWrite},
		"authorization_response_iss_parameter_supported": true,
		"client_id_metadata_document_supported":          false,
		"service_documentation":                          base + "/docs/",
	})
}

// registerClient is Dynamic Client Registration (RFC 7591). It stores nothing: the client
// ID it returns is the registration itself, sealed, so unauthenticated callers never
// write to the database.
func (s *Server) registerClient(w http.ResponseWriter, r *http.Request) {
	if !s.mcpOn() {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		GrantTypes   []string `json:"grant_types"`
	}
	// Clients send many other metadata fields; they don't change what aduana issues.
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "the request body is not valid JSON")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", fmt.Sprintf("send 1 to %d redirect URIs", maxRedirectURIs))
		return
	}
	for _, u := range req.RedirectURIs {
		if err := checkRedirectURI(u); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return
		}
	}
	for _, g := range req.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(w, http.StatusBadRequest, "invalid_client_metadata", fmt.Sprintf("grant type %q is not supported", g))
			return
		}
	}
	now := time.Now()
	c := oauthClient{Name: cleanClientName(req.ClientName), RedirectURIs: req.RedirectURIs, IssuedAt: now.Unix()}
	id, err := s.sealClient(c)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": id, "client_id_issued_at": c.IssuedAt, "client_name": c.Name, "redirect_uris": c.RedirectURIs,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// authorizeParams is an authorization request, as the client put it in the URL of the
// consent page.
type authorizeParams struct {
	ResponseType        string `json:"response_type"`
	ClientID            string `json:"client_id"`
	RedirectURI         string `json:"redirect_uri"`
	CodeChallenge       string `json:"code_challenge"`
	CodeChallengeMethod string `json:"code_challenge_method"`
	State               string `json:"state"`
	Scope               string `json:"scope"`
	Resource            string `json:"resource"`
}

func authorizeParamsFrom(q url.Values) authorizeParams {
	return authorizeParams{
		ResponseType: q.Get("response_type"), ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"),
		CodeChallenge: q.Get("code_challenge"), CodeChallengeMethod: q.Get("code_challenge_method"),
		State: q.Get("state"), Scope: q.Get("scope"), Resource: q.Get("resource"),
	}
}

// checkedAuthorize is a valid authorization request.
type checkedAuthorize struct {
	client      oauthClient
	redirectURI string
	allowWrite  bool // The client asked for changes too, or named no scope
}

func validChallenge(c string) bool {
	if len(c) < 43 || len(c) > 128 {
		return false
	}
	for _, r := range c {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == '_' || r == '~') {
			return false
		}
	}
	return true
}

// checkAuthorize validates an authorization request. Its errors are shown on the consent
// page rather than sent to the redirect URI, which may not be the client's.
func (s *Server) checkAuthorize(p authorizeParams) (checkedAuthorize, error) {
	var out checkedAuthorize
	if !s.mcpOn() {
		return out, errNotFound
	}
	client, ok := s.openClient(p.ClientID)
	if !ok {
		return out, badRequest("This client isn't registered with this aduana. Remove it from your MCP client and add it again.")
	}
	out.client = client
	switch {
	case p.RedirectURI == "" && len(client.RedirectURIs) == 1:
		out.redirectURI = client.RedirectURIs[0]
	case p.RedirectURI == "":
		return out, badRequest("The request doesn't say where to send you back.")
	default:
		for _, reg := range client.RedirectURIs {
			if redirectMatches(reg, p.RedirectURI) {
				out.redirectURI = p.RedirectURI
			}
		}
		if out.redirectURI == "" {
			return out, badRequest("The request's redirect address isn't one this client registered.")
		}
	}
	if p.ResponseType != "code" {
		return out, badRequest("The client asked for a response type aduana doesn't support.")
	}
	if p.CodeChallengeMethod != "S256" || !validChallenge(p.CodeChallenge) {
		return out, badRequest("The client didn't send a PKCE challenge (S256), which aduana requires.")
	}
	if p.Resource != "" && strings.TrimRight(p.Resource, "/") != s.mcpResource() {
		return out, badRequest("The client asked for access to a different server than this aduana.")
	}
	if len(p.State) > 1024 {
		return out, badRequest("The request's state is too long.")
	}
	scopes := strings.Fields(p.Scope)
	out.allowWrite = len(scopes) == 0
	for _, sc := range scopes {
		if sc == scopeWrite {
			out.allowWrite = true
		}
	}
	return out, nil
}

type consentView struct {
	ClientName   string `json:"clientName"`
	RedirectHost string `json:"redirectHost"`
	Loopback     bool   `json:"loopback"` // A program on this computer
	AllowWrite   bool   `json:"allowWrite"`
	Days         int    `json:"days"`
}

func (s *Server) consentView(c checkedAuthorize) consentView {
	u, _ := url.Parse(c.redirectURI)
	return consentView{ClientName: c.client.Name, RedirectHost: u.Host, Loopback: loopbackHost(u.Hostname()),
		AllowWrite: c.allowWrite, Days: s.cfg.MCP.ConnectionDays}
}

// getAuthorize checks an authorization request for the consent page.
func (s *Server) getAuthorize(w http.ResponseWriter, r *http.Request) {
	c, err := s.checkAuthorize(authorizeParamsFrom(r.URL.Query()))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.consentView(c))
}

// postAuthorize records the person's decision and returns where to send the browser.
func (s *Server) postAuthorize(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Params authorizeParams `json:"params"`
		Allow  bool            `json:"allow"`
		Scope  string          `json:"scope"` // read or write
	}
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := s.checkAuthorize(req.Params)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	back, _ := url.Parse(c.redirectURI)
	q := back.Query()
	if req.Params.State != "" {
		q.Set("state", req.Params.State)
	}
	q.Set("iss", s.cfg.PublicURL)
	ctx := r.Context()
	user := sessionFrom(ctx).User
	host := back.Host

	if !req.Allow {
		ev := audit.Event{Action: "oauth.deny", TargetType: "user", TargetID: user.ID.String(),
			Changes: map[string]any{"client": c.client.Name, "redirectHost": host}}
		if err := s.audit.Mutate(ctx, ev, func(*store.Queries, *audit.Event) error { return nil }); err != nil {
			s.fail(w, r, err)
			return
		}
		q.Set("error", "access_denied")
		back.RawQuery = q.Encode()
		writeJSON(w, http.StatusOK, map[string]string{"redirect": back.String()})
		return
	}
	scope := req.Scope
	if scope != "read" && scope != "write" {
		s.fail(w, r, badRequest("choose read only, or read and change"))
		return
	}
	if scope == "write" && !c.allowWrite {
		s.fail(w, r, badRequest("this client only asked to read"))
		return
	}
	code, err := secure.NewToken()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	code = "adu_ac_" + code
	expires := time.Now().Add(time.Duration(s.cfg.MCP.ConnectionDays) * 24 * time.Hour)
	ev := audit.Event{Action: "oauth.grant", TargetType: "oauth_grant"}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		g, err := q.CreateOAuthGrant(ctx, store.CreateOAuthGrantParams{
			UserID: user.ID, ClientIDHash: secure.HashToken(req.Params.ClientID), ClientName: c.client.Name,
			RedirectUri: c.redirectURI, Scope: scope, ExpiresAt: expires,
		})
		if err != nil {
			return err
		}
		ev.TargetID = g.ID.String()
		ev.Changes = map[string]any{"client": c.client.Name, "redirectHost": host, "scope": scope, "expiresAt": expires}
		return q.CreateOAuthCode(ctx, store.CreateOAuthCodeParams{
			CodeHash: secure.HashToken(code), GrantID: g.ID, CodeChallenge: req.Params.CodeChallenge,
			RedirectUri: c.redirectURI, ExpiresAt: time.Now().Add(oauthCodeTTL),
		})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q.Set("code", code)
	back.RawQuery = q.Encode()
	writeJSON(w, http.StatusOK, map[string]string{"redirect": back.String()})
}

// tokenResponse is what the token endpoint returns (RFC 6749 §5.1).
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

func scopeString(scope string) string {
	if scope == "write" {
		return scopeRead + " " + scopeWrite
	}
	return scopeRead
}

// issueTokens makes a new access and refresh token for a grant. The access token never
// outlives the grant; the refresh token lasts as long as the grant does.
func issueTokens(ctx context.Context, q *store.Queries, g store.OauthGrant) (tokenResponse, error) {
	access, err1 := secure.NewToken()
	refresh, err2 := secure.NewToken()
	if err := errors.Join(err1, err2); err != nil {
		return tokenResponse{}, err
	}
	access, refresh = "adu_at_"+access, "adu_rt_"+refresh
	accessExpires := time.Now().Add(accessTokenTTL)
	if g.ExpiresAt.Before(accessExpires) {
		accessExpires = g.ExpiresAt
	}
	if err := q.CreateOAuthToken(ctx, store.CreateOAuthTokenParams{TokenHash: secure.HashToken(access), GrantID: g.ID, Kind: "access", ExpiresAt: accessExpires}); err != nil {
		return tokenResponse{}, err
	}
	if err := q.CreateOAuthToken(ctx, store.CreateOAuthTokenParams{TokenHash: secure.HashToken(refresh), GrantID: g.ID, Kind: "refresh", ExpiresAt: g.ExpiresAt}); err != nil {
		return tokenResponse{}, err
	}
	if err := q.TouchOAuthGrant(ctx, g.ID); err != nil {
		return tokenResponse{}, err
	}
	return tokenResponse{AccessToken: access, TokenType: "Bearer", ExpiresIn: int(time.Until(accessExpires).Seconds()),
		RefreshToken: refresh, Scope: scopeString(g.Scope)}, nil
}

// liveUser is someone who may still act: not disabled, and still mapped to a role.
func liveUser(u store.User) bool { return u.DisabledAt == nil && u.Role != nil }

// errGrantGone is a grant that no longer works, for whatever reason.
var errGrantGone = errors.New("this connection has ended; sign in again")

// liveGrant reads a grant and its person and checks both still work.
func liveGrant(ctx context.Context, q *store.Queries, id uuid.UUID, clientID string) (store.OauthGrant, store.User, error) {
	g, err := q.GetOAuthGrant(ctx, id)
	if err != nil {
		return g, store.User{}, err
	}
	if g.RevokedAt != nil || time.Now().After(g.ExpiresAt) {
		return g, store.User{}, errGrantGone
	}
	if subtle.ConstantTimeCompare(g.ClientIDHash, secure.HashToken(clientID)) != 1 {
		return g, store.User{}, errors.New("the token was issued to another client")
	}
	u, err := q.GetUser(ctx, g.UserID)
	if err != nil {
		return g, u, err
	}
	if !liveUser(u) {
		return g, u, errGrantGone
	}
	return g, u, nil
}

// revokeForReuse ends a grant whose code or refresh token was presented again: someone
// other than the client may hold it. The record is the person's, so it shows in their
// audit trail.
func (s *Server) revokeForReuse(ctx context.Context, grantID uuid.UUID, action string) {
	g, err := s.q.GetOAuthGrant(ctx, grantID)
	if err != nil {
		slog.ErrorContext(ctx, "oauth: reading a reused grant", "error", err)
		return
	}
	u, err := s.q.GetUser(ctx, g.UserID)
	if err != nil {
		slog.ErrorContext(ctx, "oauth: reading a reused grant's user", "error", err)
		return
	}
	ctx = audit.WithActor(ctx, actorFor(u))
	ev := audit.Event{Action: action, TargetType: "oauth_grant", TargetID: g.ID.String(),
		Changes: map[string]any{"client": g.ClientName}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		_, err := q.RevokeOAuthGrant(ctx, store.RevokeOAuthGrantParams{ID: g.ID})
		return err
	})
	if err != nil {
		slog.ErrorContext(ctx, "oauth: revoking a reused grant", "error", err)
	}
}

func pkceMatches(verifier, challenge string) bool {
	if !validChallenge(verifier) { // A verifier uses the same alphabet and lengths
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

// token is the token endpoint: it exchanges a code, or rotates a refresh token. Routine
// exchanges aren't audited (the consent was); a reused code or refresh token is, and ends
// the connection.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if !s.mcpOn() {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the request body is not a valid form")
		return
	}
	f := r.PostForm
	ctx := r.Context()
	clientID := f.Get("client_id")
	if _, ok := s.openClient(clientID); !ok {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "this client isn't registered with this aduana")
		return
	}
	if res := f.Get("resource"); res != "" && strings.TrimRight(res, "/") != s.mcpResource() {
		oauthError(w, http.StatusBadRequest, "invalid_target", "tokens from this aduana are only for "+s.mcpResource())
		return
	}
	var out tokenResponse
	var reused uuid.UUID
	var reuseAction string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		switch f.Get("grant_type") {
		case "authorization_code":
			code, err := q.UseOAuthCode(ctx, secure.HashToken(f.Get("code")))
			if err != nil {
				return err
			}
			if code.UsedBefore != nil {
				reused, reuseAction = code.GrantID, "oauth.code_reuse"
				return errGrantGone
			}
			if time.Now().After(code.ExpiresAt) {
				return errors.New("the code has expired")
			}
			if f.Get("redirect_uri") != code.RedirectUri {
				return errors.New("redirect_uri doesn't match the one the code was issued for")
			}
			if !pkceMatches(f.Get("code_verifier"), code.CodeChallenge) {
				return errors.New("code_verifier doesn't match the code challenge")
			}
			g, _, err := liveGrant(ctx, q, code.GrantID, clientID)
			if err != nil {
				return err
			}
			out, err = issueTokens(ctx, q, g)
			return err
		case "refresh_token":
			rt, err := q.RotateOAuthRefresh(ctx, secure.HashToken(f.Get("refresh_token")))
			if err != nil {
				return err
			}
			if rt.RotatedBefore != nil && time.Since(*rt.RotatedBefore) > refreshReuseGrace {
				reused, reuseAction = rt.GrantID, "oauth.refresh_reuse"
				return errGrantGone
			}
			if time.Now().After(rt.ExpiresAt) {
				return errGrantGone
			}
			g, _, err := liveGrant(ctx, q, rt.GrantID, clientID)
			if err != nil {
				return err
			}
			out, err = issueTokens(ctx, q, g)
			return err
		default:
			return errUnsupportedGrant
		}
	})
	switch {
	case err == nil:
		w.Header().Set("Pragma", "no-cache")
		writeJSON(w, http.StatusOK, out)
	case errors.Is(err, errUnsupportedGrant):
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
	case errors.Is(err, pgx.ErrNoRows):
		oauthError(w, http.StatusBadRequest, "invalid_grant", "the code or refresh token isn't valid")
	default:
		if reused != uuid.Nil {
			// The transaction rolled back, so the revocation is written on its own.
			s.revokeForReuse(ctx, reused, reuseAction)
		}
		var pg interface{ SQLState() string }
		if errors.As(err, &pg) {
			s.internal(w, r, err)
			return
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant", err.Error())
	}
}

var errUnsupportedGrant = errors.New("unsupported grant type")

// revokeToken is RFC 7009's endpoint. Revoking a refresh token ends the whole connection;
// revoking an access token ends only that token. It answers 200 whatever the token was.
func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if !s.mcpOn() {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the request body is not a valid form")
		return
	}
	ctx := r.Context()
	hash := secure.HashToken(r.PostForm.Get("token"))
	row, err := s.q.DeleteOAuthToken(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if row.Kind == "refresh" {
		g, err := s.q.GetOAuthGrant(ctx, row.GrantID)
		if err == nil {
			if u, err := s.q.GetUser(ctx, g.UserID); err == nil {
				ctx = audit.WithActor(ctx, actorFor(u))
			}
			ev := audit.Event{Action: "oauth.revoke", TargetType: "oauth_grant", TargetID: g.ID.String(),
				Changes: map[string]any{"client": g.ClientName, "by": "client"}}
			err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
				_, err := q.RevokeOAuthGrant(ctx, store.RevokeOAuthGrantParams{ID: g.ID})
				return err
			})
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.internal(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

type grantView struct {
	ID         uuid.UUID  `json:"id"`
	ClientName string     `json:"clientName"`
	Redirect   string     `json:"redirectHost"`
	Scope      string     `json:"scope"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	ExpiresAt  time.Time  `json:"expiresAt"`
}

// listGrants is the signed-in person's connections that still work.
func (s *Server) listGrants(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.q.ListUserOAuthGrants(ctx, sessionFrom(ctx).UserID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]grantView, 0, len(rows))
	for _, g := range rows {
		host := ""
		if u, err := url.Parse(g.RedirectUri); err == nil {
			host = u.Host
		}
		out = append(out, grantView{ID: g.ID, ClientName: g.ClientName, Redirect: host, Scope: g.Scope,
			CreatedAt: g.CreatedAt, LastUsedAt: g.LastUsedAt, ExpiresAt: g.ExpiresAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": out, "enabled": s.mcpOn(), "url": s.mcpResource()})
}

// deleteGrant ends one of the signed-in person's connections.
func (s *Server) deleteGrant(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "grantID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	me := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "oauth.revoke", TargetType: "oauth_grant", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		g, err := q.GetOAuthGrant(ctx, id)
		if err != nil {
			return err
		}
		if g.UserID != me {
			return errNotFound
		}
		ev.Changes = map[string]any{"client": g.ClientName, "by": "owner"}
		n, err := q.RevokeOAuthGrant(ctx, store.RevokeOAuthGrantParams{ID: id, RevokedBy: &me})
		if err == nil && n == 0 {
			return audit.ErrNoChange
		}
		return err
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// cleanOAuth is part of the hourly session cleanup.
func (s *Server) cleanOAuth(ctx context.Context) error { return s.q.CleanOAuth(ctx) }

// listUserGrants is someone's live connections, for admins on the Users page.
func (s *Server) listUserGrants(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListUserOAuthGrants(r.Context(), id)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]grantView, 0, len(rows))
	for _, g := range rows {
		host := ""
		if u, err := url.Parse(g.RedirectUri); err == nil {
			host = u.Host
		}
		out = append(out, grantView{ID: g.ID, ClientName: g.ClientName, Redirect: host, Scope: g.Scope,
			CreatedAt: g.CreatedAt, LastUsedAt: g.LastUsedAt, ExpiresAt: g.ExpiresAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": out})
}

// revokeUserGrant lets an admin end someone's connection.
func (s *Server) revokeUserGrant(w http.ResponseWriter, r *http.Request) {
	userID, err := pathUUID(r, "userID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := pathUUID(r, "grantID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "oauth.revoke", TargetType: "oauth_grant", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		g, err := q.GetOAuthGrant(ctx, id)
		if err != nil {
			return err
		}
		if g.UserID != userID {
			return errNotFound
		}
		ev.Changes = map[string]any{"client": g.ClientName, "by": "admin", "user": userID}
		n, err := q.RevokeOAuthGrant(ctx, store.RevokeOAuthGrantParams{ID: id, RevokedBy: &by})
		if err == nil && n == 0 {
			return audit.ErrNoChange
		}
		return err
	})
	if err != nil && !errors.Is(err, audit.ErrNoChange) {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
