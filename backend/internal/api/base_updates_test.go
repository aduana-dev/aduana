package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// exec runs a statement a test needs, such as moving time.
func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.app.Exec(context.Background(), query, args...); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

// autoSetup is baseSetup with the new base image compared, and the app healthy.
func (e *env) autoSetup(admin *client) *baseSetup {
	s := e.baseSetup(admin)
	s.patched()
	s.healthy()
	return s
}

// healthy makes every deploy so far succeed.
func (s *baseSetup) healthy() {
	s.e.exec("UPDATE deployments SET status = 'applied', finished_at = now() WHERE status = 'pending'")
	s.e.exec("UPDATE deploy_runs SET status = 'succeeded', finished_at = now() WHERE status = 'deploying'")
	s.e.exec(`INSERT INTO workload_status (app_id, desired, ready, updated, restarts, phase, revision, observed_at)
		SELECT id, 1, 1, 1, 0, 'healthy', deployed_revision, now() FROM apps WHERE deployed_revision IS NOT NULL
		ON CONFLICT (app_id) DO UPDATE SET phase = 'healthy', revision = EXCLUDED.revision, observed_at = now()`)
}

// round does one round of automatic updates.
func (s *baseSetup) round() {
	s.e.t.Helper()
	if err := s.e.srv.runBaseUpdates(context.Background()); err != nil {
		s.e.t.Fatal(err)
	}
}

// mode chooses when the app updates, and deploys that.
func (s *baseSetup) mode(mode string) {
	s.e.t.Helper()
	s.admin.must(204, "PUT", s.appPath+"/base-update", baseUpdateSettings{Mode: mode})
	s.apply()
}

// rebuildByItself turns automatic rebuilds on or off, and deploys that.
func (s *baseSetup) rebuildByItself(on bool) {
	s.e.t.Helper()
	s.admin.must(204, "PUT", s.appPath+"/automatic-rebuild", rebuildSettings{Enabled: on})
	s.apply()
}

// apply deploys what the app has pending, and the deploy goes well.
func (s *baseSetup) apply() {
	s.e.t.Helper()
	s.admin.must(202, "POST", s.appPath+"/deploy", map[string]any{})
	s.healthy()
}

func (s *baseSetup) updates(where string) int {
	return s.e.count("SELECT count(*) FROM builds WHERE kind = 'rebase' AND " + where)
}

// others adds healthy apps that run the same image, as copies of the first one.
func (s *baseSetup) others(n int, environment string) {
	s.e.t.Helper()
	for i := range n {
		id := uuid.New()
		s.e.exec("INSERT INTO apps (id, environment_id, name, latest_revision, deployed_revision) SELECT $1, $2, $3, 1, NULL FROM apps WHERE id = $4", id, environment, fmt.Sprintf("copy-%d-%s", i, id.String()[:4]), s.app)
		s.e.exec("INSERT INTO app_revisions (app_id, number, spec, secrets) SELECT $1, 1, r.spec, '[]' FROM app_revisions r JOIN apps a ON a.id = r.app_id AND r.number = a.deployed_revision WHERE a.id = $2", id, s.app)
		s.e.exec("UPDATE apps SET deployed_revision = 1 WHERE id = $1", id)
	}
	s.healthy()
}

func (s *baseSetup) envID() string {
	p := strings.Split(s.envPath(), "/")
	return p[len(p)-1]
}

// automatic runs the app's automatic update up to its deploy.
func (s *baseSetup) automatic(report string) *agentv1.RebasePayload {
	s.e.t.Helper()
	s.round()
	s.e.tick()
	p, _ := s.readRebase()
	s.rebased(p, digestOf("9"), s.patchedSBOM(), report)
	return p
}

func (s *baseSetup) runs(digest string) bool {
	return s.e.count(`SELECT count(*) FROM apps a JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
		WHERE a.id = $1 AND r.spec->>'image' LIKE '%' || $2`, s.app, digest) == 1
}

