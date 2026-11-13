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
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/render"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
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
}

func (s *Server) listGitConnections(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListGitConnections(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": rows})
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
	if req.Token == "" {
		s.fail(w, r, badRequest("enter an access token"))
		return
	}
	webhook, err := secure.NewToken()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	tokenCipher, tokenDEK, err1 := s.keys.EncryptSecret([]byte(req.Token), aad("git-token", name))
	hookCipher, hookDEK, err2 := s.keys.EncryptSecret([]byte(webhook), aad("git-webhook", name))
	if err := errors.Join(err1, err2); err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var c store.GitConnection
	ev := audit.Event{Action: "git.connect", TargetType: "git_connection", TargetID: name,
		Changes: map[string]any{"name": name, "provider": req.Provider, "baseUrl": req.BaseURL, "skipTlsVerify": req.SkipTLSVerify}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		c, err = q.CreateGitConnection(ctx, store.CreateGitConnectionParams{
			Name: name, Provider: req.Provider, BaseUrl: req.BaseURL, TokenCipher: tokenCipher, TokenDek: tokenDEK,
			WebhookCipher: hookCipher, WebhookDek: hookDEK, PollSeconds: req.PollSeconds, SkipTlsVerify: req.SkipTLSVerify, CreatedBy: &by,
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
	if !strings.HasPrefix(req.BaseURL, "http://") && !strings.HasPrefix(req.BaseURL, "https://") {
		return "", badRequest("enter the server's full URL")
	}
	if _, err := gitprovider.New(req.Provider, req.BaseURL, "check", req.SkipTLSVerify); err != nil {
		return "", badRequest("choose Bitbucket Data Center or GitHub")
	}
	if req.PollSeconds == 0 {
		req.PollSeconds = 300
	}
	if req.PollSeconds < 5 {
		return "", badRequest("poll at most every 5 seconds")
	}
	return name, nil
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
		token, err1 := s.keys.DecryptSecret(c.TokenCipher, c.TokenDek, aad("git-token", c.Name))
		webhook, err2 := s.keys.DecryptSecret(c.WebhookCipher, c.WebhookDek, aad("git-webhook", c.Name))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if req.Token != "" {
			token = []byte(req.Token)
		}
		if req.RotateWebhook {
			fresh, err := secure.NewToken()
			if err != nil {
				return err
			}
			newWebhook, webhook = fresh, []byte(fresh)
		}
		tokenCipher, tokenDEK, err1 := s.keys.EncryptSecret(token, aad("git-token", name))
		hookCipher, hookDEK, err2 := s.keys.EncryptSecret(webhook, aad("git-webhook", name))
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		// Names, flags, and whether secrets changed. Never the secrets themselves.
		ev.Changes = map[string]any{
			"before":        map[string]any{"name": c.Name, "provider": c.Provider, "baseUrl": c.BaseUrl, "pollSeconds": c.PollSeconds, "skipTlsVerify": c.SkipTlsVerify},
			"after":         map[string]any{"name": name, "provider": req.Provider, "baseUrl": req.BaseURL, "pollSeconds": req.PollSeconds, "skipTlsVerify": req.SkipTLSVerify},
			"tokenReplaced": req.Token != "", "webhookRotated": req.RotateWebhook,
		}
		if err := q.UpdateGitConnection(ctx, store.UpdateGitConnectionParams{
			ID: id, Name: name, Provider: req.Provider, BaseUrl: req.BaseURL, TokenCipher: tokenCipher, TokenDek: tokenDEK,
			WebhookCipher: hookCipher, WebhookDek: hookDEK, PollSeconds: req.PollSeconds, SkipTlsVerify: req.SkipTLSVerify,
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
	token := req.Token
	if token == "" && req.ConnectionID != nil {
		c, err := s.q.GetGitConnection(ctx, *req.ConnectionID)
		if err != nil {
			s.fail(w, r, errNotFound)
			return
		}
		raw, err := s.keys.DecryptSecret(c.TokenCipher, c.TokenDek, aad("git-token", c.Name))
		if err != nil {
			s.internal(w, r, err)
			return
		}
		token = string(raw)
	}
	if token == "" {
		s.fail(w, r, badRequest("enter an access token"))
		return
	}
	provider, err := gitprovider.New(req.Provider, req.BaseURL, token, req.SkipTLSVerify)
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
	case req.Repo == "":
		res.OK, res.Product, res.Version = true, info.Product, info.Version
		res.Message = "Connected, and the token was accepted."
	default:
		res.Product, res.Version = info.Product, info.Version
		repo, err := provider.Repo(testCtx, req.Repo)
		if err != nil {
			res.Message = "The token works, but " + describeGitError(err)
		} else {
			res.OK, res.DefaultBranch = true, repo.DefaultBranch
			res.Message = "Connected, and the token can read " + req.Repo + "."
		}
	}
	outcome := audit.OutcomeSuccess
	if !res.OK {
		outcome = audit.OutcomeFailed
	}
	ev := audit.Event{Action: "git.test", TargetType: "git_connection", TargetID: req.BaseURL, Outcome: outcome,
		Changes: map[string]any{"baseUrl": req.BaseURL, "provider": req.Provider, "repo": req.Repo, "skipTlsVerify": req.SkipTLSVerify, "result": res.Message}}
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
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error { return q.DeleteGitConnection(ctx, id) })
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// gitWebhook only ever prompts an immediate check. It trusts nothing in the payload, so a
// forged body can't name a commit; the signature just stops outsiders causing polling.
func (s *Server) gitWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "connectionID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.fail(w, r, badRequest("the request body is too large"))
		return
	}
	ctx := audit.WithActor(r.Context(), audit.Actor{Type: "anonymous", Label: "git webhook"})
	ev := audit.Event{Action: "git.webhook", TargetType: "git_connection", TargetID: id.String()}
	c, err := s.q.GetGitConnection(ctx, id)
	if err != nil {
		s.fail(w, r, errNotFound)
		return
	}
	secret, err := s.keys.DecryptSecret(c.WebhookCipher, c.WebhookDek, aad("git-webhook", c.Name))
	if err != nil {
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
		if err := s.audit.Deny(ctx, ev); err != nil {
			s.internal(w, r, err)
			return
		}
		writeError(w, http.StatusUnauthorized, "bad_signature", "signature did not verify")
		return
	}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error { return q.PollConnectionNow(ctx, id) })
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type registryRequest struct {
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
	Insecure bool   `json:"insecure"`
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
	if !hostPattern.MatchString(req.Host) || req.Username == "" || req.Password == "" {
		s.fail(w, r, badRequest("enter the registry host, username, and password"))
		return
	}
	cipher, dek, err := s.keys.EncryptSecret([]byte(req.Password), aad("registry", id))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "registry.set", TargetType: "cluster", TargetID: id.String(),
		Changes: map[string]any{"host": req.Host, "username": req.Username, "insecure": req.Insecure}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if _, err := q.GetClusterForUpdate(ctx, id); err != nil {
			return err
		}
		return q.UpsertRegistry(ctx, store.UpsertRegistryParams{
			ClusterID: id, Host: req.Host, Username: req.Username, PasswordCipher: cipher, PasswordDek: dek, Insecure: req.Insecure,
		})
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

// registryConfig builds a Docker config for one registry, in memory only.
func (s *Server) registryConfig(reg store.Registry) ([]byte, error) {
	password, err := s.keys.DecryptSecret(reg.PasswordCipher, reg.PasswordDek, aad("registry", reg.ClusterID))
	if err != nil {
		return nil, err
	}
	auth := base64.StdEncoding.EncodeToString([]byte(reg.Username + ":" + string(password)))
	return json.Marshal(map[string]any{"auths": map[string]any{reg.Host: map[string]string{"auth": auth}}})
}

type repoRequest struct {
	ConnectionID uuid.UUID `json:"connectionId"`
	Repo         string    `json:"repo"`
	Branch       string    `json:"branch"`
	Dockerfile   string    `json:"dockerfile"`
}

// linkRepo connects a new app to its repo. Its first Deploy queues the first build.
func (s *Server) linkRepo(ctx context.Context, q *store.Queries, env store.Environment, app store.App, req *repoRequest) error {
	var err error
	if req.Dockerfile, err = cleanDockerfile(req.Dockerfile); err != nil {
		return err
	}
	c, err := q.GetGitConnection(ctx, req.ConnectionID)
	if err != nil {
		return badRequest("that Git connection no longer exists")
	}
	provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.SkipTlsVerify)
	if err != nil {
		return err
	}
	if req.Repo, err = gitprovider.RepoFromURL(c.Provider, c.BaseUrl, req.Repo); err != nil {
		return badRequest(err.Error())
	}
	info, err := provider.Repo(ctx, req.Repo)
	if err != nil {
		return badRequest("we couldn't open that repo: " + err.Error())
	}
	if req.Branch == "" {
		req.Branch = info.DefaultBranch
	}
	if req.Branch == "" {
		return badRequest("that repo has no default branch yet. Enter a branch")
	}
	found, err := provider.HasFile(ctx, req.Repo, req.Branch, req.Dockerfile)
	if err != nil {
		return badRequest("we couldn't read that repo: " + err.Error())
	}
	if !found {
		return badRequest(fmt.Sprintf("there's no %s on %s in that repo", req.Dockerfile, req.Branch))
	}
	return q.CreateRepoLink(ctx, store.CreateRepoLinkParams{
		AppID: app.ID, GitConnectionID: c.ID, Repo: req.Repo, Branch: req.Branch, DockerfilePath: req.Dockerfile,
	})
}

func (s *Server) gitProvider(kind, base, name string, cipher, dek []byte, skipTLSVerify bool) (gitprovider.Provider, error) {
	token, err := s.keys.DecryptSecret(cipher, dek, aad("git-token", name))
	if err != nil {
		return nil, err
	}
	return gitprovider.New(kind, base, string(token), skipTLSVerify)
}

// buildCluster picks where an app's builds run: its cluster, or that cluster's build cluster.
func buildCluster(c store.Cluster) uuid.UUID {
	if c.BuildClusterID != nil {
		return *c.BuildClusterID
	}
	return c.ID
}

func (s *Server) queueBuild(ctx context.Context, q *store.Queries, appID uuid.UUID, commit string, by *uuid.UUID) (store.Build, error) {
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
	image := fmt.Sprintf("%s/%s/%s:%s", reg.Host, project.Slug, app.Name, commit[:min(12, len(commit))])
	return q.CreateBuild(ctx, store.CreateBuildParams{AppID: appID, ClusterID: buildCluster(cluster), CommitSha: commit, Image: image, TriggeredBy: by})
}

// startFirstBuild queues a new repo app's first build when someone deploys it. The app
// deploys itself once the build succeeds. It builds the branch's latest commit, or the last
// one seen when the Git server can't be reached.
func (s *Server) startFirstBuild(ctx context.Context, q *store.Queries, app store.App, by *uuid.UUID) error {
	link, err := q.GetRepoLink(ctx, app.ID)
	if err != nil {
		return err
	}
	c, err := q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		return err
	}
	provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.SkipTlsVerify)
	if err != nil {
		return err
	}
	commit, err := provider.LatestCommit(ctx, link.Repo, link.Branch)
	if err != nil {
		if link.LastSeenCommit == nil {
			return conflict(fmt.Sprintf("we couldn't read %s from the repo to build %s: %s", link.Branch, app.Name, err))
		}
		commit = *link.LastSeenCommit
	}
	if err := q.SetLastSeenCommit(ctx, store.SetLastSeenCommitParams{AppID: app.ID, LastSeenCommit: &commit}); err != nil {
		return err
	}
	_, err = s.queueBuild(ctx, q, app.ID, commit, by)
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
			s.pollRepos(ctx)
			s.dispatchBuilds(ctx)
			if _, err := s.q.ExpireBuilds(ctx); err != nil && ctx.Err() == nil {
				slog.Error("builds: expiring", "error", err)
			}
		}
	}
}

