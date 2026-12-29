package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/gitprovider"
	"aduana/backend/internal/render"
	"aduana/backend/internal/secretstore"
	"aduana/backend/internal/store"
)

// PR environments: an environment with an enabled rule gets a copy of itself for each
// open pull request that targets the rule's branch, in a repo its apps build from, unless
// the PR is a draft, comes from a fork, or was opened by a bot. The copy builds those apps
// from the PR's branch and runs the base's builds of everything else. It goes away when
// the PR is merged or closed, or stops qualifying.
//
// Nothing here trusts a webhook's payload. A rule asks the Git server which PRs are open,
// every minute or as soon as a webhook arrives, and brings its environments in line.

const (
	prTick       = 10 * time.Second
	prCheckEvery = time.Minute
	prDefaultMax = 1
)

// Where a tracked pull request stands. See migration 00048.
const (
	prActive    = "active"
	prSkipped   = "skipped"
	prDismissed = "dismissed"
	prClosed    = "closed"
)

// prCommentMarker starts every comment aduana leaves on a PR.
const prCommentMarker = "<!-- aduana:pr-environment -->"

// --- The rule ---

type prRuleRequest struct {
	Enabled         bool     `json:"enabled"`
	TargetBranch    string   `json:"targetBranch"`
	MaxEnvironments int32    `json:"maxEnvironments"`
	CommentOnPR     bool     `json:"commentOnPr"`
	IgnoredAuthors  []string `json:"ignoredAuthors"`
}

type prTriggerApp struct {
	Name       string `json:"name"`
	Repo       string `json:"repo"`
	Connection string `json:"connection"`
	Deployed   bool   `json:"deployed"`
}

type prRuleView struct {
	// Rule is nil until someone saves one.
	Rule *store.PrEnvironmentRule `json:"rule"`
	// Branches are the ones the environment's repo apps build from, to pick a target from.
	Branches []string `json:"branches"`
	// TriggerApps build the PR's branch in a PR environment.
	TriggerApps  []prTriggerApp        `json:"triggerApps"`
	PullRequests []store.PrEnvironment `json:"pullRequests"`
}

func (s *Server) getPRRule(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	view, err := s.prRuleView(r.Context(), s.q, env)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) prRuleView(ctx context.Context, q *store.Queries, env store.Environment) (prRuleView, error) {
	view := prRuleView{Branches: []string{}, TriggerApps: []prTriggerApp{}, PullRequests: []store.PrEnvironment{}}
	rule, err := q.GetPRRule(ctx, env.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return view, err
	}
	if err == nil {
		view.Rule = &rule
	}
	apps, err := q.EnvironmentApps(ctx, env.ID)
	if err != nil {
		return view, err
	}
	for _, a := range apps {
		link, err := q.GetRepoLink(ctx, a.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return view, err
		}
		if !slices.Contains(view.Branches, link.Branch) {
			view.Branches = append(view.Branches, link.Branch)
		}
	}
	slices.Sort(view.Branches)
	if view.Rule != nil {
		triggers, err := q.PRTriggerApps(ctx, store.PRTriggerAppsParams{EnvironmentID: env.ID, Branch: rule.TargetBranch})
		if err != nil {
			return view, err
		}
		for _, t := range triggers {
			view.TriggerApps = append(view.TriggerApps, prTriggerApp{Name: t.Name, Repo: t.Repo, Connection: t.ConnectionName, Deployed: t.DeployedRevision != nil})
		}
	}
	if view.PullRequests, err = q.ListPREnvironments(ctx, env.ID); err != nil {
		return view, err
	}
	return view, nil
}