func TestAnAppUpdatesByItselfWhenItsModeSaysSo(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	if v := s.view(); !v.Automatic || v.Skipped != "" {
		t.Errorf("the panel doesn't say it comes by itself: %+v", v)
	}
	s.mode(modeManual)
	if s.round(); s.updates("true") != 0 || s.view().Automatic {
		t.Fatal("updated an app that's set to manual")
	}
	s.mode(modeFixes)
	e.exec("UPDATE workload_status SET phase = 'degraded'")
	if s.round(); s.updates("true") != 0 {
		t.Fatal("updated an app that's already unhealthy, which would blame the base image for it")
	}
	s.healthy()
	s.round()
	s.round()
	if n := s.updates("automatic AND triggered_by IS NULL AND status = 'queued'"); n != 1 || s.updates("true") != 1 {
		t.Fatalf("updates queued: %d of %d", n, s.updates("true"))
	}
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'build.rebase' AND actor_type = 'system' AND changes->>'automatic' = 'true'"); n != 1 {
		t.Errorf("recorded as the system's: %d", n)
	}
	if r := admin.do("PUT", s.appPath+"/base-update", baseUpdateSettings{Mode: "sometimes"}); r.Status != 400 {
		t.Errorf("an unknown mode: %d", r.Status)
	}
}

func TestAnUpdateThatFixesNothingWaitsUnlessEveryOneIsWanted(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.newBase(sbomOf("24.04", map[string]string{"libssl3t64": oldSSL, "bash": "5.3"}), reportOf())
	s.healthy()
	if s.round(); s.updates("true") != 0 || s.view().Automatic {
		t.Fatal("restarted an app for an update that fixes nothing")
	}
	s.mode(modeEvery)
	if s.round(); s.updates("automatic") != 1 {
		t.Fatal("an app that wants every update didn't get it")
	}
}

// did says how n more apps did after the platform moved them to the new base image: copies of
// the first app, in its environment.
func (s *baseSetup) did(n int, outcome string) {
	s.e.t.Helper()
	s.e.exec(`WITH picked AS (SELECT a.id FROM apps a WHERE a.name LIKE 'copy-%' AND a.environment_id = $4 AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.app_id = a.id) ORDER BY a.name LIMIT $3),
		done AS (INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, kind, automatic, outcome, outcome_at, base_image, finished_at)
		SELECT id, $1, 'abc', 'x', 'succeeded', 'rebase', true, $5, now(), 'paketo/run@' || $2, now() FROM picked RETURNING app_id)
		INSERT INTO app_base_updates (app_id, skipped_digest, skipped_reason, skipped_at) SELECT app_id, $2, CASE WHEN $5 = 'healthy' THEN 'rollback' ELSE $5 END, now() FROM done`,
		s.ID, digestOf("f"), n, s.envID(), outcome)
}

func TestAFewAppsTryANewBaseImageFirst(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	s.others(9, s.envID())
	s.round()
	s.round()
	if n := s.updates("status = 'queued'"); n != pauseAfter {
		t.Fatalf("%d apps tried it at once, want %d", n, pauseAfter)
	}
	// One broke: only two more may, so nobody takes its place yet.
	e.exec("UPDATE builds SET status = 'succeeded', outcome = 'unhealthy', outcome_at = now() WHERE id = (SELECT id FROM builds WHERE kind = 'rebase' LIMIT 1)")
	e.exec("INSERT INTO app_base_updates (app_id, skipped_digest, skipped_reason, skipped_at) SELECT app_id, $1, 'unhealthy', now() FROM builds WHERE outcome = 'unhealthy'", digestOf("f"))
	if s.round(); s.updates("status = 'queued'") != pauseAfter-1 {
		t.Fatalf("%d under way after one broke", s.updates("status = 'queued'"))
	}
}

