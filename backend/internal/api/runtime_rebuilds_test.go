package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// nodeHole is a vulnerability in the runtime of an image that has Node 22.10.0, as Trivy
// reports it once the runtime was added to the package list.
var (
	nodeHole = vuln{id: "CVE-NODE", pkg: "node", installed: "22.10.0", fixed: "22.22.0, 24.13.0", severity: "HIGH", class: "lang-pkgs", kind: "bitnami"}
	npmHole  = vuln{id: "CVE-NPM", pkg: "tar", installed: "6.2.0", fixed: "6.2.1", severity: "HIGH", class: "lang-pkgs",
		target: "layers/paketo-buildpacks_node-engine/node/lib/node_modules/npm/node_modules/tar/package.json"}
)

// rebuildSetup is baseSetup with an app on Node 22.10.0, healthy and on the current base
// image, while a newer builder is out.
type rebuildSetup struct{ *baseSetup }

func (e *env) rebuildSetup(admin *client, found ...vuln) *rebuildSetup {
	e.t.Helper()
	s := &rebuildSetup{e.baseSetup(admin)}
	e.srv.imagePlatforms = func(_ context.Context, image string, _ imagewatch.Auth) (imagewatch.Platforms, error) {
		if strings.Contains(image, "builder") {
			return imagewatch.Platforms{Digest: digestOf("c"), Images: map[string]string{"arm64": digestOf("3")}}, nil
		}
		return imagewatch.Platforms{Digest: digestOf("b"), Images: map[string]string{"arm64": digestOf("b")}}, nil
	}
	e.exec("UPDATE builds SET runtimes = '{node@22.10.0}'")
	s.rematch(reportOf(found...))
	for _, check := range []func(context.Context) error{e.srv.checkBaseImage, e.srv.checkBuilder} {
		if err := check(context.Background()); err != nil {
			e.t.Fatal(err)
		}
	}
	e.exec("DELETE FROM scans WHERE status = 'queued'")
	s.healthy()
	return s
}

// rematch matches the running image's package list again.
func (s *rebuildSetup) rematch(report string) {
	s.e.trivyReports(report)
	s.e.exec("UPDATE scans SET status = 'pending' WHERE subject = $1", digestOf("e"))
	s.e.srv.matchScans(context.Background())
}

func (s *rebuildSetup) rebuilds(where string) int {
	return s.e.count("SELECT count(*) FROM builds WHERE kind = 'rebuild' AND " + where)
}

func (s *rebuildSetup) shown() *runtimeView {
	s.e.t.Helper()
	var out struct {
		Runtime *runtimeView `json:"runtime"`
	}
	s.admin.must(200, "GET", s.appPath+"/base-update", nil).json(s.e.t, &out)
	return out.Runtime
}

// rebuild runs the app's automatic rebuild up to its image, on a Node of a version, and has
// the image scanned.
func (s *rebuildSetup) rebuild(digest, node, report string) *agentv1.BuildPayload {
	s.e.t.Helper()
	p := s.rebuilt(digest, node)
	s.matched(p.BuildId, s.patchedSBOM(), report)
	return p
}

func (s *rebuildSetup) rebuilt(digest, node string) *agentv1.BuildPayload {
	s.e.t.Helper()
	s.round()
	s.e.tick()
	p, _ := s.agent.readBuild()
	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "succeeded",
		Digest: digest, BaseImage: "docker.io/paketo/run@" + digestOf("b"), Runtimes: []string{"node@" + node, "icu@79.1"}}}})
	s.e.waitFor("the rebuild", "SELECT count(*) FROM builds WHERE id = '"+p.BuildId+"' AND status = 'succeeded'")
	if s.runs(digest) {
		s.e.t.Fatal("deployed before anyone knew what it fixes")
	}
	return p
}

