package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/render"
	"aduana/backend/internal/scan"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
	"aduana/obs"
	agentv1 "aduana/proto/agent/v1"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const buildTick = 5 * time.Second

var hostPattern = regexp.MustCompile(`^[a-zA-Z0-9.-]+(:[0-9]+)?$`)

func aad(kind string, id any) []byte { return fmt.Appendf(nil, "%s:%v", kind, id) }

type gitConnectionRequest struct {
	Name          string `json:"name"`
	Provider      string `json:"provider"`
	BaseURL       string `json:"baseUrl"`
	Token         string `json:"token"`
	PollSeconds   int32  `json:"pollSeconds"`
	SkipTLSVerify bool   `json:"skipTlsVerify"`
	// Anonymous connects without a token, so only public repos can be read and built.
	Anonymous bool `json:"anonymous"`
	// AuthMethod is how a connection that isn't anonymous signs in: "token", the default,
	// or "app" to sign in as a GitHub App with AppID and PrivateKey.
	AuthMethod string `json:"authMethod"`
	AppID      int64  `json:"appId"`
	// PrivateKey is the GitHub App's private key in PEM. An edit may leave it empty to keep
	// the stored one.
	PrivateKey string `json:"privateKey"`
	// AllowedOwners limits apps to repos under these projects or organizations. Empty allows all:
	// every repo the connection can read, or every public one without a token.
	AllowedOwners []string `json:"allowedOwners"`
}