func TestUpdatesArriveAFewAtATimeAndAfterNewCode(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	s.others(pauseAfter+maxBaseUpdates+3, s.envID())
	s.did(pauseAfter, outcomeHealthy)
	s.round()
	s.round()
	if n := s.updates("status = 'queued'"); n != maxBaseUpdates {
		t.Fatalf("%d apps at once, want %d", n, maxBaseUpdates)
	}
	// New code queued later still goes first.
	admin.must(202, "POST", s.appPath+"/builds", nil)
	b, err := e.srv.q.ClaimQueuedBuild(context.Background(), s.ID)
	if err != nil || b.Kind != "build" {
		t.Fatalf("claimed a %s first: %v", b.Kind, err)
	}
	// One that finished makes room for the next.
	e.exec("UPDATE builds SET status = 'succeeded' WHERE id = (SELECT id FROM builds WHERE kind = 'rebase' AND status = 'queued' LIMIT 1)")
	if s.round(); s.updates("status = 'queued'") != maxBaseUpdates {
		t.Errorf("%d under way after one finished", s.updates("status = 'queued'"))
	}
}

func TestAnAppThatBreaksGoesBackAndSkipsThatBaseImage(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	_, spec := e.appState(s.app)
	spec.Variables = map[string]string{"MODE": "unfinished"}
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})
	p := s.automatic(reportOf(appHole))
	if !s.runs(digestOf("9")) {
		t.Fatal("the update didn't deploy")
	}
	e.exec("UPDATE deployments SET status = 'applied', finished_at = now() - interval '15 minutes' WHERE status = 'pending'")
	e.exec("UPDATE workload_status SET phase = 'degraded', reason = 'CrashLoopBackOff', revision = (SELECT deployed_revision FROM apps WHERE id = $1), observed_at = now() WHERE app_id = $1", s.app)
	e.srv.settleRuns(context.Background())
	if n := e.count("SELECT count(*) FROM deploy_runs WHERE build_id = $1 AND status = 'failed'", p.BuildId); n != 1 {
		t.Fatal("the run didn't fail")
	}
	s.round()
	if !s.runs(digestOf("e")) {
		t.Fatal("the app was left on the image that broke it")
	}
	if _, latest := e.appState(s.app); latest.Variables["MODE"] != "unfinished" || !strings.HasSuffix(latest.Image, digestOf("e")) {
		t.Errorf("the pending edit: %v on %s", latest.Variables, latest.Image)
	}
	if v := s.view(); v.Status != baseAvailable || v.Skipped != skipUnhealthy || v.Automatic {
		t.Errorf("view: %+v", v)
	}
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'app.base_update.skip' AND changes->>'reason' = 'unhealthy' AND changes->>'undone' = 'true'"); n != 1 {
		t.Errorf("recorded: %d", n)
	}
	s.healthy()
	s.round()
	s.round()
	if s.updates("true") != 1 || !s.runs(digestOf("e")) {
		t.Fatal("tried the same base image again")
	}
	// By hand it still works.
	admin.must(202, "POST", s.appPath+"/base-update", nil)
}

// Someone who starts an update watches it, and may be looking into why it broke.
func TestAnUpdateStartedByHandIsntUndone(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	p, _ := s.update()
	s.rebased(p, digestOf("9"), s.patchedSBOM(), reportOf(appHole))
	e.exec("UPDATE deployments SET status = 'applied', finished_at = now()")
	e.exec("UPDATE deploy_runs SET status = 'failed', finished_at = now() WHERE build_id = $1", p.BuildId)
	s.round()
	if !s.runs(digestOf("9")) || s.view() == nil || e.count("SELECT count(*) FROM app_base_updates WHERE skipped_reason = 'unhealthy'") != 1 {
		t.Fatal("undone, or not remembered")
	}
	// Someone could stop everyone else's updates by breaking their own apps on purpose.
	broken, err := e.srv.q.BrokenByBase(context.Background(), store.BrokenByBaseParams{Digest: digestOf("f")})
	if err != nil || len(broken) != 0 {
		t.Errorf("counted against the base image: %v, %v", broken, err)
	}
}