func (s *Server) setPRRule(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req prRuleRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req.TargetBranch = strings.TrimSpace(req.TargetBranch)
	if req.TargetBranch == "" || len(req.TargetBranch) > 255 || strings.ContainsAny(req.TargetBranch, " ~^:?*[\\") {
		s.fail(w, r, badRequest("enter the branch PRs must target, such as main"))
		return
	}
	if req.MaxEnvironments == 0 {
		req.MaxEnvironments = prDefaultMax
	}
	if req.MaxEnvironments < 1 || req.MaxEnvironments > 50 {
		s.fail(w, r, badRequest("allow between 1 and 50 PR environments at once"))
		return
	}
	authors := []string{}
	for _, a := range req.IgnoredAuthors {
		if a = strings.TrimSpace(a); a != "" && !slices.Contains(authors, a) {
			authors = append(authors, truncate(a, 100))
		}
	}
	if len(authors) > 50 {
		s.fail(w, r, badRequest("ignore at most 50 authors"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "environment.pr_rule_update", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"environment": env.Name, "enabled": req.Enabled, "targetBranch": req.TargetBranch,
			"maxEnvironments": req.MaxEnvironments, "commentOnPr": req.CommentOnPR, "ignoredAuthors": authors}}
	var view prRuleView
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if _, err := q.GetPREnvironmentOf(ctx, &env.ID); err == nil {
			return badRequest("a PR environment can't have PR environments of its own")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if req.Enabled {
			if env.Name == productionEnvironment {
				return badRequest("PR environments can't be made from the " + productionEnvironment + " environment")
			}
			triggers, err := q.PRTriggerApps(ctx, store.PRTriggerAppsParams{EnvironmentID: env.ID, Branch: req.TargetBranch})
			if err != nil {
				return err
			}
			if len(triggers) == 0 {
				return badRequest(fmt.Sprintf("none of this environment's apps build from %s, so no PR would get an environment", req.TargetBranch))
			}
			others, err := q.OtherPRRulesOnBranch(ctx, store.OtherPRRulesOnBranchParams{ProjectID: env.ProjectID, Branch: req.TargetBranch, EnvironmentID: env.ID})
			if err != nil {
				return err
			}
			for _, o := range others {
				for _, t := range triggers {
					if t.GitConnectionID == o.GitConnectionID && t.Repo == o.Repo {
						return conflict(fmt.Sprintf("%s already makes PR environments for PRs to %s in %s. Turn that off first", o.Name, req.TargetBranch, o.Repo))
					}
				}
			}
		}
		if _, err := q.UpsertPRRule(ctx, store.UpsertPRRuleParams{
			EnvironmentID: env.ID, Enabled: req.Enabled, TargetBranch: req.TargetBranch, MaxEnvironments: req.MaxEnvironments,
			CommentOnPr: req.CommentOnPR, IgnoredAuthors: authors, UpdatedBy: &by,
		}); err != nil {
			return err
		}
		view, err = s.prRuleView(ctx, q, env)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// --- Reconciling ---

// RunPREnvironments checks the rules that are due until ctx ends.
func (s *Server) RunPREnvironments(ctx context.Context) {
	ctx = audit.WithActor(ctx, audit.System)
	t := time.NewTicker(prTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx, "pr_environments", s.checkPRRules)
		}
	}
}

func (s *Server) checkPRRules(ctx context.Context) {
	rules, err := s.q.ClaimDuePRRules(ctx, int32(prCheckEvery/time.Second))
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "pr environments: listing rules", "error", err)
		}
		return
	}
	for _, rule := range rules {
		if err := s.reconcilePRRule(ctx, rule); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "pr environments: checking", "environment", rule.EnvironmentID, "error", err)
		}
	}
}

type prKey struct {
	conn   uuid.UUID
	repo   string
	number int32
}

// eligiblePR says why a PR gets no environment, or "" when it gets one.
func eligiblePR(rule store.PrEnvironmentRule, pr gitprovider.PullRequest) string {
	switch {
	case pr.Draft:
		return "it's a draft"
	case pr.FromFork:
		return "its branch is in a fork"
	case pr.AuthorIsBot:
		return "a bot opened it"
	case slices.ContainsFunc(rule.IgnoredAuthors, func(a string) bool { return strings.EqualFold(a, pr.Author) }):
		return "its author is ignored"
	case pr.HeadBranch == "" || pr.HeadSHA == "":
		return "its branch can't be read"
	}
	return ""
}

// prProviders opens each Git connection once per check.
type prProviders struct {
	s     *Server
	cache map[uuid.UUID]gitprovider.Provider
}

func (p *prProviders) get(ctx context.Context, id uuid.UUID) (gitprovider.Provider, error) {
	if prov, ok := p.cache[id]; ok {
		return prov, nil
	}
	c, err := p.s.q.GetGitConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	prov, err := p.s.gitProvider(c.Provider, c.BaseUrl, c.Name, c.TokenCipher, c.TokenDek, c.GithubAppID, c.SkipTlsVerify)
	if err != nil {
		return nil, err
	}
	p.cache[id] = prov
	return prov, nil
}

