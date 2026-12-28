package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
)

type buildRow struct {
	ID              uuid.UUID
	Commit, Status  string
	Message, Checks string
}

// builds lists an app's builds, oldest first.
func (e *env) builds(app uuid.UUID) []buildRow {
	e.t.Helper()
	rows, err := e.app.Query(context.Background(),
		"SELECT id, commit_sha, status, message, ci_checks::text FROM builds WHERE app_id = $1 ORDER BY created_at", app)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []buildRow
	for rows.Next() {
		var b buildRow
		if err := rows.Scan(&b.ID, &b.Commit, &b.Status, &b.Message, &b.Checks); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// ciTick checks new commits and waiting builds at once, as if their intervals had passed.
func (e *env) ciTick() {
	e.t.Helper()
	ctx := context.Background()
	if _, err := e.app.Exec(ctx, "UPDATE repo_links SET last_polled_at = NULL"); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.app.Exec(ctx, "UPDATE builds SET ci_checked_at = NULL"); err != nil {
		e.t.Fatal(err)
	}
	ctx = audit.WithActor(ctx, audit.System)
	e.srv.pollRepos(ctx)
	e.srv.checkWaitingBuilds(ctx)
	e.srv.dispatchBuilds(ctx)
}

func (s *buildSetup) waitForCI(c *client, on bool) {
	c.must(204, "PUT", s.appPath+"/repo", map[string]any{"branch": "main", "dockerfile": "Dockerfile", "waitForCi": on})
}

func (e *env) lastBuild(app uuid.UUID) buildRow {
	e.t.Helper()
	all := e.builds(app)
	if len(all) == 0 {
		e.t.Fatal("no builds")
	}
	return all[len(all)-1]
}

const (
	unitPassed  = `{"key":"unit","name":"Unit tests","state":"SUCCESSFUL","url":"https://ci.example/1"}`
	unitRunning = `{"key":"unit","name":"Unit tests","state":"INPROGRESS","url":"https://ci.example/1"}`
	lintFailed  = `{"key":"lint","name":"Lint","state":"FAILED","url":"https://ci.example/2"}`
)

func TestWaitForCIBuildsOnlyOnceChecksPass(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)

	// The first Deploy waits for CI too, and the app isn't a change to apply meanwhile.
	s.deploy(admin)
	e.ciTick()
	if b := e.lastBuild(s.app); b.Status != "waiting" || b.Message != "Waiting for CI to report on this commit." {
		t.Fatalf("before CI: %+v", b)
	}
	var changes struct {
		Apps []appChanges `json:"apps"`
	}
	admin.must(200, "GET", s.envPath()+"/changes", nil).json(t, &changes)
	if len(changes.Apps) != 0 {
		t.Fatalf("a waiting app is still a change to apply: %+v", changes)
	}

	s.git.report(s.git.commit, unitRunning)
	e.ciTick()
	if b := e.lastBuild(s.app); b.Status != "waiting" || b.Message != "Waiting for CI: 0 of 1 check done." || !strings.Contains(b.Checks, "Unit tests") {
		t.Fatalf("while CI runs: %+v", b)
	}

	s.git.report(s.git.commit, unitPassed)
	e.ciTick()
	p, _ := s.agent.readBuild()
	if p.Commit != s.git.commit {
		t.Fatalf("built %s", p.Commit)
	}
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("deployed once CI passed", func() bool { return e.deployedRevision(s.app) != nil })

	var listed struct {
		Builds []struct {
			Status   string `json:"status"`
			CiChecks []struct {
				Name, State, URL string
			} `json:"ciChecks"`
		} `json:"builds"`
		Repo struct {
			WaitForCI bool `json:"waitForCi"`
		} `json:"repo"`
	}
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &listed)
	if !listed.Repo.WaitForCI || len(listed.Builds) != 1 || len(listed.Builds[0].CiChecks) != 1 || listed.Builds[0].CiChecks[0].State != "success" {
		t.Fatalf("listed: %+v", listed)
	}
	found := false
	for _, ev := range admin.audit("") {
		found = found || ev.Action == "build.ci.passed"
		if strings.Contains(string(ev.Changes), "git-token") {
			t.Fatalf("audit %s leaks the token", ev.Action)
		}
	}
	if !found {
		t.Fatal("passing CI wasn't audited")
	}
}