// trail is what the audit log says happened by itself, oldest first.
func (s *rebuildSetup) trail() []string {
	s.e.t.Helper()
	rows, err := s.e.app.Query(context.Background(), `SELECT action, project_id IS NOT NULL, changes FROM audit_events
		WHERE changes->>'automatic' = 'true' OR action LIKE '%rebuild%' ORDER BY seq`)
	if err != nil {
		s.e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action string
		var project bool
		var raw []byte
		if err := rows.Scan(&action, &project, &raw); err != nil {
			s.e.t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"app"`) && !strings.HasPrefix(action, "rebuild.") {
			s.e.t.Errorf("%s doesn't name the app: %s", action, raw)
		}
		if !project && !strings.HasPrefix(action, "rebuild.") {
			s.e.t.Errorf("%s doesn't name the project, so its people can't see it", action)
		}
		var c map[string]any
		if err := json.Unmarshal(raw, &c); err != nil {
			s.e.t.Fatal(err)
		}
		for _, k := range []string{"outcome", "approval", "deployed", "undone"} {
			if v, ok := c[k]; ok {
				action += fmt.Sprintf(" %s=%v", k, v)
			}
		}
		out = append(out, action)
	}
	return out
}

func (s *rebuildSetup) wantTrail(want ...string) {
	s.e.t.Helper()
	if got := s.trail(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		s.e.t.Errorf("the audit log says\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestAnAppIsRebuiltWhenItsRuntimeHasVulnerabilities(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole, npmHole, appHole)
	if v := s.shown(); v == nil || v.Fixes != 2 || !v.Automatic || strings.Join(v.Runtimes, ",") != "Node.js 22.10.0,tar 6.2.0" {
		t.Fatalf("shown: %+v", v)
	}
	_, spec := e.appState(s.app)
	spec.Variables = map[string]string{"MODE": "unfinished"}
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})

	// Trivy gets the runtime the build reported, which the cluster's scan didn't list.
	var asked string
	p := s.rebuild(digestOf("9"), "22.22.1", reportOf(appHole))
	run := e.srv.runTrivy
	e.srv.runTrivy = func(ctx context.Context, args ...string) ([]byte, error) {
		if raw, err := os.ReadFile(args[len(args)-1]); err == nil {
			asked = string(raw)
		}
		return run(ctx, args...)
	}
	e.exec("UPDATE scans SET status = 'pending' WHERE subject = $1", digestOf("9"))
	e.srv.matchScans(context.Background())
	if !strings.Contains(asked, "pkg:bitnami/node@22.22.1") || strings.Contains(asked, "icu") {
		t.Errorf("matched %s", asked)
	}

	if p.BuilderImage != "paketo/builder@"+digestOf("c") || p.BuildContext != "services/shop" || !strings.Contains(p.Image, "-bcccccccccccc-") {
		t.Errorf("built %s with %s from %s", p.Image, p.BuilderImage, p.BuildContext)
	}
	if e.count("SELECT count(*) FROM builds WHERE id = $1 AND commit_sha = (SELECT commit_sha FROM builds WHERE kind = 'build')", p.BuildId) != 1 {
		t.Error("built another commit than the one that runs")
	}
	e.srv.releaseHeldBuilds(context.Background())
	if !s.runs(digestOf("9")) {
		t.Fatal("a rebuild that fixes the runtime didn't deploy")
	}
	if _, latest := e.appState(s.app); latest.Variables["MODE"] != "unfinished" || !strings.HasSuffix(latest.Image, digestOf("9")) {
		t.Errorf("the pending edit: %v on %s", latest.Variables, latest.Image)
	}
	s.healthy()
	e.exec("UPDATE deploy_runs SET finished_at = now() - interval '6 minutes'")
	s.round()
	s.round()
	if s.rebuilds("outcome = 'healthy'") != 1 || s.rebuilds("true") != 1 {
		t.Error("not judged, or rebuilt again")
	}
	if v := s.shown(); v.Fixes != 0 || v.Automatic {
		t.Errorf("shown afterwards: %+v", v)
	}
	s.wantTrail("build.rebuild", "build.succeeded", "build.gate outcome=passed deployed=true")
	var why string
	if err := e.app.QueryRow(context.Background(), "SELECT changes->>'because' FROM audit_events WHERE action = 'build.rebuild' AND actor_type = 'system'").Scan(&why); err != nil ||
		!strings.Contains(why, "CVE-NODE in Node.js 22.10.0") || strings.Contains(why, "CVE-APP") {
		t.Errorf("the reason on record: %s, %v", why, err)
	}
	if e.count("SELECT count(*) FROM audit_events WHERE action = 'build.gate' AND changes->>'fixed' LIKE '%CVE-NODE%'") != 1 {
		t.Error("what it fixed isn't on record")
	}
}

func TestOptingOutOfRebuilds(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	admin.must(204, "PUT", s.appPath+"/automatic-rebuild", rebuildSettings{Enabled: false})
	if s.round(); s.rebuilds("true") != 0 || s.shown().Automatic || s.shown().Fixes != 1 {
		t.Fatalf("rebuilt an app that opted out, or stopped showing what's wrong: %+v", s.shown())
	}
	if !hasEvent(admin.audit("&action=app.rebuild.set"), "app.rebuild.set", "success") {
		t.Error("opting out isn't on record")
	}
	// Manual promises that the app only restarts when someone says so.
	admin.must(204, "PUT", s.appPath+"/automatic-rebuild", rebuildSettings{Enabled: true})
	s.mode(modeManual)
	if s.round(); s.rebuilds("true") != 0 || s.shown().Automatic {
		t.Fatal("rebuilt an app that's set to manual")
	}
	// Choosing a mode leaves the switch as it was.
	admin.must(204, "PUT", s.appPath+"/automatic-rebuild", rebuildSettings{Enabled: false})
	s.mode(modeEvery)
	if s.round(); s.rebuilds("true") != 0 {
		t.Fatal("changing the mode turned rebuilds on again")
	}
	admin.must(204, "PUT", s.appPath+"/automatic-rebuild", rebuildSettings{Enabled: true})
	if s.round(); s.rebuilds("status = 'queued'") != 1 {
		t.Fatal("opting in again does nothing")
	}
}

func TestWhatDoesNotStartARebuild(t *testing.T) {
	for name, c := range map[string]struct {
		found  []vuln
		change string
	}{
		"only the app's own packages":   {[]vuln{appHole}, ""},
		"no fix yet":                    {[]vuln{{id: "CVE-1", pkg: "node", installed: "22.10.0", severity: "CRITICAL", class: "lang-pkgs", kind: "bitnami"}}, ""},
		"fixed only in another version": {[]vuln{{id: "CVE-1", pkg: "node", installed: "22.10.0", fixed: "24.13.0", severity: "CRITICAL", class: "lang-pkgs", kind: "bitnami"}}, ""},
		"the same builder":              {[]vuln{nodeHole}, "UPDATE base_images SET digest = 'sha256:' || repeat('d', 60) || 'test', digests = ARRAY['sha256:' || repeat('d', 60) || 'test'] WHERE source LIKE 'builder:%'"},
		"build settings changed since":  {[]vuln{nodeHole}, "UPDATE repo_links SET build_args = '{\"NODE_ENV\":\"other\"}'"},
		"a Dockerfile from now on":      {[]vuln{nodeHole}, "UPDATE repo_links SET builder = 'dockerfile'"},
		"an unhealthy app":              {[]vuln{nodeHole}, "UPDATE workload_status SET phase = 'degraded'"},
		"new code on its way":           {[]vuln{nodeHole}, "INSERT INTO builds (app_id, cluster_id, commit_sha, image, status) SELECT app_id, cluster_id, 'new', 'x', 'waiting' FROM builds LIMIT 1"},
		"ignored for now": {[]vuln{nodeHole}, `INSERT INTO app_finding_ignores (id, app_id, kind, rule_id, package, reason, expires_at, created_by)
			SELECT gen_random_uuid(), id, 'vulnerability', 'CVE-NODE', 'Node.js', 'not used', now() + interval '1 day', (SELECT id FROM users LIMIT 1) FROM apps`},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, withRebase)
			admin, _ := e.signInAdmin()
			s := e.rebuildSetup(admin, c.found...)
			if c.change != "" {
				e.exec(c.change)
			}
			if s.round(); s.rebuilds("true") != 0 {
				t.Fatal("rebuilt")
			}
		})
	}
}

func TestARebuildThatFixesNothingIsntDeployed(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	// Without a gate, the scan is still waited for.
	admin.must(200, "PUT", s.appPath+"/security-gate", map[string]any{"blockVulnerabilities": false, "minSeverity": "critical", "blockSecrets": false})
	s.rebuild(digestOf("9"), "22.10.0", reportOf(nodeHole))
	e.srv.releaseHeldBuilds(context.Background())
	if s.runs(digestOf("9")) || e.count("SELECT count(*) FROM deployments") != 1 {
		t.Fatal("restarted the app for nothing")
	}
	if v := s.shown(); s.rebuilds("outcome = 'no_gain'") != 1 || !strings.Contains(v.Failed, "same vulnerabilities") {
		t.Errorf("shown: %+v", v)
	}
	s.wantTrail("build.rebuild", "build.succeeded", "build.gate outcome=dropped")

	newer := func(digest string) {
		e.exec("UPDATE base_images SET digest = $1, digests = ARRAY[$1] WHERE source LIKE 'builder:%'", digestOf(digest))
	}
	s.round()
	newer("4")
	if s.round(); s.rebuilds("true") != 1 {
		t.Fatal("built again within the week, for a version the repo probably pins")
	}
	// A base image update changes the image, but not what the repo pins.
	e.exec("UPDATE findings SET first_seen = now() - interval '1 hour'")
	e.exec("UPDATE builds SET outcome_at = now() - interval '8 days' WHERE outcome = 'no_gain'")
	e.exec("UPDATE findings SET first_seen = now() - interval '9 days'")
	if s.round(); s.rebuilds("status = 'queued'") != 1 {
		t.Fatal("never tried again")
	}
	e.exec("DELETE FROM builds WHERE status = 'queued'")
	e.exec("UPDATE builds SET outcome_at = now() WHERE outcome = 'no_gain'")
	if s.round(); s.rebuilds("true") != 1 {
		t.Fatal("tried again too soon")
	}
	// Something found since then may well be fixed.
	other := nodeHole
	other.id = "CVE-NEW"
	s.rematch(reportOf(nodeHole, other))
	if s.round(); s.rebuilds("status = 'queued'") != 1 {
		t.Fatal("a new vulnerability waited for the week to end")
	}
}

// An older agent doesn't report runtimes. Their findings are then missing, not fixed.
func TestARebuildWithoutRuntimesIsntTakenForAFix(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.round()
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finish(p.BuildId, digestOf("9"), "docker.io/paketo/run@"+digestOf("b"))
	e.waitFor("the rebuild", "SELECT count(*) FROM builds WHERE kind = 'rebuild' AND status = 'succeeded'")
	s.matched(p.BuildId, s.patchedSBOM(), reportOf())
	e.srv.releaseHeldBuilds(context.Background())
	if s.runs(digestOf("9")) {
		t.Fatal("deployed an image whose runtime isn't known")
	}
}

// A rebuild can bring in a newer library, and a worse one, where the repo doesn't pin it.
func TestTheGateChecksWhatARebuildBringsIn(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole, appHole)
	worse := vuln{id: "CVE-WORSE", pkg: "qs", installed: "7.0.0", fixed: "7.0.1", severity: "CRITICAL", class: "lang-pkgs", target: "workspace/node_modules/qs/package.json"}
	s.rebuild(digestOf("9"), "22.22.1", reportOf(appHole, worse))
	e.srv.releaseHeldBuilds(context.Background())
	if s.runs(digestOf("9")) {
		t.Fatal("deployed a new critical vulnerability")
	}
	if v := s.shown(); v.Skipped != skipBlocked || !strings.Contains(v.Failed, "CVE-WORSE") || strings.Contains(v.Failed, "CVE-APP") {
		t.Errorf("shown: %+v", v)
	}
	s.wantTrail("build.rebuild", "build.succeeded", "build.gate outcome=blocked")
	if s.round(); s.rebuilds("true") != 1 {
		t.Error("tried the same builder again")
	}
}

func TestARebuildThatBreaksTheAppIsUndone(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	p := s.rebuild(digestOf("9"), "22.22.1", reportOf())
	e.srv.releaseHeldBuilds(context.Background())
	s.healthy()
	e.exec("UPDATE workload_status SET phase = 'degraded', restarts = 4, observed_at = now() WHERE app_id = $1", s.app)
	s.round()
	if !s.runs(digestOf("e")) || s.shown().Skipped != skipUnhealthy {
		t.Fatalf("left on the image that crashes: %+v", s.shown())
	}
	s.healthy()
	if s.round(); s.rebuilds("true") != 1 {
		t.Error("tried the same builder again")
	}
	s.wantTrail("build.rebuild", "build.succeeded", "build.gate outcome=passed deployed=true", "app.rebuild.skip undone=true")
	if e.count("SELECT count(*) FROM deployments WHERE message = 'Automatic rebuild undone'") != 1 || e.count("SELECT count(*) FROM builds WHERE id = $1 AND outcome = 'unhealthy'", p.BuildId) != 1 {
		t.Error("the deploys don't say so")
	}
	// It says nothing about the base image.
	if broken, err := e.srv.q.BrokenByBase(context.Background(), store.BrokenByBaseParams{Digest: digestOf("b")}); err != nil || len(broken) != 0 {
		t.Errorf("blamed on the base image: %v, %v", broken, err)
	}
}

func TestRebuildsWaitForApprovalWhereDeploysDo(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	// Going without approval is for base images only: a rebuild runs the app's build again.
	off := false
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true, ApproveBaseUpdates: &off})
	s.rebuild(digestOf("9"), "22.22.1", reportOf())
	e.srv.releaseHeldBuilds(context.Background())
	if s.runs(digestOf("9")) || s.shown().Update == nil || s.shown().Update.State != "approval" {
		t.Fatalf("not waiting for approval: %+v", s.shown())
	}
	s.wantTrail("build.rebuild", "build.succeeded", "build.gate outcome=passed approval=requested")
	if s.round(); s.rebuilds("true") != 1 {
		t.Error("asked twice")
	}
	var out struct {
		Requests []struct{ ID, Summary string } `json:"requests"`
	}
	admin.must(200, "GET", s.envPath()+"/requests", nil).json(t, &out)
	if len(out.Requests) != 1 || !strings.Contains(out.Requests[0].Summary, "Rebuild shop") {
		t.Fatalf("requests: %+v", out)
	}
	admin.must(202, "POST", s.envPath()+"/requests/"+out.Requests[0].ID+"/approve", nil)
	if !s.runs(digestOf("9")) {
		t.Fatal("approving it didn't deploy it")
	}
}

func TestTurningDownARebuildIsRemembered(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.round()
	var id string
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM builds WHERE kind = 'rebuild'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "POST", s.appPath+"/builds/"+id+"/stop", nil)
	if s.round(); s.rebuilds("true") != 1 || s.shown().Skipped != skipStopped {
		t.Fatalf("started again after someone stopped it: %+v", s.shown())
	}
	// The next builder is another matter.
	e.exec("UPDATE base_images SET digest = $1, digests = ARRAY[$1] WHERE source LIKE 'builder:%'", digestOf("4"))
	if s.round(); s.rebuilds("status = 'queued'") != 1 {
		t.Fatal("skips every builder from now on")
	}
}

func TestARollbackOfARebuildIsRespected(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	first := e.count("SELECT deployed_revision FROM apps WHERE id = $1", s.app)
	s.rebuild(digestOf("9"), "22.22.1", reportOf())
	e.srv.releaseHeldBuilds(context.Background())
	s.healthy()
	admin.must(202, "POST", s.appPath+"/rollback", rollbackRequest{Revision: int32(first)})
	s.healthy()
	if s.round(); s.rebuilds("true") != 1 || s.shown().Skipped != skipRollback || !s.runs(digestOf("e")) {
		t.Fatalf("brought back what someone rolled back: %+v", s.shown())
	}
}

func TestABuilderThatBreaksAppsIsPausedEverywhere(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.others(pauseAfter, s.envID())
	e.exec("INSERT INTO repo_links (app_id, git_connection_id, repo, branch, dockerfile_path, builder) SELECT a.id, l.git_connection_id, l.repo, l.branch, l.dockerfile_path, l.builder FROM apps a, repo_links l WHERE a.name LIKE 'copy-%' AND l.app_id = $1", s.app)
	e.exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, kind, automatic, outcome, outcome_at, builder_image, finished_at)
		SELECT id, $1, 'abc', 'x', 'succeeded', 'rebuild', true, 'unhealthy', now(), 'paketo/builder@' || $2, now() FROM apps WHERE name LIKE 'copy-%'`, s.ID, digestOf("c"))
	s.round()
	s.round()
	if s.rebuilds("status = 'queued'") != 0 || !s.shown().Paused || s.shown().Automatic {
		t.Fatalf("still rebuilding: %+v", s.shown())
	}
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'rebuild.pause' AND actor_type = 'system' AND changes->>'broken' LIKE '%copy-%'"); n != 1 {
		t.Errorf("recorded: %d", n)
	}
	// Base images are paused on their own.
	if e.count("SELECT count(*) FROM base_images WHERE paused_at IS NOT NULL") != 1 {
		t.Error("base image updates stopped too")
	}
	var out struct {
		BaseImage, Builder *baseImageStatus
	}
	admin.must(200, "GET", "/base-image", nil).json(t, &out)
	if out.Builder == nil || out.Builder.PausedAt == nil || len(out.Builder.Broken) != pauseAfter || out.BaseImage.PausedAt != nil {
		t.Errorf("the platform's view: %+v, %+v", out.Builder, out.BaseImage)
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	if r := dev.do("POST", "/builder/resume", nil); r.Status != 403 {
		t.Errorf("a developer resumed it: %d", r.Status)
	}
	conflictMessage(t, admin.do("POST", "/base-image/resume", nil))
	admin.must(204, "POST", "/builder/resume", nil)
	if s.round(); s.rebuilds("status = 'queued'") != 1 {
		t.Error("resuming didn't")
	}
	if !hasEvent(admin.audit("&action=rebuild.resume"), "rebuild.resume", "success") {
		t.Error("resuming isn't on record")
	}
}

func TestOnlyAFewRebuildsRunAtOnce(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.others(5, s.envID())
	e.exec(`INSERT INTO repo_links (app_id, git_connection_id, repo, branch, dockerfile_path, build_context, build_args, builder)
		SELECT a.id, l.git_connection_id, l.repo, l.branch, l.dockerfile_path, l.build_context, l.build_args, l.builder FROM apps a, repo_links l WHERE a.name LIKE 'copy-%' AND l.app_id = $1`, s.app)
	s.round()
	s.round()
	if n := s.rebuilds("status = 'queued'"); n != maxRebuilds {
		t.Fatalf("%d rebuilds at once, want %d", n, maxRebuilds)
	}
}

// Updates nobody watches must not fail without a trace.
func TestUpdatesThatNeverRunAreOnRecord(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.round()
	e.exec("UPDATE builds SET created_at = now() - interval '20 minutes' WHERE status = 'queued'")
	s.round()
	s.wantTrail("build.rebuild", "build.failed")
	if e.count("SELECT count(*) FROM audit_events WHERE action = 'build.failed' AND actor_type = 'system' AND changes->>'reason' LIKE '%connected%'") != 1 {
		t.Error("the reason isn't on record")
	}
	if v := s.shown(); !strings.Contains(v.Failed, "connected") {
		t.Errorf("shown: %+v", v)
	}

	// Nor one a cluster took on and went silent about.
	e.exec("UPDATE builds SET finished_at = now() - interval '2 hours' WHERE kind = 'rebuild'")
	s.round()
	e.tick()
	s.agent.readBuild()
	e.exec("UPDATE builds SET dispatched_at = now() - interval '40 minutes' WHERE status IN ('dispatched', 'running')")
	if err := e.srv.expireBuilds(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.wantTrail("build.rebuild", "build.failed", "build.rebuild", "build.failed")

	// An app that asks for a version newer buildpacks dropped fails every time.
	e.srv.settleRuns(context.Background())
	for i, builder := range []string{"4", "5", "6", "7"} {
		e.exec("UPDATE builds SET finished_at = now() - interval '2 hours' WHERE kind = 'rebuild'")
		e.exec("UPDATE base_images SET digest = $1, digests = ARRAY[$1] WHERE source LIKE 'builder:%'", digestOf(builder))
		s.round()
		e.exec("UPDATE builds SET status = 'failed', finished_at = now() WHERE status = 'queued'")
		if n := s.rebuilds("true"); n != 3 {
			t.Fatalf("%d tries after %d more builders", n, i+1)
		}
	}
	e.exec("UPDATE builds SET finished_at = now() - interval '8 days' WHERE kind = 'rebuild'")
	if s.round(); s.rebuilds("true") != 4 {
		t.Error("gave up for good")
	}
}

// Apps deleted before rebuilds existed come back with them on, as any other app.
func TestRestoringAnAppFromBeforeRebuilds(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	rows := fmt.Sprintf(`[{"app_id":%q,"mode":"every","skipped_digest":"","skipped_reason":"","skipped_at":null,"updated_by":null,"updated_at":"2026-12-27T00:00:00Z"}]`, s.app)
	if err := e.srv.q.RestoreBaseUpdates(context.Background(), []byte(rows)); err != nil {
		t.Fatal(err)
	}
	if set, err := e.srv.q.GetAppBaseUpdates(context.Background(), s.app); err != nil || !set.Rebuild || set.Mode != modeEvery {
		t.Errorf("%+v, %v", set, err)
	}
}

// Every build uses the newest runtime there is, so refusing one for a hole in it would stop an
// app's own fixes until newer buildpacks come out. A version the repo chose is another matter.
func TestTheGateLeavesOutWhatOnlyNewerBuildpacksFix(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin)
	hole := vuln{id: "CVE-NODE", pkg: "node", installed: "22.10.0", severity: "CRITICAL", class: "lang-pkgs", kind: "bitnami"}
	gate := func(fixed string) (gateVerdict, findingView) {
		t.Helper()
		hole.fixed = fixed
		s.rematch(reportOf(hole))
		var out struct {
			Findings []findingView `json:"findings"`
		}
		admin.must(200, "GET", s.appPath+"/security", nil).json(t, &out)
		if len(out.Findings) != 1 {
			t.Fatalf("findings: %+v", out.Findings)
		}
		return e.srv.judgeFindings(context.Background(), e.srv.q, defaultGate(), s.app, "shop", digestOf("e")), out.Findings[0]
	}
	if v, f := gate("22.22.0, 24.13.0"); !v.passed() || f.FixedBy != fixedByRebuild || f.NotBlocking != passedRuntime {
		t.Errorf("blocked on what nobody deploying can fix: %+v, %+v", v, f)
	}
	if v, f := gate("24.13.0"); v.passed() || f.FixedBy != fixedByVersion || f.NotBlocking != "" {
		t.Errorf("let through what choosing another version fixes: %+v, %+v", v, f)
	}
	// An image nobody built with buildpacks can have a file at any path.
	e.exec("UPDATE builds SET builder = 'dockerfile'")
	if v, _ := gate("22.22.0"); v.passed() {
		t.Error("skipped it in an image from a Dockerfile")
	}
}

// A cluster says itself which digest its build made. It must not be able to add runtimes, and
// with them vulnerabilities, to an image that others run.
func TestAClusterCannotAddRuntimesToAnothersImage(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	e.rebuildSetup(admin)
	runtimes := func() string {
		t.Helper()
		got, err := e.srv.q.ImageRuntimes(context.Background(), digestOf("e"))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return strings.Join(got, ",")
	}
	// Its build's own scan listed the packages, so the build is believed, and also when a scan of
	// the image alone did on that cluster.
	if got := runtimes(); got != "node@22.10.0" {
		t.Errorf("the build that made it: %q", got)
	}
	e.exec("UPDATE scans SET build_id = NULL")
	if got := runtimes(); got != "node@22.10.0" {
		t.Errorf("scanned apart from its build: %q", got)
	}
	// Another cluster listed the image's packages, such as a public image it runs. This one now
	// claims to have built it.
	var owner uuid.UUID
	if err := e.app.QueryRow(context.Background(), "INSERT INTO clusters SELECT (jsonb_populate_record(NULL::clusters, to_jsonb(c) || jsonb_build_object('id', gen_random_uuid(), 'name', 'owner'))).* FROM clusters c LIMIT 1 RETURNING id").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE scans SET cluster_id = $1", owner)
	if got := runtimes(); got != "" {
		t.Errorf("another cluster's claim counts: %q", got)
	}
}

// The tests below are for what the security review of PR #16 found, in December 2026.

func TestAnAppsPackageInTheRuntimesLayerIsStillGated(t *testing.T) {
	for _, place := range []string{"workspace/node_modules/evil/package.json",
		"layers/paketo-buildpacks_node-engine/node/lib/node_modules/evil/package.json", "layers/acme_deno-deps/deps/evil/package.json"} {
		e := newEnv(t, withRebase)
		admin, _ := e.signInAdmin()
		s := e.rebuildSetup(admin)
		admin.must(202, "POST", s.appPath+"/builds", nil)
		e.tick()
		p, _ := s.agent.readBuild()
		s.agent.finish(p.BuildId, digestOf("8"), "docker.io/paketo/run@"+digestOf("b"))
		e.waitFor("the build", "SELECT count(*) FROM builds WHERE id = '"+p.BuildId+"' AND status = 'succeeded'")
		s.matched(p.BuildId, s.patchedSBOM(), reportOf(vuln{id: "CVE-EVIL", pkg: "evil", installed: "1.0.0", fixed: "1.0.1", severity: "CRITICAL", class: "lang-pkgs", target: place}))
		e.srv.releaseHeldBuilds(context.Background())
		if s.runs(digestOf("8")) {
			t.Errorf("deployed a critical vulnerability in %s", place)
		}
	}
}

// With app:write alone, a person can change the settings but not deploy.
func TestARebuildIsntSentWithSettingsChangedSince(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.round()
	folder, args := "services/other", map[string]string{"NODE_OPTIONS": "--require /workspace/evil.js"}
	admin.must(204, "PUT", s.appPath+"/repo", repoUpdate{Context: &folder, BuildArgs: &args})
	e.tick()
	if s.rebuilds("status = 'failed' AND message LIKE '%settings changed%'") != 1 {
		t.Fatal("built with settings nobody deployed")
	}
	s.wantTrail("build.rebuild", "build.failed")
	if s.round(); s.rebuilds("true") != 1 {
		t.Error("queued again with the new settings")
	}
}

// Nor with system variables from an edit nobody deployed.
func TestARebuildUsesTheRunningSettings(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	variables := func(b store.Build) string {
		t.Helper()
		env, err := e.srv.q.GetEnvironmentByID(context.Background(), uuid.MustParse(s.envID()))
		if err != nil {
			t.Fatal(err)
		}
		out, err := e.srv.systemBuildArgs(context.Background(), env, b)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		return string(raw)
	}
	before := variables(store.Build{AppID: s.app, Kind: buildKindRebuild})
	_, spec := e.appState(s.app)
	spec.Port = 0 // Without networking, it has no private address
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})
	if variables(store.Build{AppID: s.app, Kind: buildKindRebuild}) != before {
		t.Error("a rebuild gets the pending edit")
	}
	if variables(store.Build{AppID: s.app, Kind: "build"}) == before {
		t.Fatal("this edit changes no variable, so the test shows nothing")
	}
}