// reconcilePRRule brings one rule's PR environments in line with the open PRs. When a Git
// server can't be read, nothing is removed: a PR that can't be seen isn't known to be closed.
func (s *Server) reconcilePRRule(ctx context.Context, rule store.PrEnvironmentRule) error {
	base, err := s.q.GetEnvironmentByID(ctx, rule.EnvironmentID)
	if err != nil {
		return err
	}
	providers := &prProviders{s: s, cache: map[uuid.UUID]gitprovider.Provider{}}
	eligible := map[prKey]gitprovider.PullRequest{}
	var listErr error
	if rule.Enabled {
		triggers, err := s.q.PRTriggerApps(ctx, store.PRTriggerAppsParams{EnvironmentID: base.ID, Branch: rule.TargetBranch})
		if err != nil {
			return err
		}
		type repoKey struct {
			conn uuid.UUID
			repo string
		}
		seen := map[repoKey]bool{}
		for _, t := range triggers {
			k := repoKey{t.GitConnectionID, t.Repo}
			if t.DeployedRevision == nil || seen[k] {
				continue
			}
			seen[k] = true
			prov, err := providers.get(ctx, t.GitConnectionID)
			if err != nil {
				return err
			}
			prs, err := prov.OpenPullRequests(ctx, t.Repo, rule.TargetBranch)
			if err != nil {
				listErr = fmt.Errorf("we couldn't list the pull requests of %s: %s", t.Repo, describeGitError(err))
				break
			}
			for _, pr := range prs {
				if eligiblePR(rule, pr) == "" {
					eligible[prKey{t.GitConnectionID, t.Repo, int32(pr.Number)}] = pr
				}
			}
		}
	}
	msg := ""
	if listErr != nil {
		msg = truncate(listErr.Error(), 1000)
	}
	if err := s.q.SetPRRuleError(ctx, store.SetPRRuleErrorParams{EnvironmentID: base.ID, LastError: msg}); err != nil {
		return err
	}
	if listErr != nil {
		return nil
	}
	tracked, err := s.q.ListPREnvironments(ctx, base.ID)
	if err != nil {
		return err
	}
	active := 0
	for _, row := range tracked {
		k := prKey{row.GitConnectionID, row.Repo, row.Number}
		if _, ok := eligible[k]; ok || row.Status == prClosed {
			if row.EnvironmentID != nil {
				active++
			}
			continue
		}
		reason := "The pull request was closed, merged, or turned into a draft."
		if !rule.Enabled {
			reason = "PR environments were turned off for " + base.Name + "."
		}
		if row.EnvironmentID != nil {
			if err := s.removePREnvironment(ctx, row, prClosed, reason, nil); err != nil {
				slog.ErrorContext(ctx, "pr environments: removing", "environment", row.EnvironmentID, "error", err)
				active++
				continue
			}
		} else if err := s.q.SetPREnvironmentState(ctx, store.SetPREnvironmentStateParams{ID: row.ID, Status: prClosed, Reason: reason, Notes: row.Notes}); err != nil {
			return err
		}
		s.refreshPRComment(ctx, rule, base, providers, row.ID)
	}
	keys := make([]prKey, 0, len(eligible))
	for k := range eligible {
		keys = append(keys, k)
	}
	// Older PRs first, so the limit keeps the environments PRs already had.
	slices.SortFunc(keys, func(a, b prKey) int {
		return cmp.Or(cmp.Compare(a.number, b.number), strings.Compare(a.repo, b.repo))
	})
	for _, k := range keys {
		pr := eligible[k]
		row, err := s.q.TrackPullRequest(ctx, store.TrackPullRequestParams{
			BaseEnvironmentID: base.ID, GitConnectionID: k.conn, Repo: k.repo, Number: k.number,
			Title: truncate(pr.Title, 500), Url: truncate(pr.URL, 1000), Author: truncate(pr.Author, 200),
			HeadBranch: pr.HeadBranch, TargetBranch: rule.TargetBranch, HeadSha: pr.HeadSHA,
		})
		if err != nil {
			return err
		}
		switch {
		case row.EnvironmentID != nil:
		case row.Status == prDismissed && row.DismissedSha == pr.HeadSHA:
		case int32(active) >= rule.MaxEnvironments:
			reason := fmt.Sprintf("%s already has %d PR environments, its limit. This one starts when another PR closes.", base.Name, rule.MaxEnvironments)
			if err := s.q.SetPREnvironmentState(ctx, store.SetPREnvironmentStateParams{ID: row.ID, Status: prSkipped, Reason: reason, Notes: []string{}}); err != nil {
				return err
			}
		default:
			if err := s.createPREnvironment(ctx, base, rule, row); err != nil {
				reason := "The PR environment couldn't be created: " + err.Error()
				var apiErr *apiError
				if !errors.As(err, &apiErr) {
					slog.ErrorContext(ctx, "pr environments: creating", "base", base.ID, "pr", row.Number, "error", err)
					reason = "The PR environment couldn't be created. Check aduana's logs."
				}
				if err := s.q.SetPREnvironmentState(ctx, store.SetPREnvironmentStateParams{ID: row.ID, Status: prSkipped, Reason: truncate(reason, 1000), Notes: []string{}}); err != nil {
					return err
				}
			} else {
				active++
			}
		}
		s.refreshPRComment(ctx, rule, base, providers, row.ID)
	}
	return nil
}