func (s *Server) pollRepos(ctx context.Context) {
	links, err := s.q.DueRepoLinks(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("builds: listing repos", "error", err)
		}
		return
	}
	checked := map[string]string{} // Apps sharing a repo and branch share one request.
	for _, l := range links {
		if err := s.q.MarkPolled(ctx, l.AppID); err != nil {
			slog.Error("builds: marking poll", "error", err)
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
			provider, err := s.gitProvider(l.Provider, l.BaseUrl, conn.Name, l.TokenCipher, l.TokenDek, l.SkipTlsVerify)
			if err != nil {
				slog.Error("builds: opening token", "error", err)
				continue
			}
			commit, err = provider.LatestCommit(ctx, l.Repo, l.Branch)
			if err != nil {
				slog.Warn("builds: polling repo", "repo", l.Repo, "error", err)
				continue
			}
			checked[key] = commit
		}
		if l.LastSeenCommit != nil && *l.LastSeenCommit == commit {
			continue
		}
		ev := audit.Event{Action: "build.queue", TargetType: "app", TargetID: l.AppID.String(), Changes: map[string]any{"commit": commit, "repo": l.Repo}}
		err := s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
			if err := q.SetLastSeenCommit(ctx, store.SetLastSeenCommitParams{AppID: l.AppID, LastSeenCommit: &commit}); err != nil {
				return err
			}
			_, err := s.queueBuild(ctx, q, l.AppID, commit, nil)
			return err
		})
		if err != nil {
			slog.Error("builds: queueing", "app", l.AppID, "error", err)
		}
	}
}