func TestABaseImageThatBreaksAppsIsPausedEverywhere(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	s.others(pauseAfter+1, s.envID())
	// A cluster that never took the deploy says nothing about the base image.
	s.did(1, outcomeNotApplied)
	s.did(pauseAfter-1, outcomeUnhealthy)
	s.round()
	if e.count("SELECT count(*) FROM base_images WHERE paused_at IS NOT NULL") != 0 || s.updates("status = 'queued'") != 1 {
		t.Fatalf("paused too soon, or more than one app left to try it: %d", s.updates("status = 'queued'"))
	}
	e.exec("DELETE FROM builds WHERE status = 'queued'")
	s.did(1, outcomeUnhealthy)
	before := s.updates("true")
	s.round()
	s.round()
	if s.updates("true") != before || !s.view().Paused || s.view().Automatic {
		t.Fatalf("still updating a paused base image: %+v", s.view())
	}
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'base_update.pause'"); n != 1 {
		t.Errorf("recorded: %d", n)
	}
	var out struct {
		BaseImage baseImageStatus `json:"baseImage"`
	}
	admin.must(200, "GET", "/base-image", nil).json(t, &out)
	if out.BaseImage.PausedAt == nil || len(out.BaseImage.Broken) != pauseAfter || out.BaseImage.Broken[0].Environment == "" {
		t.Errorf("the platform's view: %+v", out.BaseImage)
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	if r := dev.do("POST", "/base-image/resume", nil); r.Status != 403 {
		t.Errorf("a developer resumed it: %d", r.Status)
	}
	admin.must(204, "POST", "/base-image/resume", nil)
	conflictMessage(t, admin.do("POST", "/base-image/resume", nil))
	s.round()
	if s.updates("true") != before+1 || e.count("SELECT count(*) FROM base_images WHERE paused_at IS NOT NULL") != 0 {
		t.Fatal("resuming didn't, or updated the broken apps again")
	}
}

// Found by the security review of 2026-12: three apps of one project could stop the security
// fixes of every other one.
func TestOneProjectCannotPauseTheOthers(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	other := e.createProjectEnv(admin, s.cluster, "Other")
	s.others(pauseAfter, s.envID())
	s.did(pauseAfter, outcomeUnhealthy)
	otherEnv := strings.Split(other, "/")
	s.others(2, otherEnv[len(otherEnv)-1])
	e.exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, builder, builder_image, base_image, image_digest)
		SELECT a.id, b.cluster_id, b.commit_sha, b.image, b.status, b.builder, b.builder_image, b.base_image, b.image_digest FROM apps a, builds b WHERE a.environment_id = $1 AND b.id = $2`, otherEnv[len(otherEnv)-1], s.built)
	e.exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, kind, automatic, outcome, outcome_at, base_image, finished_at)
		SELECT id, $1, 'abc', 'x', 'succeeded', 'rebase', true, 'healthy', now(), 'paketo/run@' || $2, now() FROM apps WHERE environment_id = $3 LIMIT 1`, s.ID, digestOf("f"), otherEnv[len(otherEnv)-1])
	s.round()
	if e.count("SELECT count(*) FROM base_images WHERE paused_at IS NOT NULL") != 0 || s.updates("status = 'queued'") == 0 {
		t.Fatal("one project's broken apps held up everyone")
	}
	if n := e.count("SELECT count(*) FROM builds WHERE status = 'queued' AND app_id = $1", s.app); n != 0 {
		t.Error("the project whose apps broke gets more of the same")
	}
}

// Found by the security review of 2026-12: the first apps on a new base image could all be on
// a cluster that's away, and then no cluster got the update.
func TestAClusterThatIsAwayDoesntHoldUpTheOthers(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	e.exec("UPDATE clusters SET last_seen_at = now() - interval '1 hour'")
	if s.round(); s.updates("true") != 0 {
		t.Fatal("chose an app nobody can update now")
	}
	e.exec("UPDATE clusters SET last_seen_at = now()")
	s.others(pauseAfter, s.envID())
	s.round()
	if n := s.updates("status = 'queued'"); n != pauseAfter {
		t.Fatalf("queued: %d", n)
	}
	// It went away right after they were queued.
	e.exec("UPDATE builds SET created_at = now() - interval '20 minutes' WHERE kind = 'rebase'")
	s.round()
	if n := s.updates("status = 'failed' AND message LIKE '%connected%'"); n != pauseAfter || s.updates("status = 'queued'") != 1 {
		t.Fatalf("%d given up, %d queued instead", n, s.updates("status = 'queued'"))
	}
}