// prEnvironmentName names a PR environment after its base and PR, as authz.PRBase reads
// it back. A name already taken, such as by a PR with the same number in another repo,
// gets a counter.
func prEnvironmentName(base string, number int32, taken map[string]bool) string {
	name := fmt.Sprintf("%s-pr-%d", base, number)
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s-pr-%d-%d", base, number, i)
	}
	return name
}

// prNamespace is the PR environment's namespace: the project's and the environment's names,
// or a shorter form with a hash when they don't fit in a DNS label.
func prNamespace(slug, name string, number int32) string {
	ns := slug + "-" + name
	if len(ns) <= 63 {
		return ns
	}
	sum := sha256.Sum256([]byte(name))
	tail := fmt.Sprintf("-pr-%d-%s", number, hex.EncodeToString(sum[:])[:6])
	return strings.TrimRight(slug[:min(len(slug), 63-len(tail))], "-") + tail
}

// createPREnvironment copies base for one PR and deploys the copy, in one transaction.
//   - Apps that build the target branch from the PR's repo build the PR's branch.
//   - Every other app runs exactly what base runs, at the same image digest. A repo app
//     keeps its link, without following the branch, so it isn't rebuilt.
//   - Apps that never ran in base are left out.
//   - Secrets are copied. Volumes start empty, since their claims are new.
//   - Each route's first label gets a -pr-<number> suffix. Routes under a domain that needs
//     approval wait for it as usual. A route that can't be kept is left out, with a note.
//   - Approval isn't required, so builds of new commits deploy on their own. The security
//     gate is copied and still holds.
func (s *Server) createPREnvironment(ctx context.Context, base store.Environment, rule store.PrEnvironmentRule, row store.PrEnvironment) error {
	ev := audit.Event{Action: "environment.pr_create", TargetType: "environment", TargetID: base.ID.String(), ProjectID: &base.ProjectID}
	return s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		project, err := q.GetProject(ctx, base.ProjectID)
		if err != nil {
			return err
		}
		existing, err := q.ListEnvironments(ctx, base.ProjectID)
		if err != nil {
			return err
		}
		taken := map[string]bool{}
		for _, e := range existing {
			taken[e.Name] = true
		}
		cluster, err := q.GetCluster(ctx, base.ClusterID)
		if err != nil {
			return err
		}
		if base.Name == productionEnvironment {
			return badRequest("PR environments can't be made from the " + productionEnvironment + " environment")
		}
		// A PR environment runs where its base environment runs, under the base's name.
		if err := checkPlacement(ctx, q, cluster, base.ProjectID, base.Name); err != nil {
			return err
		}
		name := prEnvironmentName(base.Name, row.Number, taken)
		if err := render.ValidName(name, 63); err != nil {
			return badRequest("the PR environment's name " + name + " is too long")
		}
		env, err := q.CreateEnvironment(ctx, store.CreateEnvironmentParams{
			ProjectID: base.ProjectID, ClusterID: base.ClusterID, Name: name, Namespace: prNamespace(project.Slug, name, row.Number),
		})
		if err != nil {
			return err
		}
		ev.TargetID = env.ID.String()
		running, err := q.DeployedRevisions(ctx, base.ID)
		if err != nil {
			return err
		}
		suffix := fmt.Sprintf("pr-%d", row.Number)
		notes := []string{}
		ids := map[string]string{}
		var building, copied []string
		for _, src := range running {
			w, err := workloadFrom(src.Spec, src.Secrets, src.ResolvedImage)
			if err != nil {
				return err
			}
			spec := w.Spec
			spec.Security = render.SecuritySpec{} // Filled in at deploy
			spec.Network = retargetNetwork(spec.Network, base.ID.String(), env.ID.String())
			routes, dropped, err := prRoutes(ctx, q, env.ClusterID, spec.Routes, suffix)
			if err != nil {
				return err
			}
			spec.Routes = routes
			for _, d := range dropped {
				notes = append(notes, fmt.Sprintf("%s: %s", src.Name, d))
			}
			link, err := q.GetRepoLink(ctx, src.ID)
			fromRepo := err == nil
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			follows := fromRepo && link.GitConnectionID == row.GitConnectionID && link.Repo == row.Repo && link.Branch == rule.TargetBranch
			if follows {
				reg, err := q.GetRegistry(ctx, env.ClusterID)
				if err != nil {
					return badRequest("this cluster needs a registry before it can build apps")
				}
				spec.Image, spec.ImageBuilder = reg.Host+"/building/"+src.Name+":first-build", ""
				building = append(building, src.Name)
			} else {
				spec.Image = w.Image // By digest once the agent resolved it
				copied = append(copied, src.Name)
			}
			if err := s.checkSpec(ctx, q, env, uuid.Nil, &spec); err != nil {
				var apiErr *apiError
				if errors.As(err, &apiErr) {
					return &apiError{apiErr.Status, apiErr.Code, src.Name + ": " + apiErr.Message}
				}
				return err
			}
			raw, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			created, err := q.CreateApp(ctx, store.CreateAppParams{EnvironmentID: env.ID, Name: src.Name})
			if err != nil {
				return err
			}
			// Secrets first: the revision pins the versions it finds.
			if err := s.copySecrets(ctx, q, src.ID, created.ID); err != nil {
				return err
			}
			if err := copyAppSecurity(ctx, q, src.ID, created.ID, nil); err != nil {
				return err
			}
			if err := newRevisionBy(ctx, q, created.ID, 1, raw, nil); err != nil {
				return err
			}
			if fromRepo {
				branch := link.Branch
				if follows {
					branch = row.HeadBranch
				}
				if err := q.CreateRepoLink(ctx, store.CreateRepoLinkParams{
					AppID: created.ID, GitConnectionID: link.GitConnectionID, Repo: link.Repo, Branch: branch, DockerfilePath: link.DockerfilePath,
					WaitForCi: link.WaitForCi, BuildContext: link.BuildContext, BuildTarget: link.BuildTarget, BuildArgs: link.BuildArgs,
					Builder: link.Builder, StaticSite: link.StaticSite, StaticScript: link.StaticScript, StaticOutput: link.StaticOutput,
				}); err != nil {
					return err
				}
				if !follows {
					if err := q.SetRepoLinkFollow(ctx, store.SetRepoLinkFollowParams{AppID: created.ID, Follow: false}); err != nil {
						return err
					}
				}
			}
			ids[src.ID.String()] = created.ID.String()
		}
		if err := copyLayout(ctx, q, base.ID, env.ID, ids); err != nil {
			return err
		}
		if err := q.SetPREnvironmentState(ctx, store.SetPREnvironmentStateParams{ID: row.ID, Status: prActive, EnvironmentID: &env.ID, Notes: notes}); err != nil {
			return err
		}
		changes := map[string]any{"name": env.Name, "base": base.Name, "pullRequest": row.Number, "repo": row.Repo, "url": row.Url,
			"branch": row.HeadBranch, "building": building, "copied": copied}
		ev.Changes = changes
		message := fmt.Sprintf("PR #%d", row.Number)
		if _, _, err := s.shipEnvironment(ctx, q, env, nil, ev, message); err != nil {
			var apiErr *apiError
			gate, waits := waitsForScan(err)
			if !waits && (!errors.As(err, &apiErr) || apiErr.Message != "there's nothing to deploy") {
				return err
			}
			if _, err := s.buildEnvironmentBundle(ctx, q, env, project); err != nil {
				return err
			}
			if waits {
				if err := holdDeploy(ctx, q, env, heldRequest{apps: gate.waiting, message: message, automatic: true}); err != nil {
					return err
				}
			}
		}
		ev.Changes = changes // shipEnvironment sets its own
		return nil
	})
}

