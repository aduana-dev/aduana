package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// prSetup is a staging environment with a repo app, web, built from main and running, and
// an image app, api, with a route and a secret.
type prSetup struct {
	*buildSetup
	api uuid.UUID
}

func (e *env) setupPREnvironments(admin *client) *prSetup {
	e.t.Helper()
	s := e.setupBuilds(admin)
	api := e.createApp(admin, s.cluster, "api", render.AppSpec{Image: "nginx:1", Port: 8080,
		Routes: []render.Route{{Host: "api.apps.test", Path: "/"}}})
	admin.must(204, "PUT", s.envPath()+"/apps/"+api.ID.String()+"/secrets/TOKEN", secretRequest{"s3cret"})
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("web deployed", func() bool {
		var deployed bool
		_ = e.app.QueryRow(context.Background(), "SELECT deployed_revision IS NOT NULL FROM apps WHERE id = $1", s.app).Scan(&deployed)
		return deployed
	})
	return &prSetup{s, api.ID}
}

// check runs every PR rule now, as the background loop would once they're due.
func (s *prSetup) check(e *env) {
	e.t.Helper()
	ctx := audit.WithActor(context.Background(), audit.System)
	if _, err := e.app.Exec(ctx, "UPDATE pr_environment_rules SET next_check_at = now()"); err != nil {
		e.t.Fatal(err)
	}
	e.srv.checkPRRules(ctx)
}

func (s *prSetup) openPRs(prs ...fakePR) {
	s.git.mu.Lock()
	defer s.git.mu.Unlock()
	s.git.prs = prs
	for _, p := range prs {
		s.git.branches[p.branch] = p.sha
	}
}

func (s *prSetup) environments(c *client) map[string]environmentView {
	var out struct {
		Environments []environmentView `json:"environments"`
	}
	c.must(200, "GET", "/projects/"+s.Project.ID.String()+"/environments", nil).json(c.e.t, &out)
	m := map[string]environmentView{}
	for _, e := range out.Environments {
		m[e.Name] = e
	}
	return m
}

func (s *prSetup) comment(n string) string {
	s.git.mu.Lock()
	defer s.git.mu.Unlock()
	return s.git.comments[n]
}