func TestOptingOutStopsWhatIsUnderWay(t *testing.T) {
	for name, stop := range map[string]func(*rebuildSetup){
		"the switch": func(s *rebuildSetup) {
			s.admin.must(204, "PUT", s.appPath+"/automatic-rebuild", rebuildSettings{Enabled: false})
		},
		"manual": func(s *rebuildSetup) { s.mode(modeManual) },
	} {
		e := newEnv(t, withRebase)
		admin, _ := e.signInAdmin()
		s := e.rebuildSetup(admin, nodeHole)
		p := s.rebuilt(digestOf("9"), "22.22.1")
		stop(s)
		s.matched(p.BuildId, s.patchedSBOM(), reportOf())
		e.srv.releaseHeldBuilds(context.Background())
		if s.runs(digestOf("9")) {
			t.Errorf("%s: restarted the app afterwards", name)
		}
		if e.count("SELECT count(*) FROM audit_events WHERE action = 'build.gate' AND changes->>'outcome' = 'dropped' AND changes->>'reason' LIKE '%turned off%'") != 1 {
			t.Errorf("%s: not on record", name)
		}
	}
	// Base image updates promise the same.
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.autoSetup(admin)
	s.round()
	e.tick()
	p, _ := s.readRebase()
	s.mode(modeManual)
	s.rebased(p, digestOf("9"), s.patchedSBOM(), reportOf(appHole))
	e.srv.releaseHeldBuilds(context.Background())
	if s.runs(digestOf("9")) {
		t.Error("a base image update restarted an app set to manual")
	}
}