func (s *Server) dispatchBuilds(ctx context.Context) {
	for _, id := range s.hub.connected() {
		for {
			b, err := s.q.ClaimQueuedBuild(ctx, id)
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if err != nil {
				slog.Error("builds: claiming", "error", err)
				break
			}
			if err := s.sendBuild(ctx, id, b); err != nil {
				slog.Error("builds: sending", "build", b.ID, "error", err)
				if err := s.q.FinishBuild(ctx, store.FinishBuildParams{ID: b.ID, Status: "failed", Message: "The build couldn't be started."}); err != nil {
					slog.Error("builds: failing", "error", err)
				}
			}
		}
	}
}

func (s *Server) sendBuild(ctx context.Context, clusterID uuid.UUID, b store.Build) error {
	link, err := s.q.GetRepoLink(ctx, b.AppID)
	if err != nil {
		return err
	}
	conn, err := s.q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		return err
	}
	provider, err := s.gitProvider(conn.Provider, conn.BaseUrl, conn.Name, conn.TokenCipher, conn.TokenDek, conn.SkipTlsVerify)
	if err != nil {
		return err
	}
	// The server says how to clone, rather than aduana guessing the URL layout.
	repoInfo, err := provider.Repo(ctx, link.Repo)
	if err != nil {
		return err
	}
	token, err := s.keys.DecryptSecret(conn.TokenCipher, conn.TokenDek, aad("git-token", conn.Name))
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
	config, err := s.registryConfig(reg)
	if err != nil {
		return err
	}
	cluster, err := s.q.GetCluster(ctx, clusterID)
	if err != nil {
		return err
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(&agentv1.BuildPayload{
		BuildId: b.ID.String(), ClusterId: clusterID.String(), CloneUrl: repoInfo.CloneURL, Branch: link.Branch,
		Commit: b.CommitSha, Dockerfile: link.DockerfilePath, Image: b.Image, InsecureRegistry: reg.Insecure, GitUsername: provider.GitUsername(), SkipTlsVerify: conn.SkipTlsVerify, GitAuth: gitAuth(conn.Provider),
	})
	if err != nil {
		return err
	}
	digest, sig := s.keys.SignBuild(raw)
	values, err := proto.Marshal(&agentv1.SecretValues{Values: map[string][]byte{"git_token": token, "registry_config": config}})
	if err != nil {
		return err
	}
	sealed, sealSig, err := s.keys.SealFor(cluster.AgentSealingKey, digest, values)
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
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		// The query matches the sender's cluster, so one cluster can't finish another's build.
		b, err := q.GetBuild(ctx, store.GetBuildParams{ID: id, ClusterID: cluster.ID})
		if err != nil {
			return err
		}
		if err := q.AppendBuildLog(ctx, store.AppendBuildLogParams{Chunk: u.Log, ID: id}); err != nil {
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
		ev.Changes = map[string]any{"commit": b.CommitSha, "digest": u.Digest, "triggeredBy": b.TriggeredBy}
		envID, err := q.EnvironmentOfApp(ctx, b.AppID)
		if err != nil {
			return err
		}
		if err := notifyAgent(ctx, q, agentEvent{Env: envID}); err != nil {
			return err
		}
		if !ok {
			return nil
		}
		return s.deployBuild(ctx, q, envID, b, u.Digest)
	})
}