func TestPREnvironmentLifecycle(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupPREnvironments(admin)
	ctx := context.Background()
	feature := strings.Repeat("f", 40)

	// The rule needs apps that build from its branch.
	if r := admin.do("PUT", s.envPath()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "develop"}); r.Status != 400 {
		t.Fatalf("rule without apps on the branch: %d %s", r.Status, r.Body)
	}
	var view prRuleView
	admin.must(200, "PUT", s.envPath()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "main", CommentOnPR: true,
		IgnoredAuthors: []string{"ignored"}}).json(t, &view)
	if len(view.TriggerApps) != 1 || view.TriggerApps[0].Name != "web" || view.Rule.MaxEnvironments != prDefaultMax {
		t.Fatalf("rule: %+v", view)
	}

	s.openPRs(
		fakePR{number: 5, branch: "feature", sha: feature},
		fakePR{number: 6, branch: "wip", sha: strings.Repeat("6", 40), draft: true},
		fakePR{number: 7, branch: "deps", sha: strings.Repeat("7", 40), bot: true, author: "renovate"},
		fakePR{number: 8, branch: "main", sha: strings.Repeat("8", 40), fromProject: "~EVE"},
		fakePR{number: 9, branch: "other", sha: strings.Repeat("9", 40), author: "ignored"},
	)
	s.check(e)

	envs := s.environments(admin)
	if len(envs) != 2 {
		t.Fatalf("only PR 5 gets an environment: %v", envs)
	}
	pr, ok := envs["staging-pr-5"]
	if !ok || pr.PullRequest == nil || pr.PullRequest.Number != 5 || pr.PullRequest.BaseName != "staging" || pr.PullRequest.HeadBranch != "feature" {
		t.Fatalf("PR environment: %+v", pr)
	}
	prPath := "/projects/" + s.Project.ID.String() + "/environments/" + pr.ID.String()

	// web builds the PR's branch; api runs what staging runs, with its secret and a PR route.
	var apps struct {
		Apps []appView `json:"apps"`
	}
	admin.must(200, "GET", prPath+"/apps", nil).json(t, &apps)
	byName := map[string]appView{}
	for _, a := range apps.Apps {
		byName[a.Name] = a
	}
	web, api := byName["web"], byName["api"]
	var branch string
	var follows bool
	if err := e.app.QueryRow(ctx, "SELECT branch, follow FROM repo_links WHERE app_id = $1", web.ID).Scan(&branch, &follows); err != nil {
		t.Fatal(err)
	}
	if branch != "feature" || !follows {
		t.Fatalf("web builds %s (follows %v)", branch, follows)
	}
	e.tick()
	b, _ := s.agent.readBuild()
	if b.Commit != feature || b.Branch != "feature" {
		t.Fatalf("PR build: %s on %s", b.Commit, b.Branch)
	}
	if api.DeployedRevision == nil {
		t.Fatal("api wasn't deployed")
	}
	var spec render.AppSpec
	if err := json.Unmarshal(api.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Routes) != 1 || spec.Routes[0].Host != "api-pr-5.apps.test" || spec.Image != "nginx:1" {
		t.Fatalf("api: %+v", spec)
	}
	var secrets struct {
		Values map[string]string `json:"values"`
	}
	admin.must(200, "GET", prPath+"/apps/"+api.ID.String()+"/secrets/values", nil).json(t, &secrets)
	if secrets.Values["TOKEN"] != "s3cret" {
		t.Fatalf("secrets: %v", secrets.Values)
	}
	var approval bool
	if err := e.app.QueryRow(ctx, "SELECT require_approval FROM environments WHERE id = $1", pr.ID).Scan(&approval); err != nil || approval {
		t.Fatalf("approval: %v %v", approval, err)
	}
	if !hasEvent(admin.audit("&action=environment.pr_create"), "environment.pr_create", "success") {
		t.Fatal("not audited")
	}
	if c := s.comment("1"); !strings.Contains(c, "staging-pr-5") || !strings.Contains(c, "https://api-pr-5.apps.test") {
		t.Fatalf("comment: %s", c)
	}

	// A check with nothing new adds no comment. A Git server that can't be read removes nothing.
	s.check(e)
	s.git.mu.Lock()
	s.git.prFail = true
	s.git.mu.Unlock()
	s.check(e)
	if _, ok := s.environments(admin)["staging-pr-5"]; !ok {
		t.Fatal("removed while the Git server was down")
	}
	admin.must(200, "GET", s.envPath()+"/pr-environments", nil).json(t, &view)
	if view.Rule.LastError == "" {
		t.Fatal("no error kept")
	}
	if s.git.posted != 1 {
		t.Fatalf("comments added: %d", s.git.posted)
	}

	// Closing the PR removes everything.
	var secretCount int
	s.git.mu.Lock()
	s.git.prFail = false
	s.git.mu.Unlock()
	s.openPRs()
	s.check(e)
	if _, ok := s.environments(admin)["staging-pr-5"]; ok {
		t.Fatal("still there after the PR closed")
	}
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM apps WHERE environment_id = $1", pr.ID).Scan(&secretCount); err != nil || secretCount != 0 {
		t.Fatalf("apps left: %d %v", secretCount, err)
	}
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM secrets s JOIN apps a ON a.id = s.app_id WHERE a.environment_id = $1", pr.ID).Scan(&secretCount); err != nil || secretCount != 0 {
		t.Fatalf("secrets left: %d %v", secretCount, err)
	}
	var empty int
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM bundles WHERE scope = $1", pr.ID.String()).Scan(&empty); err != nil || empty < 2 {
		t.Fatalf("no empty bundle for the agent to prune: %d %v", empty, err)
	}
	if c := s.comment("1"); !strings.Contains(c, "removed") {
		t.Fatalf("comment after closing: %s", c)
	}
	if !hasEvent(admin.audit("&action=environment.pr_delete"), "environment.pr_delete", "success") {
		t.Fatal("removal not audited")
	}

	// Reopened, it comes back with the same comment. Deleted by hand, it stays gone until a
	// new commit.
	s.openPRs(fakePR{number: 5, branch: "feature", sha: feature})
	s.check(e)
	pr = s.environments(admin)["staging-pr-5"]
	if pr.PullRequest == nil {
		t.Fatal("not back after reopening")
	}
	admin.must(204, "DELETE", "/projects/"+s.Project.ID.String()+"/environments/"+pr.ID.String(), nil)
	s.check(e)
	if _, ok := s.environments(admin)["staging-pr-5"]; ok {
		t.Fatal("came back after being deleted")
	}
	if c := s.comment("1"); !strings.Contains(c, "deleted") {
		t.Fatalf("comment after deleting: %s", c)
	}
	s.openPRs(fakePR{number: 5, branch: "feature", sha: strings.Repeat("e", 40)})
	s.check(e)
	if _, ok := s.environments(admin)["staging-pr-5"]; !ok {
		t.Fatal("not back after a new commit")
	}
	if s.git.posted != 1 {
		t.Fatalf("the PR got more than one comment: %d", s.git.posted)
	}

	// The base can't go while it has PR environments.
	if r := admin.do("DELETE", s.envPath(), nil); r.Status != 409 || !strings.Contains(string(r.Body), "PR environments") {
		t.Fatalf("deleting the base: %d %s", r.Status, r.Body)
	}
	// Nor can anyone take a PR environment's name, or copy one.
	if r := admin.do("POST", "/projects/"+s.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "staging-pr-6", ClusterID: s.ID}); r.Status != 400 {
		t.Fatalf("took a PR environment's name: %d", r.Status)
	}

	// A signed webhook makes the rule check right away.
	if _, err := e.app.Exec(ctx, "UPDATE pr_environment_rules SET next_check_at = now() + interval '1 hour'"); err != nil {
		t.Fatal(err)
	}
	body := `{"eventKey":"pr:opened"}`
	req, _ := http.NewRequest("POST", e.http.URL+"/api/v1/git/webhook/"+s.connID.String(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature", signature(s.webhook, []byte(body)))
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 204 {
		t.Fatalf("webhook: %v %v", res, err)
	}
	res.Body.Close()
	var due bool
	if err := e.app.QueryRow(ctx, "SELECT next_check_at <= now() FROM pr_environment_rules").Scan(&due); err != nil || !due {
		t.Fatalf("webhook didn't make the rule due: %v %v", due, err)
	}

	// Turning the rule off removes its environments.
	admin.must(200, "PUT", s.envPath()+"/pr-environments", prRuleRequest{Enabled: false, TargetBranch: "main"})
	s.check(e)
	if len(s.environments(admin)) != 1 {
		t.Fatal("PR environments left after turning the rule off")
	}
}

func TestPREnvironmentLimit(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupPREnvironments(admin)
	admin.must(200, "PUT", s.envPath()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "main", MaxEnvironments: 1, CommentOnPR: true})
	s.openPRs(fakePR{number: 1, branch: "one", sha: strings.Repeat("1", 40)}, fakePR{number: 2, branch: "two", sha: strings.Repeat("2", 40)})
	s.check(e)
	envs := s.environments(admin)
	if _, ok := envs["staging-pr-1"]; !ok || len(envs) != 2 {
		t.Fatalf("environments: %v", envs)
	}
	var view prRuleView
	admin.must(200, "GET", s.envPath()+"/pr-environments", nil).json(t, &view)
	var second store.PrEnvironment
	for _, p := range view.PullRequests {
		if p.Number == 2 {
			second = p
		}
	}
	if second.Status != prSkipped || !strings.Contains(second.Reason, "limit") {
		t.Fatalf("second PR: %+v", second)
	}
	if c := s.comment("2"); !strings.Contains(c, "limit") {
		t.Fatalf("comment: %q", c)
	}
	// When the first closes, the second gets its environment.
	s.openPRs(fakePR{number: 2, branch: "two", sha: strings.Repeat("2", 40)})
	s.check(e)
	if _, ok := s.environments(admin)["staging-pr-2"]; !ok {
		t.Fatal("the waiting PR didn't get its environment")
	}
}

func TestPREnvironmentsFollowTheirBasesPermissions(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupPREnvironments(admin)
	admin.must(201, "POST", "/projects/"+s.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "prod", ClusterID: s.ID})
	admin.must(200, "PUT", s.envPath()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "main"})
	s.openPRs(fakePR{number: 3, branch: "feature", sha: strings.Repeat("3", 40)})
	s.check(e)

	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Staging", []uuid.UUID{s.Project.ID}, devID, "app:read@staging", "environment:manage@staging")
	envs := s.environments(dev)
	if _, ok := envs["staging-pr-3"]; !ok {
		t.Fatalf("staging's PR environment isn't visible: %v", envs)
	}
	if _, ok := envs["prod"]; ok {
		t.Fatal("prod is visible")
	}
	pr := envs["staging-pr-3"]
	dev.must(200, "GET", "/projects/"+s.Project.ID.String()+"/environments/"+pr.ID.String()+"/apps", nil)
	dev.must(204, "DELETE", "/projects/"+s.Project.ID.String()+"/environments/"+pr.ID.String(), nil)
}