func TestAnotherClustersClaimDoesntOpenTheGate(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, npmHole)
	e.exec("UPDATE findings SET severity = 'critical'")
	e.exec("UPDATE builds SET builder = 'dockerfile'")
	passes := func() bool {
		return e.srv.judgeFindings(context.Background(), e.srv.q, defaultGate(), s.app, "shop", digestOf("e")).passed()
	}
	if passes() {
		t.Fatal("an image from a Dockerfile gets the exception")
	}
	var other uuid.UUID
	if err := e.app.QueryRow(context.Background(), "INSERT INTO clusters SELECT (jsonb_populate_record(NULL::clusters, to_jsonb(c) || jsonb_build_object('id', gen_random_uuid(), 'name', 'hostile'))).* FROM clusters c LIMIT 1 RETURNING id").Scan(&other); err != nil {
		t.Fatal(err)
	}
	e.exec("INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, image_digest, builder) SELECT id, $1, 'abc', 'x', 'succeeded', $2, 'buildpacks' FROM apps", other, digestOf("e"))
	if passes() {
		t.Fatal("another cluster's claim to have built it opened the gate")
	}
}

// Other projects' rebuilds often end without a gain, which says nothing for or against a
// builder. One project's broken apps must not stop them.
func TestOneProjectOnlyStopsItsOwnRebuilds(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	links := func() {
		e.exec(`INSERT INTO repo_links (app_id, git_connection_id, repo, branch, dockerfile_path, build_context, build_args, builder)
			SELECT a.id, l.git_connection_id, l.repo, l.branch, l.dockerfile_path, l.build_context, l.build_args, l.builder FROM apps a, repo_links l
			WHERE a.name LIKE 'copy-%' AND l.app_id = $1 ON CONFLICT DO NOTHING`, s.app)
	}
	s.others(pauseAfter, s.envID())
	e.exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, kind, automatic, outcome, outcome_at, builder_image, finished_at)
		SELECT id, $1, 'abc', 'x', 'succeeded', 'rebuild', true, 'unhealthy', now(), 'paketo/builder@' || $2, now() FROM apps WHERE name LIKE 'copy-%'`, s.ID, digestOf("c"))
	parts := strings.Split(e.createProjectEnv(admin, s.cluster, "Innocent"), "/")
	other := parts[len(parts)-1]
	s.others(1, other)
	links()
	// The other project's app runs this project's image, as a build of its own.
	e.exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, builder, builder_image, base_image, image_digest, runtimes, settings_hash)
		SELECT a.id, b.cluster_id, b.commit_sha, b.image, b.status, b.builder, b.builder_image, b.base_image, b.image_digest, b.runtimes, b.settings_hash FROM apps a, builds b WHERE a.environment_id = $1 AND b.id = $2`, other, s.built)
	s.round()
	s.round()
	if e.count("SELECT count(*) FROM base_images WHERE paused_at IS NOT NULL") != 0 {
		t.Fatal("one project's broken apps paused rebuilds for everyone")
	}
	if n := e.count("SELECT count(*) FROM builds b JOIN apps a ON a.id = b.app_id WHERE b.kind = 'rebuild' AND b.status = 'queued' AND a.environment_id = $1", other); n != 1 {
		t.Errorf("the other project's rebuilds: %d", n)
	}
	if n := s.rebuilds("status = 'queued'"); n != 1 || !s.shown().Paused || s.shown().Automatic {
		t.Errorf("the project's own rebuilds go on: %d queued, %+v", n, s.shown())
	}
	var out struct{ Builder *baseImageStatus }
	admin.must(200, "GET", "/base-image", nil).json(t, &out)
	if out.Builder == nil || out.Builder.StoppedProject != "Shop" || out.Builder.PausedAt != nil {
		t.Errorf("the platform's view: %+v", out.Builder)
	}
	admin.must(204, "POST", "/builder/resume", nil)
	if s.shown().Paused {
		t.Error("resuming didn't")
	}
}