func (s *Server) touchBuild(ctx context.Context, cluster store.Cluster, id uuid.UUID, chunk string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if _, err := q.GetBuild(ctx, store.GetBuildParams{ID: id, ClusterID: cluster.ID}); err != nil {
			return err
		}
		return q.AppendBuildLog(ctx, store.AppendBuildLogParams{Chunk: chunk, ID: id})
	})
}

func (s *Server) deployBuild(ctx context.Context, q *store.Queries, envID uuid.UUID, b store.Build, digest string) error {
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return err
	}
	locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
	if err != nil {
		return err
	}
	app, err := q.GetAppForUpdate(ctx, store.GetAppForUpdateParams{ID: b.AppID, EnvironmentID: envID})
	if err != nil {
		return err
	}
	raw, err := q.RevisionSpec(ctx, store.RevisionSpecParams{AppID: app.ID, Number: app.LatestRevision})
	if err != nil {
		return err
	}
	var spec render.AppSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	repo, _, _ := strings.Cut(b.Image[strings.LastIndex(b.Image, "/"):], ":")
	spec.Image = b.Image[:strings.LastIndex(b.Image, "/")] + repo + "@" + digest
	next, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	number := app.LatestRevision + 1
	if err := newRevisionBy(ctx, q, app.ID, number, next, b.TriggeredBy); err != nil {
		return err
	}
	app.LatestRevision = number
	// A first build was queued by a Deploy, which approval already covered.
	if locked.RequireApproval && app.DeployedRevision != nil {
		return requestApp(ctx, q, locked, app, fmt.Sprintf("Deploy %s at %s", app.Name, b.CommitSha[:min(12, len(b.CommitSha))]), b.TriggeredBy)
	}
	_, err = s.shipApp(ctx, q, locked, app, b.TriggeredBy, "")
	return err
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
	link, err := s.q.GetRepoLink(r.Context(), app.ID)
	var repo any
	if err == nil {
		repo = map[string]any{"repo": link.Repo, "branch": link.Branch, "dockerfile": link.DockerfilePath, "lastSeenCommit": link.LastSeenCommit}
	}
	writeJSON(w, http.StatusOK, map[string]any{"builds": rows, "repo": repo})
}