func TestJudgingHowAnAppDid(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	healthy, degraded := &slotStatus{Phase: "healthy"}, &slotStatus{Phase: "degraded"}
	for name, c := range map[string]struct {
		run      string
		applied  bool
		finished *time.Time
		current  bool
		live     *slotStatus
		want     string
	}{
		"ready a moment ago":            {runSucceeded, true, ago(time.Second), true, healthy, ""},
		"healthy all along":             {runSucceeded, true, ago(trialPeriod), true, healthy, outcomeHealthy},
		"stumbled once":                 {runSucceeded, true, ago(time.Minute), true, &slotStatus{Phase: "degraded", Restarts: 1}, ""},
		"keeps crashing":                {runSucceeded, true, ago(time.Minute), true, &slotStatus{Phase: "degraded", Restarts: maxTrialRestarts}, outcomeUnhealthy},
		"unhealthy after the trial":     {runSucceeded, true, ago(trialPeriod), true, degraded, outcomeUnhealthy},
		"caught between two crashes":    {runSucceeded, true, ago(trialPeriod), true, &slotStatus{Phase: "healthy", Restarts: 9}, outcomeUnhealthy},
		"crashes while it deploys":      {runDeploying, true, nil, true, &slotStatus{Phase: "degraded", Restarts: maxTrialRestarts}, outcomeUnhealthy},
		"slow to deploy":                {runDeploying, true, nil, true, &slotStatus{Phase: "degraded", Restarts: 1}, ""},
		"never became ready":            {runFailed, true, ago(0), true, nil, outcomeUnhealthy},
		"the cluster never took it":     {runTimedOut, false, ago(0), true, nil, outcomeNotApplied},
		"something else was deployed":   {runSucceeded, true, ago(time.Minute), false, healthy, outcomeReplaced},
		"replaced before it was ready":  {runSuperseded, true, ago(0), false, nil, outcomeReplaced},
		"the cluster stopped reporting": {runSucceeded, true, ago(trialPeriod), true, nil, ""},
		"and never came back":           {runSucceeded, true, ago(7 * trialPeriod), true, nil, outcomeReplaced},
	} {
		if got := judge(store.BaseUpdatesToJudgeRow{Run: c.run, Automatic: true, Applied: c.applied, FinishedAt: c.finished}, c.current, c.live, now); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// Whoever started an update by hand decides while it deploys.
	if got := judge(store.BaseUpdatesToJudgeRow{Run: runDeploying, Applied: true}, true, &slotStatus{Phase: "degraded", Restarts: 9}, now); got != "" {
		t.Errorf("by hand: %q", got)
	}
}

// An app without a health check is ready the moment it starts, so its deploy succeeds even if
// it crashes a second later.
func TestAnAppThatCrashesAfterItsDeploySucceededGoesBack(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	p := s.automatic(reportOf(appHole))
	s.healthy()
	s.round()
	if e.count("SELECT count(*) FROM builds WHERE id = $1 AND outcome = ''", p.BuildId) != 1 {
		t.Fatal("judged at once")
	}
	e.exec("UPDATE workload_status SET phase = 'degraded', restarts = 4, observed_at = now() WHERE app_id = $1", s.app)
	s.round()
	if !s.runs(digestOf("e")) || s.view().Skipped != skipUnhealthy {
		t.Fatalf("left on the image that crashes: %+v", s.view())
	}
	if e.count("SELECT count(*) FROM builds WHERE id = $1 AND outcome = 'unhealthy'", p.BuildId) != 1 {
		t.Error("doesn't count against the base image")
	}
}

func TestANewerBaseImageStartsAfresh(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	e.exec("INSERT INTO app_base_updates (app_id, skipped_digest, skipped_reason, skipped_at) VALUES ($1, $2, 'unhealthy', now())", s.app, digestOf("f"))
	e.exec("UPDATE base_images SET paused_at = now(), checked_at = now() - interval '2 hours'")
	e.srv.imagePlatforms = func(context.Context, string, imagewatch.Auth) (imagewatch.Platforms, error) {
		return imagewatch.Platforms{Digest: digestOf("a"), Images: map[string]string{"amd64": digestOf("1")}}, nil
	}
	if err := e.srv.checkBaseImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.round()
	if s.updates("base_image LIKE '%"+digestOf("a")+"'") != 1 {
		t.Fatal("the next base image wasn't offered as usual")
	}
}

func TestARollbackOfAnUpdateIsRespected(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	first := e.count("SELECT deployed_revision FROM apps WHERE id = $1", s.app)
	s.automatic(reportOf(appHole))
	s.healthy()
	admin.must(202, "POST", s.appPath+"/rollback", rollbackRequest{Revision: int32(first)})
	s.healthy()
	s.round()
	if v := s.view(); v.Skipped != skipRollback || s.updates("true") != 1 || !s.runs(digestOf("e")) {
		t.Fatalf("brought back what someone rolled back: %+v", v)
	}
	// An ordinary deploy on the same base image isn't a rollback of it.
	e.exec("DELETE FROM app_base_updates")
	_, spec := e.appState(s.app)
	spec.Variables = map[string]string{"A": "b"}
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})
	admin.must(202, "POST", s.appPath+"/deploy", map[string]any{})
	if v := s.view(); v.Skipped != "" {
		t.Errorf("a deploy counted as a rollback: %+v", v)
	}
}