// prRoutes gives routes the PR's suffix. A route whose host would get too long, or that
// another app already serves, is dropped, and dropped says why.
func prRoutes(ctx context.Context, q *store.Queries, clusterID uuid.UUID, routes []render.Route, suffix string) ([]render.Route, []string, error) {
	out := []render.Route{}
	var dropped []string
	for _, r := range routes {
		r.Host = render.PreviewHost(r.Host, suffix)
		if label, _, _ := strings.Cut(r.Host, "."); len(label) > 63 {
			dropped = append(dropped, fmt.Sprintf("%s was left out: the name is longer than 63 characters", r.URL()))
			continue
		}
		if err := checkRouteCollisions(ctx, q, clusterID, uuid.Nil, []render.Route{r}); err != nil {
			var apiErr *apiError
			if !errors.As(err, &apiErr) {
				return nil, nil, err
			}
			dropped = append(dropped, fmt.Sprintf("%s was left out: %s", r.URL(), apiErr.Message))
			continue
		}
		out = append(out, r)
	}
	return out, dropped, nil
}

// copySecrets gives app to the current value of each of from's secrets.
func (s *Server) copySecrets(ctx context.Context, q *store.Queries, from, to uuid.UUID) error {
	rows, err := q.ListAppSecrets(ctx, from)
	if err != nil {
		return err
	}
	for _, row := range rows {
		v, err := q.GetSecretVersion(ctx, store.GetSecretVersionParams{SecretID: row.ID, Version: row.CurrentVersion})
		if err != nil {
			return err
		}
		plain, err := s.secrets.Get(ctx, row.ID, v.Version, secretstore.Ref{
			Ciphertext: v.Ciphertext, WrappedDEK: v.WrappedDek, KEKID: v.KekID,
		})
		if err != nil {
			return err
		}
		sec, err := q.UpsertSecret(ctx, store.UpsertSecretParams{AppID: to, Name: row.Name})
		if err != nil {
			return err
		}
		ref, err := s.secrets.Put(ctx, sec.ID, sec.CurrentVersion, plain)
		if err != nil {
			return err
		}
		if err := q.InsertSecretVersion(ctx, store.InsertSecretVersionParams{
			SecretID: sec.ID, Version: sec.CurrentVersion, Ciphertext: ref.Ciphertext, WrappedDek: ref.WrappedDEK, KekID: ref.KEKID,
		}); err != nil {
			return err
		}
	}
	return nil
}