func TestTheAppThatStopsItsProjectSaysSo(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	parts := strings.Split(e.createProjectEnv(admin, s.cluster, "Innocent"), "/")
	s.others(1, parts[len(parts)-1])
	s.others(pauseAfter-1, s.envID())
	s.rebuild(digestOf("9"), "22.22.1", reportOf())
	e.srv.releaseHeldBuilds(context.Background())
	s.healthy()
	e.exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, kind, automatic, outcome, outcome_at, builder_image, finished_at)
		SELECT id, $1, 'abc', 'x', 'succeeded', 'rebuild', true, 'unhealthy', now(), 'paketo/builder@' || $2, now() FROM apps WHERE name LIKE 'copy-%' AND environment_id = $3`, s.ID, digestOf("c"), s.envID())
	e.exec("UPDATE workload_status SET phase = 'degraded', restarts = 4, observed_at = now() WHERE app_id = $1", s.app)
	s.round()
	if e.count("SELECT count(*) FROM audit_events WHERE action = 'app.rebuild.skip' AND changes->>'projectPaused' = 'true'") != 1 {
		t.Error("nothing on record says that the project's rebuilds stopped")
	}
}

func TestAWithdrawnRequestIsOnRecord(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	var id uuid.UUID
	if err := e.app.QueryRow(context.Background(), `WITH b AS (INSERT INTO builds (app_id, cluster_id, commit_sha, image, status, kind, rebased_from, builder, base_image, image_digest)
		SELECT app_id, cluster_id, commit_sha, image, 'succeeded', 'rebase', 'x@' || $1, 'buildpacks', 'paketo/run@' || $2, $3 FROM builds LIMIT 1 RETURNING id, app_id)
		INSERT INTO deploy_requests (environment_id, app_id, build_id, fingerprint, summary, requested_by) SELECT a.environment_id, a.id, b.id, 'rebase:x', 'by a person', (SELECT id FROM users LIMIT 1)
		FROM b JOIN apps a ON a.id = b.app_id RETURNING id`, digestOf("e"), digestOf("7"), digestOf("6")).Scan(&id); err != nil {
		t.Fatal(err)
	}
	s.rebuild(digestOf("9"), "22.22.1", reportOf())
	e.srv.releaseHeldBuilds(context.Background())
	if e.count("SELECT count(*) FROM deploy_requests WHERE id = $1 AND status = 'stale'", id) != 1 {
		t.Fatal("the older request still waits")
	}
	if e.count("SELECT count(*) FROM audit_events WHERE action = 'build.gate' AND changes->>'withdrawnRequests' LIKE '%' || $1 || '%'", id.String()) != 1 {
		t.Error("a person's request was withdrawn without a trace")
	}
}

func TestAFailedScanIsExplainedPlainly(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	admin.must(200, "PUT", s.appPath+"/security-gate", map[string]any{"blockVulnerabilities": false, "minSeverity": "critical", "blockSecrets": false})
	p := s.rebuilt(digestOf("9"), "22.22.1")
	e.exec("INSERT INTO scans (id, kind, subject, build_id, cluster_id, status, message) VALUES (gen_random_uuid(), 'image', $1, $2, $3, 'failed', 'twirp error: dial tcp 10.96.3.4:4954: connect: connection refused')", digestOf("9"), p.BuildId, s.ID)
	e.srv.releaseHeldBuilds(context.Background())
	if v := s.shown(); v.Failed == "" || strings.Contains(v.Failed, "tcp") || s.runs(digestOf("9")) {
		t.Errorf("shown: %+v", v)
	}
}

func TestALateReportLeavesNoRecord(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.round()
	e.tick()
	p, _ := s.agent.readBuild()
	e.exec("UPDATE builds SET dispatched_at = now() - interval '40 minutes' WHERE id = $1", p.BuildId)
	if err := e.srv.expireBuilds(audit.WithActor(context.Background(), audit.System)); err != nil {
		t.Fatal(err)
	}
	cluster, err := e.srv.q.GetCluster(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.srv.recordBuildUpdate(context.Background(), cluster, &agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "succeeded", Digest: digestOf("9")}); err != nil {
		t.Fatal(err)
	}
	if e.count("SELECT count(*) FROM audit_events WHERE target_id = $1 AND action = 'build.succeeded'", p.BuildId) != 0 || s.rebuilds("status = 'failed'") != 1 {
		t.Error("a success that never happened is on record")
	}
}

// Three rebuilds at most try a new builder at once, on all clusters together.
func TestARebuildWithoutAScanGivesUpItsPlaceSoon(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.rebuildSetup(admin, nodeHole)
	s.round()
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finish(p.BuildId, digestOf("9"), "docker.io/paketo/run@"+digestOf("b"))
	e.waitFor("the rebuild", "SELECT count(*) FROM builds WHERE id = '"+p.BuildId+"' AND status = 'succeeded'")
	e.exec("UPDATE build_gates SET updated_at = now() - interval '50 minutes'")
	e.exec("UPDATE builds SET finished_at = now() - interval '50 minutes' WHERE id = $1", p.BuildId)
	e.srv.releaseHeldBuilds(context.Background())
	if trials, err := e.srv.q.BaseImageTrials(context.Background(), digestOf("c")); err != nil || trials.UnderWay != 0 {
		t.Errorf("still under way: %+v, %v", trials, err)
	}
}