func TestAutomaticUpdatesFollowTheEnvironmentsApproval(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	s.automatic(reportOf(appHole))
	request := func() string {
		var out struct {
			Requests           []struct{ ID, Summary string } `json:"requests"`
			ApproveBaseUpdates bool                           `json:"approveBaseUpdates"`
		}
		admin.must(200, "GET", s.envPath()+"/requests", nil).json(t, &out)
		if len(out.Requests) != 1 || !out.ApproveBaseUpdates {
			t.Fatalf("requests: %+v", out)
		}
		return out.Requests[0].ID
	}
	first := request()
	if s.round(); s.updates("true") != 1 || !s.runs(digestOf("e")) {
		t.Fatal("asked twice, or shipped without approval")
	}

	// A newer base image replaces the request still waiting.
	e.exec("UPDATE base_images SET digest = $1, digests = ARRAY[$1]", digestOf("a"))
	s.round()
	e.tick()
	p, _ := s.readRebase()
	s.agent.finish(p.BuildId, digestOf("7"), p.BaseImage)
	e.waitFor("the newer update", "SELECT count(*) FROM builds WHERE kind = 'rebase' AND image_digest LIKE 'sha256:777%'")
	e.srv.scanTick(context.Background())
	sc, _ := s.agent.readScan()
	s.matched(sc.ScanId, s.patchedSBOM(), reportOf(appHole))
	second := request()
	if second == first {
		t.Fatal("the older request is still the one waiting")
	}

	// Turning it down is an answer.
	admin.must(204, "POST", s.envPath()+"/requests/"+second+"/reject", nil)
	if s.round(); s.view().Skipped != skipRejected || s.updates("true") != 2 {
		t.Fatalf("asked again after a no: %+v", s.view())
	}
}

func TestBaseUpdatesCanGoWithoutApprovalWhereDeploysNeedIt(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	off := false
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, ApproveBaseUpdates: &off})
	// A client that doesn't know the setting leaves it alone.
	admin.must(204, "PUT", s.envPath()+"/approval", map[string]any{"requireApproval": true, "allowSelfApproval": true})
	s.automatic(reportOf(appHole))
	if !s.runs(digestOf("9")) || e.count("SELECT count(*) FROM deploy_requests") != 0 {
		t.Fatal("asked for approval, or didn't ship")
	}
	_, spec := e.appState(s.app)
	spec.Variables = map[string]string{"A": "b"}
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})
	var res deployResult
	admin.must(202, "POST", s.appPath+"/deploy", map[string]any{}).json(t, &res)
	if res.Status != "requested" {
		t.Errorf("a normal deploy went out without approval: %s", res.Status)
	}
}