// removePREnvironment deletes a PR environment and everything in it, with no copy kept to
// restore: an empty bundle makes the agent delete its namespace, volumes included. The PR's
// row stays, in status, so its comment can say what happened. by is who deleted it, or nil
// for the system.
func (s *Server) removePREnvironment(ctx context.Context, row store.PrEnvironment, status, reason string, by *string) error {
	if row.EnvironmentID == nil {
		return nil
	}
	env, err := s.q.GetEnvironmentByID(ctx, *row.EnvironmentID)
	if err != nil {
		return err
	}
	var secrets []uuid.UUID
	ev := audit.Event{Action: "environment.pr_delete", TargetType: "environment", TargetID: env.ID.String(), ProjectID: &env.ProjectID,
		Changes: map[string]any{"name": env.Name, "pullRequest": row.Number, "repo": row.Repo, "reason": reason}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
		if err != nil {
			return err
		}
		if secrets, err = q.EnvironmentSecretIDs(ctx, env.ID); err != nil {
			return err
		}
		snapshots, err := q.EnvironmentDeletedSnapshots(ctx, env.ID)
		if err != nil {
			return err
		}
		for _, raw := range snapshots {
			var snap appSnapshot
			var rows []struct {
				ID uuid.UUID `json:"id"`
			}
			if json.Unmarshal(raw, &snap) == nil && json.Unmarshal(snap.Secrets, &rows) == nil {
				for _, r := range rows {
					secrets = append(secrets, r.ID)
				}
			}
		}
		if err := s.storeEmptyBundle(ctx, q, locked); err != nil {
			return err
		}
		if by != nil {
			if err := q.DismissPREnvironment(ctx, store.DismissPREnvironmentParams{ID: row.ID, Who: *by}); err != nil {
				return err
			}
		} else if err := q.SetPREnvironmentState(ctx, store.SetPREnvironmentStateParams{ID: row.ID, Status: status, Reason: reason, Notes: row.Notes}); err != nil {
			return err
		}
		// Apps, their secrets, builds and endpoints go with the environment.
		return q.DeleteEnvironment(ctx, env.ID)
	})
	if err != nil {
		return err
	}
	for _, id := range secrets {
		if err := s.secrets.Delete(ctx, id); err != nil {
			slog.ErrorContext(ctx, "pr environments: removing a secret from the store", "secret", id, "error", err)
		}
	}
	return nil
}