func (s *Server) listGitConnections(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListGitConnections(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// The URL isn't a secret: the webhook only acts on requests signed with the secret. Showing it
	// lets people set the webhook up again later, which the secret is shown once for.
	type view struct {
		store.ListGitConnectionsRow
		WebhookURL string `json:"webhookUrl"`
	}
	out := make([]view, len(rows))
	for i, c := range rows {
		out[i] = view{c, s.cfg.PublicURL + "/api/v1/git/webhook/" + c.ID.String()}
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": out})
}

func (s *Server) createGitConnection(w http.ResponseWriter, r *http.Request) {
	var req gitConnectionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := validateGitConnection(&req)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// secret is what the connection signs in with: its token, or its GitHub App's key.
	var secret []byte
	var appID *int64
	switch {
	case req.Anonymous:
	case req.usesApp():
		if req.PrivateKey == "" {
			s.fail(w, r, badRequest(errNeedAppKey))
			return
		}
		if _, err := gitprovider.ParseAppKey([]byte(req.PrivateKey)); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
		secret, appID = []byte(req.PrivateKey), &req.AppID
	case req.Token == "":
		s.fail(w, r, badRequest(errNeedGitToken))
		return
	default:
		secret = []byte(req.Token)
	}
	webhook, err := secure.NewToken()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	tokenCipher, tokenDEK, err1 := s.encryptGitToken(secret, name)
	hookCipher, hookDEK, err2 := s.keys.EncryptSecret([]byte(webhook), aad("git-webhook", name))
	if err := errors.Join(err1, err2); err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var c store.GitConnection
	ev := audit.Event{Action: "git.connect", TargetType: "git_connection", TargetID: name,
		Changes: map[string]any{"name": name, "provider": req.Provider, "baseUrl": req.BaseURL, "skipTlsVerify": req.SkipTLSVerify, "anonymous": req.Anonymous,
			"authMethod": req.authMethod(), "appId": appID, "allowedOwners": req.AllowedOwners}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		c, err = q.CreateGitConnection(ctx, store.CreateGitConnectionParams{
			Name: name, Provider: req.Provider, BaseUrl: req.BaseURL, TokenCipher: tokenCipher, TokenDek: tokenDEK,
			WebhookCipher: hookCipher, WebhookDek: hookDEK, PollSeconds: req.PollSeconds, SkipTlsVerify: req.SkipTLSVerify, CreatedBy: &by, AllowedOwners: req.AllowedOwners,
			GithubAppID: appID,
		})
		if err == nil {
			ev.TargetID = c.ID.String()
		}
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// The webhook secret appears only here, for pasting into the Git server.
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": c.ID, "webhookUrl": s.cfg.PublicURL + "/api/v1/git/webhook/" + c.ID.String(), "webhookSecret": webhook,
	})
}

type updateGitConnectionRequest struct {
	gitConnectionRequest
	RotateWebhook bool `json:"rotateWebhook"` // Issue a new webhook secret
}

// validateGitConnection checks what a create and an edit share. The token is checked by
// the caller, because an edit may keep the stored one.
func validateGitConnection(req *gitConnectionRequest) (string, error) {
	name, err := cleanName(req.Name)
	if err != nil {
		return "", err
	}
	req.BaseURL = strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	if req.Provider == "github" && req.BaseURL == "" {
		req.BaseURL = githubAPI // Only GitHub Enterprise Server needs an address
	}
	if !strings.HasPrefix(req.BaseURL, "http://") && !strings.HasPrefix(req.BaseURL, "https://") {
		return "", badRequest("enter the server's full URL")
	}
	if _, err := gitprovider.New(req.Provider, req.BaseURL, gitprovider.Auth{Token: "check"}, req.SkipTLSVerify); err != nil {
		return "", badRequest("choose Bitbucket Data Center or GitHub")
	}
	switch req.AuthMethod {
	case "":
		req.AuthMethod = "token"
	case "token":
	case "app":
		if req.Provider != "github" {
			return "", badRequest("only GitHub connections can sign in as a GitHub App")
		}
		if !req.Anonymous && req.AppID <= 0 {
			return "", badRequest("enter the GitHub App's ID, a number shown on the App's settings page")
		}
	default:
		return "", badRequest("sign in with an access token or a GitHub App")
	}
	if req.PollSeconds == 0 {
		req.PollSeconds = 300
	}
	if req.PollSeconds < 5 {
		return "", badRequest("poll at most every 5 seconds")
	}
	owners := make([]string, 0, len(req.AllowedOwners))
	for _, o := range req.AllowedOwners {
		o = strings.TrimSpace(o)
		if o == "" || strings.Contains(o, "/") {
			return "", badRequest("allowed projects and organizations are names without slashes")
		}
		if !slices.ContainsFunc(owners, func(x string) bool { return strings.EqualFold(x, o) }) {
			owners = append(owners, o)
		}
	}
	req.AllowedOwners = owners
	return name, nil
}

// usesApp reports whether the connection signs in as a GitHub App.
func (req *gitConnectionRequest) usesApp() bool { return !req.Anonymous && req.AuthMethod == "app" }

// authMethod is how the connection signs in: "none", "token", or "app".
func (req *gitConnectionRequest) authMethod() string {
	if req.Anonymous {
		return "none"
	}
	return req.AuthMethod
}

// connAuthMethod is how a stored connection signs in: "none", "token", or "app".
func connAuthMethod(cipher []byte, appID *int64) string {
	switch {
	case cipher == nil:
		return "none"
	case appID != nil:
		return "app"
	}
	return "token"
}

// updateGitConnection edits a connection. Secrets are encrypted with the name bound in,
// so a rename re-encrypts them. A blank token keeps the stored one.
func (s *Server) updateGitConnection(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "connectionID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req updateGitConnectionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := validateGitConnection(&req.gitConnectionRequest)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var newWebhook string
	ev := audit.Event{Action: "git.update", TargetType: "git_connection", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := q.GetGitConnectionForUpdate(ctx, id)
		if err != nil {
			return err
		}
		token, err1 := s.gitToken(c.TokenCipher, c.TokenDek, c.Name)
		webhook, err2 := s.keys.DecryptSecret(c.WebhookCipher, c.WebhookDek, aad("git-webhook", c.Name))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		// token holds the stored secret: a token, or a GitHub App's key.
		stored := connAuthMethod(c.TokenCipher, c.GithubAppID)
		var appID *int64
		switch {
		case req.Anonymous:
			token = nil
		case req.usesApp():
			if req.PrivateKey != "" {
				if _, err := gitprovider.ParseAppKey([]byte(req.PrivateKey)); err != nil {
					return badRequest(err.Error())
				}
				token = []byte(req.PrivateKey)
			} else if stored != "app" {
				// Signing in as an App needs its key: there is none to keep.
				return badRequest(errNeedAppKey)
			}
			appID = &req.AppID
		case req.Token != "":
			token = []byte(req.Token)
		case stored != "token":
			// Signing in with a token needs one: there is none to keep.
			return badRequest(errNeedGitToken)
		}
		if req.RotateWebhook {
			fresh, err := secure.NewToken()
			if err != nil {
				return err
			}
			newWebhook, webhook = fresh, []byte(fresh)
		}
		tokenCipher, tokenDEK, err1 := s.encryptGitToken(token, name)
		hookCipher, hookDEK, err2 := s.keys.EncryptSecret(webhook, aad("git-webhook", name))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		// Names, flags, and whether secrets changed. Never the secrets themselves.
		ev.Changes = map[string]any{
			"before": map[string]any{"name": c.Name, "provider": c.Provider, "baseUrl": c.BaseUrl, "pollSeconds": c.PollSeconds, "skipTlsVerify": c.SkipTlsVerify,
				"anonymous": c.TokenCipher == nil, "authMethod": stored, "appId": c.GithubAppID, "allowedOwners": c.AllowedOwners},
			"after": map[string]any{"name": name, "provider": req.Provider, "baseUrl": req.BaseURL, "pollSeconds": req.PollSeconds, "skipTlsVerify": req.SkipTLSVerify,
				"anonymous": req.Anonymous, "authMethod": req.authMethod(), "appId": appID, "allowedOwners": req.AllowedOwners},
			"tokenReplaced": !req.Anonymous && !req.usesApp() && req.Token != "", "appKeyReplaced": req.usesApp() && req.PrivateKey != "",
			"webhookRotated": req.RotateWebhook,
		}
		if err := q.UpdateGitConnection(ctx, store.UpdateGitConnectionParams{
			ID: id, Name: name, Provider: req.Provider, BaseUrl: req.BaseURL, TokenCipher: tokenCipher, TokenDek: tokenDEK,
			WebhookCipher: hookCipher, WebhookDek: hookDEK, PollSeconds: req.PollSeconds, SkipTlsVerify: req.SkipTLSVerify, AllowedOwners: req.AllowedOwners,
			GithubAppID: appID,
		}); err != nil {
			return err
		}
		// Check again soon with the new settings, rather than at the old interval.
		return q.PollConnectionNow(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := map[string]any{}
	if newWebhook != "" {
		out["webhookUrl"] = s.cfg.PublicURL + "/api/v1/git/webhook/" + id.String()
		out["webhookSecret"] = newWebhook
	}
	writeJSON(w, http.StatusOK, out)
}

type testGitConnectionRequest struct {
	gitConnectionRequest
	ConnectionID *uuid.UUID `json:"connectionId,omitempty"` // Edits may test with the stored token
	Repo         string     `json:"repo,omitempty"`         // Optional clone URL to check access to
}

type testResult struct {
	OK            bool   `json:"ok"`
	Message       string `json:"message"`
	Product       string `json:"product,omitempty"`
	Version       string `json:"version,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	// Owners the token can see, to choose which ones the connection allows.
	Owners      []gitprovider.Owner `json:"owners,omitempty"`
	OwnersError string              `json:"ownersError,omitempty"`
}

// testGitConnection tries settings before they're saved. It changes nothing, but is
// audited, because it sends a token to a server the caller chose.
func (s *Server) testGitConnection(w http.ResponseWriter, r *http.Request) {
	var req testGitConnectionRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Name == "" {
		req.Name = "test"
	}
	if _, err := validateGitConnection(&req.gitConnectionRequest); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	app := req.usesApp()
	// secret is the token, or the GitHub App's key. An edit may test with the stored one,
	// if the connection signs in the same way.
	secret := req.Token
	if app {
		secret = req.PrivateKey
	}
	if req.Anonymous {
		secret = ""
	} else if secret == "" && req.ConnectionID != nil {
		c, err := s.q.GetGitConnection(ctx, *req.ConnectionID)
		if err != nil {
			s.fail(w, r, errNotFound)
			return
		}
		if connAuthMethod(c.TokenCipher, c.GithubAppID) == req.AuthMethod {
			raw, err := s.gitToken(c.TokenCipher, c.TokenDek, c.Name)
			if err != nil {
				s.internal(w, r, err)
				return
			}
			secret = string(raw)
		}
	}
	switch {
	case secret == "" && app:
		s.fail(w, r, badRequest(errNeedAppKey))
		return
	case secret == "" && !req.Anonymous:
		s.fail(w, r, badRequest(errNeedGitToken))
		return
	}
	auth := gitprovider.Auth{Token: secret}
	if app {
		auth = gitprovider.Auth{AppID: req.AppID, AppKey: []byte(secret)}
	}
	provider, err := gitprovider.New(req.Provider, req.BaseURL, auth, req.SkipTLSVerify)
	if err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	testCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res := testResult{}
	if req.Repo != "" {
		if req.Repo, err = gitprovider.RepoFromURL(req.Provider, req.BaseURL, req.Repo); err != nil {
			s.fail(w, r, badRequest(err.Error()))
			return
		}
	}
	info, err := provider.Check(testCtx)
	switch {
	case err != nil:
		res.Message = describeGitError(err)
	case req.Repo == "" && req.Anonymous:
		res.OK, res.Product, res.Version = true, info.Product, info.Version
		res.Message = "Connected without a token, so only public repos can be built."
	case req.Repo == "" && app:
		res.OK, res.Product = true, info.Product
		res.Message = "Connected as " + info.Product + "."
	case req.Repo == "":
		res.OK, res.Product, res.Version = true, info.Product, info.Version
		res.Message = "Connected, and the token was accepted."
	default:
		res.Product, res.Version = info.Product, info.Version
		repo, err := provider.Repo(testCtx, req.Repo)
		switch {
		case err != nil && req.Anonymous && errors.Is(err, gitprovider.ErrNotFound):
			res.Message = "The server answers, but " + req.Repo + " wasn't found, or isn't public. Private repos need an access token."
		case err != nil && req.Anonymous:
			res.Message = "The server answers, but " + describeGitError(err)
		case err != nil && app:
			res.Message = "The App works, but " + describeGitError(err)
		case err != nil:
			res.Message = "The token works, but " + describeGitError(err)
		case req.Anonymous:
			res.OK, res.DefaultBranch = true, repo.DefaultBranch
			res.Message = "Connected, and " + req.Repo + " is public."
		case app:
			res.OK, res.DefaultBranch = true, repo.DefaultBranch
			res.Message = "Connected, and the App can read " + req.Repo + "."
		default:
			res.OK, res.DefaultBranch = true, repo.DefaultBranch
			res.Message = "Connected, and the token can read " + req.Repo + "."
		}
	}
	// Without a token there's nothing to list: the allowed owners are typed in.
	if err == nil && !req.Anonymous {
		owners, err := provider.Owners(testCtx)
		if err != nil {
			res.OwnersError = "We couldn't list projects or organizations: " + describeGitError(err)
			if app {
				res.OwnersError = "We couldn't list the App's installations: " + describeGitError(err)
			}
		} else {
			res.Owners = owners
		}
	}
	outcome := audit.OutcomeSuccess
	if !res.OK {
		outcome = audit.OutcomeFailed
	}
	ev := audit.Event{Action: "git.test", TargetType: "git_connection", TargetID: req.BaseURL, Outcome: outcome,
		Changes: map[string]any{"baseUrl": req.BaseURL, "provider": req.Provider, "repo": req.Repo, "skipTlsVerify": req.SkipTLSVerify, "anonymous": req.Anonymous,
			"authMethod": req.authMethod(), "appId": req.AppID, "result": res.Message}}
	if err := s.audit.Record(ctx, ev); err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// describeGitError turns transport and server failures into one plain sentence.
func describeGitError(err error) string {
	var certErr *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	msg := err.Error()
	switch {
	case errors.Is(err, gitprovider.ErrNoToken):
		return "this connection has no access token. Add one to the connection to allow this."
	case errors.Is(err, gitprovider.ErrAppRejected):
		return "GitHub rejected the App's credentials. Check the App ID, and that the private key is the App's and wasn't deleted."
	case errors.Is(err, gitprovider.ErrNotInstalled):
		return msg + ". Install the App there, or add the repo to its installation."
	case errors.Is(err, gitprovider.ErrUnauthorized):
		return "the server rejected the access token. Check it hasn't expired and has read access."
	case errors.Is(err, gitprovider.ErrNotFound):
		return "the repo wasn't found, or the token can't see it."
	case errors.As(err, &certErr), errors.As(err, &unknown), strings.Contains(msg, "certificate"):
		return "the server's certificate isn't trusted. Use a trusted certificate, or turn on Skip certificate checks."
	case strings.Contains(msg, "no such host"):
		return "that server name couldn't be found."
	case strings.Contains(msg, "connection refused"), strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return "the server couldn't be reached from aduana."
	}
	return "the request failed: " + msg
}

func (s *Server) deleteGitConnection(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "connectionID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "git.disconnect", TargetType: "git_connection", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		// Say how many apps stand in the way, rather than leaving it to the foreign key.
		n, err := q.CountGitConnectionApps(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict(fmt.Sprintf("%d %s from this connection. Move %s to another connection or delete %s first",
				n, plural(int(n), "app still builds", "apps still build"), plural(int(n), "it", "them"), plural(int(n), "it", "them")))
		}
		return q.DeleteGitConnection(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// gitWebhook only ever prompts an immediate check of new commits and of CI on waiting ones. It trusts nothing in the payload, so a
// forged body can't name a commit; the signature just stops outsiders causing polling.
func (s *Server) gitWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "connectionID")
	if err != nil {
		slog.WarnContext(r.Context(), "git webhook: invalid connection id in the URL", "path", r.URL.Path, "remote", r.RemoteAddr)
		s.fail(w, r, err)
		return
	}
	// The event and delivery headers name what the Git server sent, so it can be matched
	// against its delivery log: GitHub, Gitea, GitLab and Bitbucket each use their own.
	event := firstHeader(r, "X-GitHub-Event", "X-Gitea-Event", "X-Gitlab-Event", "X-Event-Key")
	delivery := firstHeader(r, "X-GitHub-Delivery", "X-Gitea-Delivery", "X-Gitlab-Event-UUID", "X-Request-UUID")
	log := slog.With("connection", id, "event", event, "delivery", delivery, "remote", r.RemoteAddr)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		log.WarnContext(r.Context(), "git webhook: reading the body", "error", err)
		s.fail(w, r, badRequest("the request body is too large"))
		return
	}
	ctx := audit.WithActor(r.Context(), audit.Actor{Type: "anonymous", Label: "git webhook"})
	ev := audit.Event{Action: "git.webhook", TargetType: "git_connection", TargetID: id.String()}
	c, err := s.q.GetGitConnection(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			log.WarnContext(r.Context(), "git webhook: no git connection has this id")
		} else {
			log.ErrorContext(r.Context(), "git webhook: reading the git connection", "error", err)
		}
		s.fail(w, r, errNotFound)
		return
	}
	log = log.With("name", c.Name)
	secret, err := s.keys.DecryptSecret(c.WebhookCipher, c.WebhookDek, aad("git-webhook", c.Name))
	if err != nil {
		log.ErrorContext(r.Context(), "git webhook: opening the webhook secret", "error", err)
		s.internal(w, r, err)
		return
	}
	got := r.Header.Get("X-Hub-Signature-256")
	if got == "" {
		got = r.Header.Get("X-Hub-Signature")
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal([]byte(got), []byte("sha256="+hex.EncodeToString(mac.Sum(nil)))) {
		if got == "" {
			log.WarnContext(r.Context(), "git webhook: unsigned, so it was refused. Set the webhook secret on the Git server")
		} else {
			log.WarnContext(r.Context(), "git webhook: signature did not verify, so it was refused. The Git server's webhook secret doesn't match this connection's")
		}
		if err := s.audit.Deny(ctx, ev); err != nil {
			s.internal(w, r, err)
			return
		}
		writeError(w, http.StatusUnauthorized, "bad_signature", "signature did not verify")
		return
	}
	// Any signed hook, such as a push, a CI status change or a pull request event, prompts
	// every check at once.
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := q.PollConnectionNow(ctx, id); err != nil {
			return err
		}
		if err := q.MarkPRRulesDueForConnection(ctx, id); err != nil {
			return err
		}
		return q.CheckWaitingNow(ctx, id)
	})
	if err != nil {
		log.ErrorContext(r.Context(), "git webhook: scheduling checks", "error", err)
		s.fail(w, r, err)
		return
	}
	log.InfoContext(r.Context(), "git webhook: received, checking this connection's repos now")
	w.WriteHeader(http.StatusNoContent)
}

// firstHeader is the first of the named request headers that's set.
func firstHeader(r *http.Request, names ...string) string {
	for _, n := range names {
		if v := r.Header.Get(n); v != "" {
			return v
		}
	}
	return ""
}

// registryRequest picks the image registry a cluster's builds push to. Its login must be
// able to push there.
type registryRequest struct {
	SourceID uuid.UUID `json:"sourceId"`
}

func (s *Server) setRegistry(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req registryRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.SourceID == uuid.Nil {
		s.fail(w, r, badRequest("choose the image registry builds push to"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "registry.set", TargetType: "cluster", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := q.GetClusterForUpdate(ctx, id)
		if err != nil {
			return err
		}
		src, err := q.GetRegistrySource(ctx, req.SourceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return badRequest("that image registry doesn't exist anymore")
		}
		if err != nil {
			return err
		}
		if anonymousSource(src) {
			return badRequest(src.Name + " has no login, so builds can't push to it. Give it one in Image registries first")
		}
		ev.Changes = map[string]any{"cluster": c.Name, "source": src.Name, "address": src.Address}
		return q.SetRegistrySource(ctx, store.SetRegistrySourceParams{ClusterID: id, SourceID: &req.SourceID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listRegistries(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListRegistries(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"registries": rows}) // Never the password
}

// registryConfig builds a Docker config for a cluster's build registry, in memory only.
func (s *Server) registryConfig(ctx context.Context, reg store.GetRegistryRow) ([]byte, error) {
	if reg.SourceID != nil {
		config, ok, err := s.sourceDockerConfig(ctx, *reg.SourceID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("registry source %s can't sign in", reg.SourceID)
		}
		return config, nil
	}
	password, err := s.keys.DecryptSecret(reg.PasswordCipher, reg.PasswordDek, aad("registry", reg.ClusterID))
	if err != nil {
		return nil, err
	}
	auth := base64.StdEncoding.EncodeToString([]byte(reg.Username + ":" + string(password)))
	return json.Marshal(map[string]any{"auths": map[string]any{reg.Host: map[string]string{"auth": auth}}})
}

type repoRequest struct {
	ConnectionID uuid.UUID `json:"connectionId,omitempty"` // Optional: worked out from the clone URL when unset
	Repo         string    `json:"repo"`
	Branch       string    `json:"branch"`
	Dockerfile   string    `json:"dockerfile"`
	WaitForCI    bool      `json:"waitForCi"` // Build each commit only once its CI checks pass
	builderOptions
	buildOptions
}

// buildOptions are a repo app's docker build settings besides its Dockerfile.
type buildOptions struct {
	Context   string            `json:"context"`   // A folder relative to the repo root; "." is the root
	Target    string            `json:"target"`    // The Dockerfile stage to build; empty builds the last one
	BuildArgs map[string]string `json:"buildArgs"` // On top of the GIT_* and E_* ones the platform adds
}

const maxBuildArgs = 50

var (
	buildArgName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	stageName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
)

// clean checks the options and fills their defaults.
func (o *buildOptions) clean() error {
	c := strings.TrimPrefix(strings.TrimSpace(o.Context), "./")
	if c == "" || c == "." {
		o.Context = "."
	} else {
		clean := path.Clean(c)
		if strings.HasPrefix(c, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
			return badRequest("enter the build context as a folder relative to the repo root, such as services/api")
		}
		o.Context = clean
	}
	if o.Target = strings.TrimSpace(o.Target); o.Target != "" && !stageName.MatchString(o.Target) {
		return badRequest("enter the target as the name of a stage in the Dockerfile, such as runtime")
	}
	if len(o.BuildArgs) > maxBuildArgs {
		return badRequest(fmt.Sprintf("a build takes at most %d build args", maxBuildArgs))
	}
	args := make(map[string]string, len(o.BuildArgs))
	for name, value := range o.BuildArgs {
		name = strings.TrimSpace(name)
		switch {
		case !buildArgName.MatchString(name):
			return badRequest(fmt.Sprintf("%q isn't a valid build arg name. Use letters, digits and _, not starting with a digit", name))
		case strings.HasPrefix(name, "GIT_"):
			return badRequest(fmt.Sprintf("%s is set by each build. Build args can't start with GIT_", name))
		case len(value) > 4096:
			return badRequest(fmt.Sprintf("the value of %s is too long", name))
		}
		args[name] = value
	}
	o.BuildArgs = args
	return nil
}

func (o buildOptions) argsJSON() []byte {
	raw, _ := json.Marshal(o.BuildArgs)
	return raw
}

// linkOptions reads the build options stored on a repo link.
func linkOptions(dir, target string, args []byte) buildOptions {
	o := buildOptions{Context: dir, Target: target, BuildArgs: map[string]string{}}
	_ = json.Unmarshal(args, &o.BuildArgs)
	if o.Context == "" {
		o.Context = "."
	}
	return o
}

// linkRepo connects a new app to its repo. Its first Deploy queues the first build.
func (s *Server) linkRepo(ctx context.Context, q *store.Queries, env store.Environment, app store.App, req *repoRequest) error {
	var err error
	if req.Dockerfile, err = cleanDockerfile(req.Dockerfile); err != nil {
		return err
	}
	if err := req.buildOptions.clean(); err != nil {
		return err
	}
	if err := req.builderOptions.clean(); err != nil {
		return err
	}
	c, provider, info, err := s.resolveRepo(ctx, q, req)
	if err != nil {
		return err
	}
	if req.Branch == "" {
		req.Branch = info.DefaultBranch
	}
	if req.Branch == "" {
		return badRequest("that repo has no default branch yet. Enter a branch")
	}
	// Without a Dockerfile, what the repo holds is worked out by the build. The default branch
	// is there by definition.
	if !req.buildpacks() || req.Branch != info.DefaultBranch {
		if err := checkSource(ctx, provider, c.ID, req.Repo, req.Branch, req.Dockerfile, req.buildpacks()); err != nil {
			return err
		}
	}
	builder, static, script, output := req.columns()
	return q.CreateRepoLink(ctx, store.CreateRepoLinkParams{
		AppID: app.ID, GitConnectionID: c.ID, Repo: req.Repo, Branch: req.Branch, DockerfilePath: req.Dockerfile, WaitForCi: req.WaitForCI,
		BuildContext: req.Context, BuildTarget: req.Target, BuildArgs: req.argsJSON(),
		Builder: builder, StaticSite: static, StaticScript: script, StaticOutput: output,
	})
}

// checkSource refuses a branch that doesn't exist, and a Dockerfile that isn't on it.
func checkSource(ctx context.Context, provider gitprovider.Provider, connection uuid.UUID, repo, branch, dockerfile string, buildpacks bool) error {
	if !buildpacks {
		found, err := provider.HasFile(ctx, repo, branch, dockerfile)
		if err != nil {
			return gitUnreadable(ctx, "we couldn't read that repo", err, "connection", connection, "repo", repo, "branch", branch)
		}
		if found {
			return nil
		}
	}
	// A missing file and a missing branch look the same above, so ask for the branch itself.
	_, err := provider.LatestCommit(ctx, repo, branch)
	switch {
	case errors.Is(err, gitprovider.ErrNotFound):
		return badRequest(fmt.Sprintf("there's no branch called %s in that repo", branch))
	case err != nil:
		return gitUnreadable(ctx, "we couldn't read that repo", err, "connection", connection, "repo", repo, "branch", branch)
	case !buildpacks:
		return &apiError{http.StatusBadRequest, "no_dockerfile", fmt.Sprintf("there's no %s on %s in that repo", dockerfile, branch)}
	}
	return nil
}

// gitUnreadable logs why the Git server didn't answer, for operators, and says it plainly to
// the developer.
func gitUnreadable(ctx context.Context, what string, err error, about ...any) *apiError {
	slog.WarnContext(ctx, "git: "+what, append(about, "error", err)...)
	return badRequest(what + ": " + gitTrouble(err))
}

// gitTrouble says why a Git server couldn't be read, to people who don't run aduana. Admins
// setting up a connection get describeGitError instead.
func gitTrouble(err error) string {
	switch {
	case errors.Is(err, gitprovider.ErrNoToken), errors.Is(err, gitprovider.ErrAppRejected), errors.Is(err, gitprovider.ErrUnauthorized):
		return "aduana isn't allowed to read it. Ask your Platform team to check the Git connection"
	case errors.Is(err, gitprovider.ErrNotFound), errors.Is(err, gitprovider.ErrNotInstalled):
		return "it wasn't found, or aduana isn't allowed to read it. Check the name, or ask your Platform team for access"
	}
	return "the Git server can't be reached right now. Try again in a moment"
}

// resolveRepo finds the Git connection that serves the clone URL in req.Repo, so
// developers never pick a server. Connections on the URL's host are tried in turn,
// and the first whose token can open the repo wins. req.Repo becomes the repo path.
func (s *Server) resolveRepo(ctx context.Context, q *store.Queries, req *repoRequest) (store.GitConnection, gitprovider.Provider, gitprovider.RepoInfo, error) {
	var none store.GitConnection
	var candidates []store.GitConnection
	if req.ConnectionID != uuid.Nil {
		c, err := q.GetGitConnection(ctx, req.ConnectionID)
		if err != nil {
			return none, nil, gitprovider.RepoInfo{}, badRequest("that Git connection no longer exists")
		}
		candidates = append(candidates, c)
	} else {
		all, err := q.ListGitConnections(ctx)
		if err != nil {
			return none, nil, gitprovider.RepoInfo{}, err
		}
		for _, row := range all {
			if _, err := gitprovider.RepoFromURL(row.Provider, row.BaseUrl, req.Repo); err != nil {
				continue
			}
			c, err := q.GetGitConnection(ctx, row.ID)
			if err != nil {
				return none, nil, gitprovider.RepoInfo{}, err
			}
			candidates = append(candidates, c)
		}
		if len(candidates) == 0 {
			return none, nil, gitprovider.RepoInfo{}, badRequest("no Git server is set up for that URL. Ask your Platform team to add it")
		}
		// Connections with a token go first: a public repo they can read then gets its
		// higher rate limits, and its PR comments.
		slices.SortStableFunc(candidates, func(a, b store.GitConnection) int {
			switch {
			case a.TokenCipher != nil && b.TokenCipher == nil:
				return -1
			case a.TokenCipher == nil && b.TokenCipher != nil:
				return 1
			}
			return 0
		})
	}
	var lastErr error
	for _, c := range candidates {
		path, err := gitprovider.RepoFromURL(c.Provider, c.BaseUrl, req.Repo)
		// With the connection chosen, the repo may be named as PROJECT/name, as the
		// repo picker does.
		if req.ConnectionID != uuid.Nil && repoPathPattern.MatchString(strings.TrimSpace(req.Repo)) {
			path, err = strings.TrimSpace(req.Repo), nil
		}
		if err != nil {
			lastErr = badRequest(err.Error())
			continue
		}
		if !gitprovider.OwnerAllowed(c.AllowedOwners, path) {
			lastErr = badRequest(fmt.Sprintf("%s isn't one of the projects or organizations allowed on %s. Ask your Platform team to allow it", gitprovider.OwnerOf(path), c.Name))
			continue
		}
		provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
		if err != nil {
			lastErr = err
			continue
		}
		info, err := provider.Repo(ctx, path)
		if err != nil {
			lastErr = gitUnreadable(ctx, "we couldn't open that repo", err, "connection", c.ID, "repo", path)
			continue
		}
		req.Repo = path
		return c, provider, info, nil
	}
	return none, nil, gitprovider.RepoInfo{}, lastErr
}

// gitProvider is the provider for a stored connection. With appID set, the stored secret
// is a GitHub App's private key rather than a token.
func (s *Server) gitProvider(kind, base, name string, cipher, dek []byte, appID *int64, skipTLSVerify bool) (gitprovider.Provider, error) {
	secret, err := s.gitToken(cipher, dek, name)
	if err != nil {
		return nil, err
	}
	auth := gitprovider.Auth{Token: string(secret)}
	if appID != nil {
		auth = gitprovider.Auth{AppID: *appID, AppKey: secret}
	}
	return gitprovider.New(kind, base, auth, skipTLSVerify)
}

// githubAPI is github.com's API, used when a GitHub connection names no server.
const githubAPI = "https://api.github.com"

const errNeedGitToken = "enter an access token, or turn off signing in to read only public repos"

const errNeedAppKey = "paste the GitHub App's private key, the .pem file from the App's settings page"

// gitToken decrypts a connection's token. A connection without one reads public repos
// anonymously, and gets nil.
func (s *Server) gitToken(cipher, dek []byte, name string) ([]byte, error) {
	if cipher == nil {
		return nil, nil
	}
	return s.keys.DecryptSecret(cipher, dek, aad("git-token", name))
}

// encryptGitToken stores no token as NULL columns.
func (s *Server) encryptGitToken(token []byte, name string) ([]byte, []byte, error) {
	if len(token) == 0 {
		return nil, nil, nil
	}
	return s.keys.EncryptSecret(token, aad("git-token", name))
}

// buildCluster picks where an app's builds run: its cluster, or that cluster's build cluster.
func buildCluster(c store.Cluster) uuid.UUID {
	if c.BuildClusterID != nil {
		return *c.BuildClusterID
	}
	return c.ID
}

// Build states a new build starts in: queued, or waiting for the commit's CI.
const (
	buildQueued  = "queued"
	buildWaiting = "waiting"
	// buildFailed is where a build ends when it can't produce an image.
	buildFailed = "failed"
)

// initialBuildStatus is where a build of a new commit starts: waiting, when the app waits
// for CI.
func initialBuildStatus(link store.RepoLink) string {
	if link.WaitForCi {
		return buildWaiting
	}
	return buildQueued
}

// queueBuild starts a build of commit. A commit known only by its ID, such as for Build now,
// keeps the message an earlier build of it recorded.
func (s *Server) queueBuild(ctx context.Context, q *store.Queries, appID uuid.UUID, commit gitprovider.Commit, status string, by *uuid.UUID) (store.Build, error) {
	var none store.Build
	envID, err := q.EnvironmentOfApp(ctx, appID)
	if err != nil {
		return none, err
	}
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return none, err
	}
	cluster, err := q.GetCluster(ctx, env.ClusterID)
	if err != nil {
		return none, err
	}
	reg, err := q.GetRegistry(ctx, cluster.ID)
	if err != nil {
		return none, badRequest("this cluster has no registry yet")
	}
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return none, err
	}
	app, err := q.GetApp(ctx, store.GetAppParams{ID: appID, EnvironmentID: envID})
	if err != nil {
		return none, err
	}
	image := fmt.Sprintf("%s/%s/%s:%s", reg.Host, project.Slug, app.Name, commit.ID[:min(12, len(commit.ID))])
	if commit.Message == "" {
		known, err := q.CommitMessageOf(ctx, store.CommitMessageOfParams{AppID: appID, CommitSha: commit.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return none, err
		}
		commit.Message = known
	}
	if status == buildWaiting {
		// Only the newest commit waits; an older one would ship over it.
		if _, err := q.SkipAppWaitingBuilds(ctx, store.SkipAppWaitingBuildsParams{AppID: appID, Message: "A newer commit replaced it."}); err != nil {
			return none, err
		}
	}
	// Whoever asked for this build wants the settings as they are now.
	if err := q.UnholdRepoLink(ctx, appID); err != nil {
		return none, err
	}
	b, err := q.CreateBuild(ctx, store.CreateBuildParams{
		AppID: appID, ClusterID: buildCluster(cluster), CommitSha: commit.ID, CommitMessage: truncate(commit.Message, 4000), Image: image, TriggeredBy: by, Status: status,
	})
	if err != nil {
		return none, err
	}
	return b, keepBuildTrace(ctx, q, &b)
}

// keepBuildTrace stores the trace a build was queued in. The worker that later sends the
// build to its cluster continues it, so the build and the deploy after it show up in the
// trace of whoever asked. It does nothing when the caller isn't traced.
func keepBuildTrace(ctx context.Context, q *store.Queries, b *store.Build) error {
	tp := obs.Inject(ctx)
	if tp == "" {
		return nil
	}
	b.TraceContext = tp
	return q.SetBuildTrace(ctx, store.SetBuildTraceParams{ID: b.ID, TraceContext: tp})
}

// startFirstBuild queues a new repo app's first build when someone deploys it. The app
// deploys itself once the build succeeds. It builds the branch's latest commit, or the last
// one seen when the Git server can't be reached. With Wait for CI, it waits for that
// commit's checks first.
func (s *Server) startFirstBuild(ctx context.Context, q *store.Queries, app store.App, by *uuid.UUID) error {
	link, err := q.GetRepoLink(ctx, app.ID)
	if err != nil {
		return err
	}
	c, err := q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		return err
	}
	provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
	if err != nil {
		return err
	}
	commit, err := provider.LatestCommit(ctx, link.Repo, link.Branch)
	if err != nil {
		if link.LastSeenCommit == nil {
			slog.WarnContext(ctx, "builds: reading the branch for a first build", "app", app.ID, "connection", c.ID, "repo", link.Repo, "branch", link.Branch, "error", err)
			return conflict(fmt.Sprintf("we couldn't read %s from the repo to build %s: %s", link.Branch, app.Name, gitTrouble(err)))
		}
		commit = gitprovider.Commit{ID: *link.LastSeenCommit}
	}
	if err := q.SetLastSeenCommit(ctx, store.SetLastSeenCommitParams{AppID: app.ID, LastSeenCommit: &commit.ID}); err != nil {
		return err
	}
	_, err = s.queueBuild(ctx, q, app.ID, commit, initialBuildStatus(link), by)
	return err
}

// RunBuilds polls repos and hands queued builds to connected agents until ctx ends.
func (s *Server) RunBuilds(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	t := time.NewTicker(buildTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "builds", func(ctx context.Context) {
				s.pollRepos(ctx)
				s.checkWaitingBuilds(ctx)
				s.dispatchBuilds(ctx)
				if err := s.expireBuilds(ctx); err != nil && ctx.Err() == nil {
					slog.ErrorContext(ctx, "builds: expiring", "error", err)
				}
			})
		}
	}
}

// expireBuilds gives up on builds their cluster stopped reporting on.
func (s *Server) expireBuilds(ctx context.Context) error {
	silent, err := s.q.SilentBuilds(ctx, int32(buildTimeout/time.Second))
	if err != nil {
		return err
	}
	for _, id := range silent {
		if err := s.failBuild(ctx, id, "The build stopped reporting and timed out.", "dispatched", "running"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) pollRepos(ctx context.Context) {
	links, err := s.q.DueRepoLinks(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "builds: listing repos", "error", err)
		}
		return
	}
	checked := map[string]gitprovider.Commit{} // Apps sharing a repo and branch share one request.
	for _, l := range links {
		if err := s.q.MarkPolled(ctx, l.AppID); err != nil {
			slog.ErrorContext(ctx, "builds: marking poll", "error", err)
			continue
		}
		// A new app waits for its first Deploy, which queues the first build.
		if released, err := s.q.RepoAppReleased(ctx, l.AppID); err != nil || !released {
			continue
		}
		key := l.GitConnectionID.String() + "|" + l.Repo + "|" + l.Branch
		commit, ok := checked[key]
		if !ok {
			conn, err := s.q.GetGitConnection(ctx, l.GitConnectionID)
			if err != nil {
				continue
			}
			provider, err := s.gitProvider(l.Provider, l.BaseUrl, conn.Name, l.TokenCipher, l.TokenDek, l.GithubAppID, l.SkipTlsVerify)
			if err != nil {
				slog.ErrorContext(ctx, "builds: opening token", "error", err)
				continue
			}
			commit, err = provider.LatestCommit(ctx, l.Repo, l.Branch)
			if err != nil {
				slog.WarnContext(ctx, "builds: polling repo", "repo", l.Repo, "error", err)
				continue
			}
			checked[key] = commit
		}
		if l.LastSeenCommit != nil && *l.LastSeenCommit == commit.ID {
			continue
		}
		changes := map[string]any{"commit": commit.ID, "repo": l.Repo}
		if l.WaitForCi {
			changes["waitForCi"] = true
		}
		ev := audit.Event{Action: "build.queue", TargetType: "app", TargetID: l.AppID.String(), Changes: changes}
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
			envID, err := q.EnvironmentOfApp(ctx, l.AppID)
			if err != nil {
				return err
			}
			env, err := q.GetEnvironmentByID(ctx, envID)
			if err != nil {
				return err
			}
			ev.ProjectID = &env.ProjectID
			if err := q.SetLastSeenCommit(ctx, store.SetLastSeenCommitParams{AppID: l.AppID, LastSeenCommit: &commit.ID}); err != nil {
				return err
			}
			status := buildQueued
			if l.WaitForCi {
				status = buildWaiting
			}
			_, err = s.queueBuild(ctx, q, l.AppID, commit, status, nil)
			return err
		})
		if err != nil {
			slog.ErrorContext(ctx, "builds: queueing", "app", l.AppID, "error", err)
		}
	}
}

func (s *Server) dispatchBuilds(ctx context.Context) {
	for _, id := range s.hub.connected() {
		for {
			// Starting a build starts its deploy run, and tells webhooks so.
			var b store.Build
			err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
				q := store.New(tx)
				var err error
				if b, err = q.ClaimQueuedBuild(ctx, id); err != nil {
					return err
				}
				_, err = startRun(ctx, q, store.CreateRunParams{AppID: b.AppID, Kind: kindDeploy, Status: runBuilding, BuildID: &b.ID, TriggeredBy: b.TriggeredBy})
				return err
			})
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if err != nil {
				slog.ErrorContext(ctx, "builds: claiming", "error", err)
				break
			}
			// Continues the trace of whoever queued the build, if there is one.
			sendCtx, span := s.work(obs.Extract(ctx, b.TraceContext), "build dispatch",
				attribute.String("aduana.build.id", b.ID.String()), attribute.String("aduana.build.kind", b.Kind), attribute.String("aduana.cluster.id", id.String()))
			err = s.sendBuild(sendCtx, id, b)
			if err != nil {
				slog.ErrorContext(sendCtx, "builds: sending", "build", b.ID, "error", err)
				message := "The build couldn't be started."
				var refused buildRefused
				if errors.As(err, &refused) {
					message = string(refused)
				}
				if err := s.failBuild(sendCtx, b.ID, message, "dispatched"); err != nil {
					slog.ErrorContext(sendCtx, "builds: failing", "error", err)
				}
			}
			finish(span, err)
		}
	}
}

// minBuildOptionsAgent is the first agent that builds from a context folder or a target stage.
const minBuildOptionsAgent = "0.10.0"

// buildRefused is why a build can't start, said to the people who own the app.
type buildRefused string

func (e buildRefused) Error() string { return string(e) }

func (s *Server) sendBuild(ctx context.Context, clusterID uuid.UUID, b store.Build) error {
	if b.Kind == buildKindRebase {
		return s.sendRebase(ctx, clusterID, b)
	}
	link, err := s.q.GetRepoLink(ctx, b.AppID)
	if err != nil {
		return err
	}
	if b.Kind == buildKindRebuild && b.SettingsHash != buildSettings(link) {
		return buildRefused(errSettingsChanged)
	}
	conn, err := s.q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		return err
	}
	provider, err := s.gitProvider(conn.Provider, conn.BaseUrl, conn.Name, conn.TokenCipher, conn.TokenDek, conn.GithubAppID, conn.SkipTlsVerify)
	if err != nil {
		return err
	}
	// The server says how to clone, rather than aduana guessing the URL layout.
	repoInfo, err := provider.Repo(ctx, link.Repo)
	if err != nil {
		return err
	}
	// The stored token, or for a GitHub App a fresh one that can only read this repo.
	token, err := provider.CloneToken(ctx, link.Repo)
	if err != nil {
		return err
	}
	envID, err := s.q.EnvironmentOfApp(ctx, b.AppID)
	if err != nil {
		return err
	}
	env, err := s.q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return err
	}
	// Images go to the app cluster's registry, even from a separate build cluster.
	reg, err := s.q.GetRegistry(ctx, env.ClusterID)
	if err != nil {
		return err
	}
	config, err := s.registryConfig(ctx, reg)
	if err != nil {
		return err
	}
	cluster, err := s.q.GetCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	payload := &agentv1.BuildPayload{
		BuildId: b.ID.String(), ClusterId: clusterID.String(), CloneUrl: repoInfo.CloneURL, Branch: link.Branch,
		Commit: b.CommitSha, Dockerfile: link.DockerfilePath, Image: b.Image, InsecureRegistry: reg.Insecure, GitUsername: provider.GitUsername(), SkipTlsVerify: conn.SkipTlsVerify, GitAuth: gitAuth(conn.Provider, token == ""),
	}
	payload.RepoOwner, payload.RepoName, _ = strings.Cut(link.Repo, "/")
	if payload.BuildArgs, err = s.systemBuildArgs(ctx, env, b); err != nil {
		return err
	}
	// The app's own build args win over the E_* ones; the agent keeps GIT_* to itself.
	opts := linkOptions(link.BuildContext, link.BuildTarget, link.BuildArgs)
	for k, v := range opts.BuildArgs {
		payload.BuildArgs[k] = v
	}
	payload.BuildContext, payload.Target = opts.Context, opts.Target
	values := map[string][]byte{"registry_config": config}
	if how := linkBuilder(link.Builder, link.StaticSite, link.StaticScript, link.StaticOutput); how.buildpacks() {
		if !agentAtLeast(cluster.AgentVersion, minBuildpacksAgent) {
			return buildRefused(fmt.Sprintf("building without a Dockerfile needs the build cluster's agent at version %s or later. Ask an admin to upgrade %s", minBuildpacksAgent, cluster.Name))
		}
		if values, err = s.useBuildpacks(ctx, b, link, how, payload, config); err != nil {
			return err
		}
	} else if (opts.Context != "." || opts.Target != "") && !agentAtLeast(cluster.AgentVersion, minBuildOptionsAgent) {
		return buildRefused(fmt.Sprintf("a build context or target needs the build cluster's agent at version %s or later. Ask an admin to upgrade %s", minBuildOptionsAgent, cluster.Name))
	}
	if sc := s.cfg.Scan; sc.Enabled {
		payload.TrivyImage, payload.ScanStorageRequest, payload.ScanStorageLimit = sc.TrivyImage, sc.StorageRequest, sc.StorageLimit
		payload.ScanSecrets = true
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(payload)
	if err != nil {
		return err
	}
	digest, sig := s.keys.SignBuild(raw)
	values["git_token"] = []byte(token) // Empty, not nil, without a token
	toSeal, err := proto.Marshal(&agentv1.SecretValues{Values: values})
	if err != nil {
		return err
	}
	sealed, sealSig, err := s.keys.SealFor(cluster.AgentSealingKey, digest, toSeal)
	if err != nil {
		return err
	}
	return s.hub.send(ctx, clusterID, &agentv1.ServerMessage{Message: &agentv1.ServerMessage_StartBuild{StartBuild: &agentv1.StartBuild{
		Payload: raw, Signature: sig, Secrets: &agentv1.SealedSecrets{Sealed: sealed, Signature: sealSig},
	}}})
}

// recordBuildUpdate is called with what an agent reports. A finished build becomes a new
// revision pinned by digest and deploys at once, which is the point of connecting a repo.
func (s *Server) recordBuildUpdate(ctx context.Context, cluster store.Cluster, u *agentv1.BuildUpdate) error {
	id, err := uuid.Parse(u.BuildId)
	if err != nil {
		return err
	}
	if u.Phase == "running" {
		return s.touchBuild(ctx, cluster, id, u.Log)
	}
	action := "build.succeeded"
	if u.Phase != "succeeded" {
		action = "build.failed"
	}
	ev := audit.Event{Action: action, TargetType: "build", TargetID: id.String()}
	rebased := false
	var kind string
	var dispatched *time.Time
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		// The query matches the sender's cluster, so one cluster can't finish another's build.
		// A build whose app is gone, such as with its PR environment, is gone too.
		b, err := q.GetBuild(ctx, store.GetBuildParams{ID: id, ClusterID: cluster.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			ev.Outcome = audit.OutcomeFailed
			return nil
		}
		if err != nil {
			return err
		}
		// A build someone stopped or the platform gave up on stays so, whatever the agent
		// reports later, and nothing happened that belongs on record.
		if b.Status != "dispatched" && b.Status != "running" {
			return audit.ErrNoChange
		}
		kind, dispatched = b.Kind, b.DispatchedAt
		// Chunks are whole lines, so a secret is never split between two.
		if err := q.AppendBuildLog(ctx, store.AppendBuildLogParams{Chunk: s.maskLog(ctx, u.Log), ID: id}); err != nil {
			return err
		}
		ok := u.Phase == "succeeded" && strings.HasPrefix(u.Digest, "sha256:")
		status := "failed"
		if ok {
			status = "succeeded"
		}
		if err := q.FinishBuild(ctx, store.FinishBuildParams{ID: id, Status: status, ImageDigest: u.Digest, Message: truncate(u.Message, 1000)}); err != nil {
			return err
		}
		// A rebase keeps the base image the platform chose, whatever the cluster says.
		if ok && u.BaseImage != "" && b.Kind != buildKindRebase {
			if err := q.SetBuildBaseImage(ctx, store.SetBuildBaseImageParams{ID: id, BaseImage: truncate(u.BaseImage, 512), Runtimes: scan.KnownRuntimes(u.Runtimes)}); err != nil {
				return err
			}
		}
		envID, err := q.EnvironmentOfApp(ctx, b.AppID)
		if err != nil {
			return err
		}
		changes, err := buildChanges(ctx, q, envID, b)
		if err != nil {
			return err
		}
		changes["digest"] = u.Digest
		if !ok {
			changes["reason"] = truncate(u.Message, 1000)
		}
		ev.Changes = changes
		env, err := q.GetEnvironmentByID(ctx, envID)
		if err != nil {
			return err
		}
		ev.ProjectID = &env.ProjectID
		if err := notifyAgent(ctx, q, agentEvent{Env: envID}); err != nil {
			return err
		}
		if !ok {
			return nil
		}
		if patchesRunning(b) {
			// A rebuild's own Job scans its image, as any build's does.
			if b.Kind == buildKindRebase {
				if err := s.scanRebase(ctx, q, env, b, u.Digest); err != nil {
					return err
				}
				rebased = true
			}
			_, err = s.deployRebaseGated(ctx, q, envID, b, u.Digest, ev)
			return err
		}
		return s.deployBuild(ctx, q, envID, b, u.Digest)
	})
	if errors.Is(err, audit.ErrNoChange) {
		return nil
	}
	if err == nil && dispatched != nil {
		s.own.buildDuration.Record(ctx, time.Since(*dispatched).Seconds(), metric.WithAttributes(
			attribute.String("aduana.build.kind", kind), attribute.String("aduana.outcome", u.Phase)))
	}
	if err == nil && rebased {
		s.kickScans()
	}
	return err
}

func (s *Server) touchBuild(ctx context.Context, cluster store.Cluster, id uuid.UUID, chunk string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		b, err := q.GetBuild(ctx, store.GetBuildParams{ID: id, ClusterID: cluster.ID})
		if err != nil {
			return err
		}
		if b.Status != "dispatched" && b.Status != "running" {
			return nil
		}
		return q.AppendBuildLog(ctx, store.AppendBuildLogParams{Chunk: s.maskLog(ctx, chunk), ID: id})
	})
}

func (s *Server) deployBuild(ctx context.Context, q *store.Queries, envID uuid.UUID, b store.Build, digest string) error {
	_, err := s.deployBuildGated(ctx, q, envID, b, digest)
	return err
}

// deployBuildGated deploys a build's image once the app's security gate lets it through. A
// build whose scan hasn't been matched yet is held, and nothing changes. New code ships with
// the settings the app runs now: ones saved but not deployed stay pending, on the new image.
// Where deploys need approval they're part of what is asked for, since the request names one
// revision, and its summary says so.
func (s *Server) deployBuildGated(ctx context.Context, q *store.Queries, envID uuid.UUID, b store.Build, digest string) (gateVerdict, error) {
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return gateVerdict{}, err
	}
	locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
	if err != nil {
		return gateVerdict{}, err
	}
	app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: b.AppID, EnvironmentID: envID})
	if err != nil {
		return gateVerdict{}, err
	}
	raw, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: app.ID, Number: app.LatestRevision})
	if err != nil {
		return gateVerdict{}, err
	}
	var spec render.AppSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return gateVerdict{}, err
	}
	repo, _, _ := strings.Cut(b.Image[strings.LastIndex(b.Image, "/"):], ":")
	spec.Image = b.Image[:strings.LastIndex(b.Image, "/")] + repo + "@" + digest
	spec.ImageBuilder = imageBuilder(b.Builder)
	v, err := s.gateBuild(ctx, q, locked, app, b, spec.Image)
	if err != nil || !v.passed() {
		return v, err
	}
	if app.DeployedRevision != nil && !locked.RequireApproval {
		_, err = s.shipBuilt(ctx, q, locked, app, spec.Image, b.Builder, false, b.TriggeredBy, "", runOpts{kind: kindDeploy, buildID: &b.ID})
		return v, err
	}
	edited := app.DeployedRevision != nil && *app.DeployedRevision != app.LatestRevision
	next, err := json.Marshal(spec)
	if err != nil {
		return v, err
	}
	number := app.LatestRevision + 1
	if err := newRevisionBy(ctx, q, app.ID, number, next, b.TriggeredBy); err != nil {
		return v, err
	}
	app.LatestRevision = number
	// A first build was queued by a Deploy, which approval already covered.
	if locked.RequireApproval && app.DeployedRevision != nil {
		summary := fmt.Sprintf("Deploy %s at %s", app.Name, b.CommitSha[:min(12, len(b.CommitSha))])
		if edited {
			summary += ", with its settings that weren't deployed yet"
		}
		if err := requestApp(ctx, q, locked, app, summary, b.TriggeredBy); err != nil {
			return v, err
		}
		return v, awaitApproval(ctx, q, app.ID, b.ID, false)
	}
	_, err = s.shipAppAs(ctx, q, locked, app, b.TriggeredBy, "", runOpts{kind: kindDeploy, buildID: &b.ID})
	return v, err
}

func (s *Server) listBuilds(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	rows, err := s.q.ListBuilds(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	scans, err := s.buildScans(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	gates, err := s.q.AppBuildGates(r.Context(), app.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	gateOf := map[uuid.UUID]*store.AppBuildGatesRow{}
	for i := range gates {
		gateOf[gates[i].BuildID] = &gates[i]
	}
	type buildView struct {
		store.ListBuildsRow
		CiChecks json.RawMessage         `json:"ciChecks"`
		Scan     *scanSummary            `json:"scan,omitempty"` // Unset when the build's image wasn't scanned
		Gate     *store.AppBuildGatesRow `json:"gate,omitempty"` // Set when the security gate held or refused its deploy
	}
	builds := make([]buildView, len(rows))
	masker := s.logMasker(r.Context())
	for i, row := range rows {
		row.Log = masker.Mask(row.Log) // Logs stored before a rule existed
		builds[i] = buildView{row, json.RawMessage(row.CiChecks), scans[row.ID], gateOf[row.ID]}
	}
	link, err := s.q.GetRepoLink(r.Context(), app.ID)
	var repo any
	if err == nil {
		opts := linkOptions(link.BuildContext, link.BuildTarget, link.BuildArgs)
		repo = map[string]any{"repo": link.Repo, "branch": link.Branch, "dockerfile": link.DockerfilePath, "lastSeenCommit": link.LastSeenCommit, "waitForCi": link.WaitForCi,
			"context": opts.Context, "target": opts.Target, "buildArgs": opts.BuildArgs}
	}
	writeJSON(w, http.StatusOK, map[string]any{"builds": builds, "repo": repo})
}

// startBuild builds the branch's latest commit on request. It asks the Git server first, so
// a push the poller and webhooks haven't seen yet is built too; when the Git server can't be
// reached, it builds the last commit seen. An app that doesn't follow its branch builds the
// commit it was given. It doesn't wait for CI: a person chose to build, and a commit still
// waiting is built now instead.
func (s *Server) startBuild(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	// Ask the Git server before the transaction, so a slow one doesn't hold it open.
	latest, fetched := s.latestCommit(ctx, app.ID)
	ev := audit.Event{Action: "build.queue", TargetType: "app", TargetID: app.ID.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		link, err := q.GetRepoLink(ctx, app.ID)
		if err != nil {
			return conflict("this app isn't linked to a repo")
		}
		released, err := q.RepoAppReleased(ctx, app.ID)
		if err != nil {
			return err
		}
		if !released {
			return conflict("deploy this app to start its first build")
		}
		commit := latest
		if !fetched || !link.Follow {
			if link.LastSeenCommit == nil {
				return conflict("the branch couldn't be read from the repo. Try again in a moment")
			}
			commit = gitprovider.Commit{ID: *link.LastSeenCommit}
		} else if err := q.SetLastSeenCommit(ctx, store.SetLastSeenCommitParams{AppID: app.ID, LastSeenCommit: &commit.ID}); err != nil {
			// Recorded as seen, so the poller doesn't queue the same commit again.
			return err
		}
		skipped, err := q.SkipAppWaitingBuilds(ctx, store.SkipAppWaitingBuildsParams{AppID: app.ID, Message: "Built without waiting for CI."})
		if err != nil {
			return err
		}
		changes := map[string]any{"commit": commit.ID}
		if len(skipped) > 0 {
			changes["skippedCi"] = true
		}
		ev.Changes = changes
		_, err = s.queueBuild(ctx, q, app.ID, commit, buildQueued, &by)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// latestCommit asks the Git server for the newest commit on a repo app's branch. It reports
// false, and logs why, when the app doesn't follow its branch or the server can't be reached.
func (s *Server) latestCommit(ctx context.Context, appID uuid.UUID) (gitprovider.Commit, bool) {
	link, err := s.q.GetRepoLink(ctx, appID)
	if err != nil || !link.Follow {
		return gitprovider.Commit{}, false
	}
	c, err := s.q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		slog.ErrorContext(ctx, "builds: reading git connection", "app", appID, "connection", link.GitConnectionID, "error", err)
		return gitprovider.Commit{}, false
	}
	provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
	if err != nil {
		slog.ErrorContext(ctx, "builds: opening token", "app", appID, "connection", c.ID, "error", err)
		return gitprovider.Commit{}, false
	}
	commit, err := provider.LatestCommit(ctx, link.Repo, link.Branch)
	if err != nil {
		slog.WarnContext(ctx, "builds: reading the latest commit for Build now", "app", appID, "repo", link.Repo, "branch", link.Branch, "error", err)
		return gitprovider.Commit{}, false
	}
	return commit, true
}

// stopBuild ends a build that hasn't finished. The agent isn't told, so its pod may run on,
// but anything it reports afterwards is ignored and never deploys.
func (s *Server) stopBuild(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "buildID"))
	if err != nil {
		s.fail(w, r, badRequest("invalid build id"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "build.stop", TargetType: "build", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		return stopOpenBuild(ctx, q, app.ID, id, ev)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func stopOpenBuild(ctx context.Context, q *store.Queries, appID, id uuid.UUID, ev *audit.Event) error {
	b, err := q.GetAppBuild(ctx, store.GetAppBuildParams{ID: id, AppID: appID})
	if errors.Is(err, pgx.ErrNoRows) {
		return &apiError{http.StatusNotFound, "not_found", "build not found"}
	}
	if err != nil {
		return err
	}
	message := "Stopped by a person."
	if b.Status == "waiting" {
		message = stoppedWaitingForCI
	}
	if _, err := q.StopAppBuild(ctx, store.StopAppBuildParams{ID: id, AppID: appID, Message: message}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return conflict("this build already finished")
		}
		return err
	}
	ev.Changes = map[string]any{"commit": b.CommitSha, "status": b.Status}
	if patchesRunning(b) {
		// Stopping an update turns it down. It must not start again by itself.
		if err := skipUpdate(ctx, q, b, skipStopped); err != nil {
			return err
		}
	}
	return cancelOnCluster(ctx, q, b)
}

// stoppedWaitingForCI is the message of a build stopped before its CI passed.
const stoppedWaitingForCI = "Stopped while waiting for CI."

// cancelOnCluster tells the agent running a build that was just stopped to delete its Job,
// once the stop commits. A build that hasn't reached a cluster has nothing to cancel.
func cancelOnCluster(ctx context.Context, q *store.Queries, b store.Build) error {
	if b.Status != "dispatched" && b.Status != "running" {
		return nil
	}
	return notifyAgent(ctx, q, agentEvent{Cluster: b.ClusterID, StopBuild: b.ID.String()})
}

// restartBuild builds the same commit again, stopping the old build first if it's still open.
// It doesn't wait for CI, since the person chose to build it.
func (s *Server) restartBuild(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "buildID"))
	if err != nil {
		s.fail(w, r, badRequest("invalid build id"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "build.restart", TargetType: "build", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		b, err := q.GetAppBuild(ctx, store.GetAppBuildParams{ID: id, AppID: app.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return &apiError{http.StatusNotFound, "not_found", "build not found"}
		}
		if err != nil {
			return err
		}
		if _, err := q.StopAppBuild(ctx, store.StopAppBuildParams{ID: id, AppID: app.ID, Message: "Stopped to restart it."}); err == nil {
			if err := cancelOnCluster(ctx, q, b); err != nil {
				return err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if b.Kind == buildKindRebase {
			// Trying again updates to whatever base image is current now.
			env, err := q.GetEnvironmentByID(ctx, app.EnvironmentID)
			if err != nil {
				return err
			}
			_, err = s.queueRebase(ctx, q, env, app.ID, &by, false, ev)
			return err
		}
		ev.Changes = map[string]any{"commit": b.CommitSha}
		_, err = s.queueBuild(ctx, q, app.ID, gitprovider.Commit{ID: b.CommitSha, Message: b.CommitMessage}, buildQueued, &by)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// gitAuth picks how the build sends the token. Bitbucket HTTP access tokens go in an
// Authorization header; GitHub keeps basic auth with the token as the password.
func gitAuth(provider string, anonymous bool) string {
	if anonymous {
		// Agents older than "none" fall back to the credential helper, which git never
		// calls for a public repo.
		return "none"
	}
	if provider == "bitbucket_dc" {
		return "bearer"
	}
	return "basic"
}

// cleanDockerfile accepts a path relative to the repo root, such as docker/api.Dockerfile,
// wherever the build context is.
func cleanDockerfile(p string) (string, error) {
	p = strings.TrimPrefix(strings.TrimSpace(p), "./")
	if p == "" {
		return "Dockerfile", nil
	}
	clean := path.Clean(p)
	if strings.HasPrefix(p, "/") || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasSuffix(p, "/") {
		return "", badRequest("enter the Dockerfile path relative to the repo root, such as docker/Dockerfile")
	}
	return clean, nil
}

type repoUpdate struct {
	Branch     string `json:"branch"`
	Dockerfile string `json:"dockerfile"`
	WaitForCI  *bool  `json:"waitForCi,omitempty"` // Unset keeps it as it is
	// Unset keeps them as they are.
	Context   *string            `json:"context,omitempty"`
	Target    *string            `json:"target,omitempty"`
	BuildArgs *map[string]string `json:"buildArgs,omitempty"`
	// Builder is dockerfile or buildpacks. StaticSite only counts when Builder is set, and
	// then null means it isn't one.
	Builder    *string     `json:"builder,omitempty"`
	StaticSite *staticSite `json:"staticSite,omitempty"`
}

// updateRepo changes the branch a repo app builds, how, and whether it waits for CI. On an
// app that runs, the change waits for a deploy, which then builds the branch's latest commit
// with it. Until then new commits build as before. Deploying Wait for CI turned off builds
// the commit that was waiting.
func (s *Server) updateRepo(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req repoUpdate
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	if req.Dockerfile, err = cleanDockerfile(req.Dockerfile); err != nil {
		s.fail(w, r, err)
		return
	}
	req.Branch = strings.TrimSpace(req.Branch)
	link, err := s.q.GetRepoLink(ctx, app.ID)
	if err != nil {
		s.fail(w, r, conflict("this app isn't linked to a repo"))
		return
	}
	d, err := savedDelivery(ctx, s.q, app)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	saved := *d.Repo
	if req.Branch == "" {
		req.Branch = saved.Branch
	}
	c, err := s.q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	waitForCI := saved.WaitForCI
	if req.WaitForCI != nil {
		waitForCI = *req.WaitForCI
	}
	howBefore, before := asLink(saved.RepoBuildOptions)
	opts := before
	if req.Context != nil {
		opts.Context = *req.Context
	}
	if req.Target != nil {
		opts.Target = *req.Target
	}
	if req.BuildArgs != nil {
		opts.BuildArgs = *req.BuildArgs
	}
	if err := opts.clean(); err != nil {
		s.fail(w, r, err)
		return
	}
	how := howBefore
	if req.Builder != nil {
		how = builderOptions{Builder: *req.Builder, StaticSite: req.StaticSite}
		if err := how.clean(); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	// Only a new branch or Dockerfile needs the repo checked, so the switch works even
	// while the Git server is slow.
	if req.Branch != saved.Branch || !how.buildpacks() && (req.Dockerfile != saved.Dockerfile || howBefore.buildpacks()) {
		provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if err := checkSource(ctx, provider, c.ID, link.Repo, req.Branch, req.Dockerfile, how.buildpacks()); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	changes := map[string]any{
		"branch":     map[string]string{"from": saved.Branch, "to": req.Branch},
		"dockerfile": map[string]string{"from": saved.Dockerfile, "to": req.Dockerfile},
		"waitForCi":  map[string]bool{"from": saved.WaitForCI, "to": waitForCI},
		"context":    map[string]string{"from": before.Context, "to": opts.Context},
		"target":     map[string]string{"from": before.Target, "to": opts.Target},
		// Names only: a build arg's value can be anything, so it stays out of the audit log.
		"buildArgs":  map[string][]string{"from": slices.Sorted(maps.Keys(before.BuildArgs)), "to": slices.Sorted(maps.Keys(opts.BuildArgs))},
		"builder":    map[string]string{"from": howBefore.Builder, "to": how.Builder},
		"staticSite": map[string]*staticSite{"from": howBefore.StaticSite, "to": how.StaticSite},
	}
	next := render.RepoBuild{Branch: req.Branch, WaitForCI: waitForCI, RepoBuildOptions: buildOptionsOf(how, req.Dockerfile, opts)}
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "app.repo.update", TargetType: "app", TargetID: app.ID.String(), Changes: changes}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		locked, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: app.ID, EnvironmentID: app.EnvironmentID})
		if err != nil {
			return err
		}
		return saveDelivery(ctx, q, locked, by, ev, func(d *render.Delivery) error {
			d.Repo = &next
			return nil
		})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fillCommitMessages reads, from the Git server, the messages of deployed commits whose
// builds didn't record one, which is every build made before messages were kept. Each
// message found is stored, so it's read only once. When the server can't be reached, the
// deploys show the commit without its message.
func (s *Server) fillCommitMessages(ctx context.Context, appID uuid.UUID, rows []store.ListDeploymentsRow) {
	var missing []string
	for _, d := range rows {
		if d.CommitSha != "" && d.CommitMessage == "" && !slices.Contains(missing, d.CommitSha) {
			missing = append(missing, d.CommitSha)
		}
	}
	if len(missing) == 0 {
		return
	}
	link, err := s.q.GetRepoLink(ctx, appID)
	if err != nil {
		return
	}
	c, err := s.q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		return
	}
	provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	found := map[string]string{}
	for _, sha := range missing[:min(len(missing), 5)] { // The rest fill in on later views.
		commit, err := provider.CommitByID(ctx, link.Repo, sha)
		if err != nil {
			slog.WarnContext(ctx, "builds: reading a commit message", "repo", link.Repo, "commit", sha, "error", err)
			break
		}
		if commit.Message == "" {
			continue
		}
		message := truncate(commit.Message, 4000)
		if err := s.q.SetCommitMessage(ctx, store.SetCommitMessageParams{AppID: appID, CommitSha: sha, CommitMessage: message}); err != nil {
			slog.ErrorContext(ctx, "builds: storing a commit message", "error", err)
			break
		}
		found[sha] = message
	}
	for i := range rows {
		if m, ok := found[rows[i].CommitSha]; ok {
			rows[i].CommitMessage = m
		}
	}
}

// systemBuildArgs are the app's system variables, from its latest settings, so a
// Dockerfile can read them with ARG as well as the app at runtime.
func (s *Server) systemBuildArgs(ctx context.Context, env store.Environment, b store.Build) (map[string]string, error) {
	app, err := s.q.GetApp(ctx, store.GetAppParams{ID: b.AppID, EnvironmentID: env.ID})
	if err != nil {
		return nil, err
	}
	// A rebuild repeats what runs, without edits nobody deployed.
	revision := app.LatestRevision
	if patchesRunning(b) && app.DeployedRevision != nil {
		revision = *app.DeployedRevision
	}
	project, err := s.q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return nil, err
	}
	raw, err := s.q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: app.ID, Number: revision})
	if err != nil {
		return nil, err
	}
	var spec render.AppSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	spec.Normalize()
	out := map[string]string{}
	for _, v := range render.SystemVariables(systemEnvironment(env, project), render.App{ID: app.ID.String(), Name: app.Name, Spec: spec}) {
		out[v.Name] = v.Value
	}
	return out, nil
}