// startBuild rebuilds the latest commit on request.
func (s *Server) startBuild(w http.ResponseWriter, r *http.Request) {
	app, err := s.appFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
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
		if link.LastSeenCommit == nil {
			return conflict("the first commit hasn't been seen yet")
		}
		ev.Changes = map[string]any{"commit": *link.LastSeenCommit}
		_, err = s.queueBuild(ctx, q, app.ID, *link.LastSeenCommit, &by)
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
func gitAuth(provider string) string {
	if provider == "bitbucket_dc" {
		return "bearer"
	}
	return "basic"
}

// cleanDockerfile accepts a path relative to the repo root, such as docker/api.Dockerfile.
// The build context stays the repo root.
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
}

// updateRepo changes the branch or Dockerfile a repo app builds from. The next commit
// check picks up the branch; Build now uses the new settings at once.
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
	if req.Branch == "" {
		req.Branch = link.Branch
	}
	c, err := s.q.GetGitConnection(ctx, link.GitConnectionID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	provider, err := s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.SkipTlsVerify)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	found, err := provider.HasFile(ctx, link.Repo, req.Branch, req.Dockerfile)
	if err != nil {
		s.fail(w, r, badRequest("we couldn't read that repo: "+err.Error()))
		return
	}
	if !found {
		s.fail(w, r, badRequest(fmt.Sprintf("there's no %s on %s in that repo", req.Dockerfile, req.Branch)))
		return
	}
	ev := audit.Event{Action: "app.repo.update", TargetType: "app", TargetID: app.ID.String(), Changes: map[string]any{
		"branch":     map[string]string{"from": link.Branch, "to": req.Branch},
		"dockerfile": map[string]string{"from": link.DockerfilePath, "to": req.Dockerfile},
	}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		return q.UpdateRepoLink(ctx, store.UpdateRepoLinkParams{AppID: app.ID, Branch: req.Branch, DockerfilePath: req.Dockerfile})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