func TestWaitForCISkipsFailedAndReplacedCommits(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)
	s.deploy(admin)
	first := s.git.commit

	// A newer commit replaces one still waiting.
	second := strings.Repeat("c", 40)
	s.git.push(second)
	e.ciTick()
	all := e.builds(s.app)
	if len(all) != 2 || all[0].Commit != first || all[0].Status != "skipped" || all[0].Message != "A newer commit replaced it." || all[1].Status != "waiting" {
		t.Fatalf("after a newer commit: %+v", all)
	}

	// A failed check skips the commit, even with others still running.
	s.git.report(second, unitRunning, lintFailed)
	e.ciTick()
	if b := e.lastBuild(s.app); b.Status != "skipped" || b.Message != "CI failed: Lint" {
		t.Fatalf("after a failed check: %+v", b)
	}
	// Passing later doesn't bring it back; nothing is built.
	s.git.report(second, unitPassed)
	e.ciTick()
	for _, b := range e.builds(s.app) {
		if b.Status != "skipped" {
			t.Fatalf("built a rejected commit: %+v", b)
		}
	}
}

func TestWaitForCITimesOut(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)
	s.deploy(admin)
	s.git.report(s.git.commit, unitRunning)
	e.ciTick()
	if _, err := e.app.Exec(context.Background(), "UPDATE builds SET created_at = now() - interval '3 hours'"); err != nil {
		t.Fatal(err)
	}
	e.ciTick()
	if b := e.lastBuild(s.app); b.Status != "skipped" || b.Message != "CI didn't report a result within 2 hours." {
		t.Fatalf("after the timeout: %+v", b)
	}
}

func TestWaitForCIBuildsCommitsWithoutChecks(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)
	s.deploy(admin)
	e.ciTick()
	if b := e.lastBuild(s.app); b.Status != "waiting" {
		t.Fatalf("before the first check is due: %+v", b)
	}
	// Nothing reported within a minute: the repo most likely has no CI, so it builds.
	if _, err := e.app.Exec(context.Background(), "UPDATE builds SET created_at = now() - interval '61 seconds'"); err != nil {
		t.Fatal(err)
	}
	e.ciTick()
	p, _ := s.agent.readBuild()
	if p.Commit != s.git.commit {
		t.Fatalf("built %s", p.Commit)
	}
	found := false
	for _, ev := range admin.audit("") {
		found = found || ev.Action == "build.ci.none"
	}
	if !found {
		t.Fatal("building without CI wasn't audited")
	}
}

func TestBuildNowAndTurningWaitForCIOffDontWait(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)
	s.deploy(admin)

	// Build now builds the waiting commit at once.
	admin.must(202, "POST", s.appPath+"/builds", nil)
	all := e.builds(s.app)
	if len(all) != 2 || all[0].Status != "skipped" || all[0].Message != "Built without waiting for CI." || all[1].Status != "queued" {
		t.Fatalf("after Build now: %+v", all)
	}
	e.ciTick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	e.eventually("deployed", func() bool { return e.deployedRevision(s.app) != nil })

	// Turning the switch off builds the commit that was waiting, once that's deployed.
	s.git.push(strings.Repeat("d", 40))
	e.ciTick()
	if b := e.lastBuild(s.app); b.Status != "waiting" {
		t.Fatalf("new commit: %+v", b)
	}
	s.waitForCI(admin, false)
	if b := e.lastBuild(s.app); b.Status != "waiting" {
		t.Fatalf("built before the change was deployed: %+v", b)
	}
	s.deploy(admin)
	if b := e.lastBuild(s.app); b.Status != "queued" {
		t.Fatalf("after turning it off: %+v", b)
	}
	link, err := e.srv.q.GetRepoLink(context.Background(), s.app)
	if err != nil || link.WaitForCi {
		t.Fatalf("link: %+v, %v", link, err)
	}
	// Turning it on again leaves queued builds alone.
	s.waitForCI(admin, true)
	s.deploy(admin)
	if b := e.lastBuild(s.app); b.Status != "queued" {
		t.Fatalf("after turning it on: %+v", b)
	}
}

func TestWebhookChecksWaitingCommitsAtOnce(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)
	s.deploy(admin)
	e.ciTick()
	var checked bool
	query := "SELECT ci_checked_at IS NOT NULL FROM builds WHERE app_id = $1"
	if err := e.app.QueryRow(context.Background(), query, s.app).Scan(&checked); err != nil || !checked {
		t.Fatalf("not checked: %v", err)
	}
	body := `{"state":"success"}`
	req, _ := http.NewRequest("POST", e.http.URL+"/api/v1/git/webhook/"+s.connID.String(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", signature(s.webhook, []byte(body)))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatalf("webhook: %d", res.StatusCode)
	}
	if err := e.app.QueryRow(context.Background(), query, s.app).Scan(&checked); err != nil || checked {
		t.Fatalf("the webhook didn't prompt a CI check: %v", err)
	}
}