// --- The PR comment ---

// refreshPRComment edits the PR's comment when what it says has changed. It never fails
// the check: an error is kept on the row for the UI to show.
func (s *Server) refreshPRComment(ctx context.Context, rule store.PrEnvironmentRule, base store.Environment, providers *prProviders, id uuid.UUID) {
	if !rule.CommentOnPr {
		return
	}
	row, err := s.q.GetPREnvironment(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "pr environments: reading for the comment", "error", err)
		return
	}
	// A PR that never had a comment gets none just to say nothing happened.
	if row.CommentID == "" && row.Status == prClosed {
		return
	}
	body, err := s.prCommentBody(ctx, base, row)
	if err != nil {
		slog.ErrorContext(ctx, "pr environments: writing the comment", "error", err)
		return
	}
	sum := sha256.Sum256([]byte(body))
	hash := hex.EncodeToString(sum[:])
	if hash == row.CommentHash && row.CommentError == "" {
		return
	}
	commentID, version, msg := row.CommentID, row.CommentVersion, ""
	prov, err := providers.get(ctx, row.GitConnectionID)
	if err == nil {
		var v int
		commentID, v, err = prov.UpsertPRComment(ctx, row.Repo, int(row.Number), row.CommentID, int(row.CommentVersion), body)
		version = int32(v)
	}
	if err != nil {
		msg = truncate("We couldn't comment on the pull request: "+describeGitError(err)+" Commenting needs a token that may write to pull requests.", 1000)
		commentID, hash = row.CommentID, row.CommentHash
	}
	if err := s.q.SetPRComment(ctx, store.SetPRCommentParams{ID: row.ID, CommentID: commentID, CommentVersion: version, CommentHash: hash, CommentError: msg}); err != nil {
		slog.ErrorContext(ctx, "pr environments: saving the comment", "error", err)
	}
}