func TestAnUpdateThatCantRunIsTriedThreeTimes(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	fail := func(finished string) {
		e.exec("UPDATE builds SET status = 'failed', finished_at = now() - $1::interval WHERE kind = 'rebase' AND status = 'queued'", finished)
	}
	s.round()
	fail("1 minute")
	if s.round(); s.updates("true") != 1 {
		t.Fatal("tried again at once")
	}
	e.exec("UPDATE builds SET finished_at = now() - interval '2 hours' WHERE kind = 'rebase'")
	for range 5 {
		s.round()
		fail("2 hours")
	}
	if n := s.updates("true"); n != 3 {
		t.Fatalf("tries: %d", n)
	}
	if e.count("SELECT count(*) FROM base_images WHERE paused_at IS NOT NULL") != 0 {
		t.Error("a registry that's down paused the base image")
	}
}

func TestStoppingAnUpdateTurnsItDown(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	s.round()
	admin.must(204, "POST", s.appPath+"/builds/"+s.view().Update.BuildID.String()+"/stop", nil)
	if s.round(); s.view().Skipped != skipStopped || s.updates("true") != 1 {
		t.Fatalf("view: %+v", s.view())
	}
}

func TestTheUpdateModeFollowsACopyAndARestore(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.mode(modeManual)
	e.exec("UPDATE app_base_updates SET skipped_digest = $1, skipped_reason = 'rollback', skipped_at = now()", digestOf("f"))
	admin.must(201, "POST", s.appPath+"/duplicate", duplicateRequest{Name: "copy"})
	if n := e.count("SELECT count(*) FROM app_base_updates u JOIN apps a ON a.id = u.app_id WHERE a.name = 'copy' AND u.mode = 'manual' AND u.skipped_digest = ''"); n != 1 {
		t.Error("the copy lost the mode, or skips what only the original should")
	}
	admin.must(204, "DELETE", s.appPath, nil)
	admin.must(200, "POST", s.envPath()+"/deleted-apps/"+s.app.String()+"/restore", nil)
	if n := e.count("SELECT count(*) FROM app_base_updates WHERE app_id = $1 AND mode = 'manual' AND skipped_reason = 'rollback'", s.app); n != 1 {
		t.Error("the restored app updates in another way than before")
	}
}

// On blue/green the old version serves until the new one is ready, so giving up a new one
// that broke must leave it serving.
func TestABlueGreenUpdateThatBreaksIsGivenUp(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	e.exec(`UPDATE app_revisions SET spec = spec || '{"deploy":{"strategy":"blueGreen"}}'`)
	e.exec("INSERT INTO app_rollouts (app_id, active_slot, live_revision, phase) SELECT id, 'blue', deployed_revision, 'idle' FROM apps WHERE id = $1", s.app)
	live := e.count("SELECT deployed_revision FROM apps WHERE id = $1", s.app)
	p := s.automatic(reportOf(appHole))
	if !s.runs(digestOf("9")) || e.count("SELECT count(*) FROM app_rollouts WHERE phase = 'deploying' AND live_revision = $1", live) != 1 {
		t.Fatal("the update didn't go to the other slot")
	}
	e.exec("UPDATE deployments SET status = 'applied', finished_at = now()")
	e.exec("UPDATE app_rollouts SET phase = 'failed', message = 'It keeps crashing.'")
	e.exec("UPDATE deploy_runs SET status = 'failed', finished_at = now() WHERE build_id = $1", p.BuildId)
	s.round()
	if n := e.count("SELECT count(*) FROM apps a JOIN app_rollouts r ON r.app_id = a.id WHERE a.id = $1 AND a.deployed_revision = $2 AND r.live_revision = $2 AND r.phase = 'idle'", s.app, live); n != 1 {
		t.Fatal("the version that serves changed")
	}
	if _, spec := e.appState(s.app); !strings.HasSuffix(spec.Image, digestOf("e")) {
		t.Errorf("the image that broke it is left as a pending change: %s", spec.Image)
	}
}

func TestOnImageLeavesAnotherImageAlone(t *testing.T) {
	raw := []byte(`{"image":"reg/other@sha256:aa","port":1}`)
	if out, was, err := onImage(raw, "reg/app@sha256:bb", "reg/app@sha256:cc", builderBuildpacks); err != nil || was != "reg/other@sha256:aa" || !slices.Equal(out, raw) {
		t.Errorf("got %s, was %s, %v", out, was, err)
	}
}