func TestWaitForCIIsSetOnCreateAndKeptByDuplicate(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	var app struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", s.envPath()+"/apps", createAppRequest{Name: "api", Repo: &repoRequest{
		ConnectionID: s.connID, Repo: s.git.URL + "/scm/shop/web.git", WaitForCI: true,
	}}).json(t, &app)
	var copied struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", s.envPath()+"/apps/"+app.ID.String()+"/duplicate", duplicateRequest{Name: "api-copy"}).json(t, &copied)
	for _, id := range []uuid.UUID{app.ID, copied.ID} {
		link, err := e.srv.q.GetRepoLink(context.Background(), id)
		if err != nil || !link.WaitForCi {
			t.Fatalf("%s: %+v, %v", id, link, err)
		}
	}
	var sources map[string]struct {
		WaitForCI bool `json:"waitForCi"`
	}
	var list struct {
		RepoSources json.RawMessage `json:"repoSources"`
	}
	admin.must(200, "GET", s.envPath()+"/apps", nil).json(t, &list)
	if err := json.Unmarshal(list.RepoSources, &sources); err != nil || !sources[app.ID.String()].WaitForCI || sources[s.app.String()].WaitForCI {
		t.Fatalf("repo sources: %s", list.RepoSources)
	}
}

func TestStoppingABuildCancelsIt(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.waitForCI(admin, true)
	s.deploy(admin)
	e.ciTick()

	// A commit waiting for CI stops waiting, and its steps say so.
	waiting := e.lastBuild(s.app)
	stop := s.appPath + "/builds/" + waiting.ID.String() + "/stop"
	admin.must(204, "POST", stop, nil)
	if b := e.lastBuild(s.app); b.Status != "failed" || b.Message != stoppedWaitingForCI {
		t.Fatalf("after stopping the wait: %+v", b)
	}
	admin.must(409, "POST", stop, nil)
	var steps struct {
		Status string `json:"status"`
		Steps  []struct {
			Key, State, Summary string
		} `json:"steps"`
	}
	admin.must(200, "GET", s.appPath+"/deploy-steps?build="+waiting.ID.String(), nil).json(t, &steps)
	states := map[string]string{}
	for _, st := range steps.Steps {
		states[st.Key] = st.State + ": " + st.Summary
	}
	if steps.Status != "failed" || states["ci"] != "failed: "+stoppedWaitingForCI || states["build"] != "skipped: Not reached" {
		t.Fatalf("steps: %s %+v", steps.Status, states)
	}

	// A build running on the cluster is cancelled there too.
	admin.must(202, "POST", s.appPath+"/builds", nil)
	e.ciTick()
	p, _ := s.agent.readBuild()
	admin.must(204, "POST", s.appPath+"/builds/"+p.BuildId+"/stop", nil)
	for range 10 {
		if m := s.agent.mustRead().GetStopBuild(); m != nil {
			if m.BuildId != p.BuildId {
				t.Fatalf("stopped %s, not %s", m.BuildId, p.BuildId)
			}
			return
		}
	}
	t.Fatal("the agent wasn't told to stop the build")
}

func TestCanvasSeesAFailedDeployOfASucceededBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.ciTick()
	p, _ := s.agent.readBuild()
	// As when the security gate refuses what the build pushed.
	ctx := context.Background()
	if _, err := e.app.Exec(ctx, "UPDATE builds SET status = 'succeeded' WHERE id = $1", p.BuildId); err != nil {
		t.Fatal(err)
	}
	if _, err := e.app.Exec(ctx, "UPDATE deploy_runs SET status = 'failed', error = 'Refused by the gate.' WHERE build_id = $1", p.BuildId); err != nil {
		t.Fatal(err)
	}
	var list struct {
		Builds map[string]struct {
			Status    string `json:"status"`
			RunStatus string `json:"runStatus"`
			RunError  string `json:"runError"`
		} `json:"builds"`
	}
	admin.must(200, "GET", s.envPath()+"/apps", nil).json(t, &list)
	if b := list.Builds[s.app.String()]; b.Status != "succeeded" || b.RunStatus != "failed" || b.RunError != "Refused by the gate." {
		t.Fatalf("latest build: %+v", b)
	}
}