// prCommentBody is the Markdown of a PR's comment.
func (s *Server) prCommentBody(ctx context.Context, base store.Environment, row store.PrEnvironment) (string, error) {
	var b strings.Builder
	b.WriteString(prCommentMarker + "\n")
	switch {
	case row.Status == prClosed:
		fmt.Fprintf(&b, "**PR environment removed.** %s\n", row.Reason)
		return b.String(), nil
	case row.Status == prDismissed:
		fmt.Fprintf(&b, "**PR environment deleted.** %s. Push a new commit to bring it back.\n", row.Reason)
		return b.String(), nil
	case row.Status == prSkipped || row.EnvironmentID == nil:
		fmt.Fprintf(&b, "**No PR environment yet.** %s\n", row.Reason)
		return b.String(), nil
	}
	env, err := s.q.GetEnvironmentByID(ctx, *row.EnvironmentID)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "**PR environment `%s`**, a copy of `%s` running `%s` at `%s`.\n\n", env.Name, base.Name, row.HeadBranch, short(row.HeadSha))
	apps, err := s.q.PRAppStates(ctx, env.ID)
	if err != nil {
		return "", err
	}
	pending, err := s.q.PendingEndpointHosts(ctx, env.ID)
	if err != nil {
		return "", err
	}
	waiting := map[string]bool{}
	for _, p := range pending {
		waiting[render.Route{Host: p.Host, Path: p.Path}.URL()] = true
	}
	b.WriteString("| App | Status | URL |\n| --- | --- | --- |\n")
	var approval []string
	for _, a := range apps {
		var urls []string
		if routes, err := routesOf(a.Spec); err == nil {
			for _, r := range routes {
				u := r.URL()
				if waiting[u] {
					approval = append(approval, "https://"+u)
					continue
				}
				urls = append(urls, "https://"+u)
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", a.Name, prAppState(a), strings.Join(urls, "<br>"))
	}
	if len(approval) > 0 {
		fmt.Fprintf(&b, "\n⏳ Waiting for a domain manager to approve: %s\n", strings.Join(approval, ", "))
	}
	for _, n := range row.Notes {
		fmt.Fprintf(&b, "\n⚠️ %s\n", n)
	}
	if s.cfg.PublicURL != "" {
		fmt.Fprintf(&b, "\n[Open in aduana](%s/projects/%s?env=%s) · ", s.cfg.PublicURL, env.ProjectID, env.ID)
	} else {
		b.WriteString("\n")
	}
	b.WriteString("Removed automatically when this pull request is merged or closed.\n")
	return b.String(), nil
}

func prAppState(a store.PRAppStatesRow) string {
	follows := a.Follows != nil && *a.Follows
	if follows {
		switch a.BuildStatus {
		case "waiting":
			return "⏳ Waiting for CI on `" + short(a.BuildCommit) + "`"
		case "queued", "dispatched", "running":
			return "🔨 Building `" + short(a.BuildCommit) + "`"
		case "failed":
			return "❌ Build of `" + short(a.BuildCommit) + "` failed"
		}
	}
	from := ""
	if !follows {
		from = " (base's build)"
	}
	switch {
	case a.DeployedRevision == nil:
		return "⏳ Waiting"
	case a.DeployStatus == "failed":
		return "❌ Deploy failed"
	case a.Desired != nil && a.Ready != nil && *a.Desired > 0 && *a.Ready >= *a.Desired:
		return "✅ Ready" + from
	case a.Desired != nil && *a.Desired == 0:
		return "⏸️ Stopped" + from
	}
	return "🚀 Deploying" + from
}

func short(sha string) string { return sha[:min(7, len(sha))] }

// --- Hooks into environments ---

// prEnvironmentFor reads the PR an environment was made for, if it was.
func prEnvironmentFor(ctx context.Context, q *store.Queries, envID uuid.UUID) (*store.PrEnvironment, error) {
	row, err := q.GetPREnvironmentOf(ctx, &envID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// deletePREnvironment is what deleting a PR environment by hand does: it goes, and stays
// gone until the PR gets a new commit.
func (s *Server) deletePREnvironment(ctx context.Context, row store.PrEnvironment, who string) error {
	if err := s.removePREnvironment(ctx, row, prDismissed, "", &who); err != nil {
		return err
	}
	rule, err := s.q.GetPRRule(ctx, row.BaseEnvironmentID)
	if err != nil {
		return nil
	}
	base, err := s.q.GetEnvironmentByID(ctx, row.BaseEnvironmentID)
	if err != nil {
		return nil
	}
	s.refreshPRComment(ctx, rule, base, &prProviders{s: s, cache: map[uuid.UUID]gitprovider.Provider{}}, row.ID)
	return nil
}

// reservedPRName reports whether a name is one only PR environments get.
func reservedPRName(name string) bool {
	_, ok := authz.PRBase(name)
	return ok
}

// prEnvironmentView is what the environment list says about a PR environment.
type prEnvironmentView struct {
	BaseEnvironmentID uuid.UUID `json:"baseEnvironmentId"`
	BaseName          string    `json:"baseName"`
	Number            int32     `json:"number"`
	Title             string    `json:"title"`
	URL               string    `json:"url"`
	Author            string    `json:"author"`
	Repo              string    `json:"repo"`
	HeadBranch        string    `json:"headBranch"`
	TargetBranch      string    `json:"targetBranch"`
	HeadSHA           string    `json:"headSha"`
	Notes             []string  `json:"notes"`
	CommentError      string    `json:"commentError"`
}

func prViewOf(p store.ProjectPREnvironmentsRow) *prEnvironmentView {
	return &prEnvironmentView{
		BaseEnvironmentID: p.BaseEnvironmentID, BaseName: p.BaseName, Number: p.Number, Title: p.Title, URL: p.Url, Author: p.Author,
		Repo: p.Repo, HeadBranch: p.HeadBranch, TargetBranch: p.TargetBranch, HeadSHA: p.HeadSha, Notes: p.Notes, CommentError: p.CommentError,
	}
}
