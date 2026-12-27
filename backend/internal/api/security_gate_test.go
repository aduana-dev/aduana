package api

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

// gateSetup is a connected cluster with one image app, not deployed yet. Its gate is the
// default one.
func gateSetup(t *testing.T, e *env, admin *client, image string) (*cluster, *fakeAgent, string) {
	t.Helper()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "api", render.AppSpec{Image: image})
	return c, agent, c.envPath() + "/apps/" + app.ID.String()
}

func (e *env) trivyReports(report string) {
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.77.0"}`), nil
		}
		return []byte(report), nil
	}
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.app.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// scanAs plays the cluster's part in a scan the platform sent: it reports the SBOM and,
// when asked to, the secrets it found. Then the backend matches the SBOM.
func (e *env) scanAs(agent *fakeAgent, secrets []*agentv1.SecretFinding) *agentv1.ScanPayload {
	e.t.Helper()
	e.srv.scanTick(context.Background())
	p, _ := agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(e.t, testSBOM),
		SecretsScanned: p.ScanSecrets, Secrets: secrets})
	e.waitFor("the scan's SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())
	return p
}

const cleanReport = `{"Results":[{"Target":"alpine 3.20","Vulnerabilities":[
  {"VulnerabilityID":"CVE-2024-9143","PkgName":"libcrypto3","InstalledVersion":"3.3.2-r0","Severity":"LOW"}]}]}`

func gateError(t *testing.T, r resp) string {
	t.Helper()
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	r.json(t, &body)
	if r.Status != 409 || body.Error.Code != "security_gate" {
		t.Fatalf("want a 409 from the security gate, got %d: %s", r.Status, r.Body)
	}
	return body.Error.Message
}

func TestTheGateIsOnByDefault(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("0", 64))
	var g securityGateView
	admin.must(200, "GET", appPath+"/security-gate", nil).json(t, &g)
	if !g.BlockVulnerabilities || !g.BlockSecrets || g.MinSeverity != "critical" || !g.IgnoreUnfixed || !g.Available {
		t.Fatalf("defaults: %+v", g)
	}
}

func TestAnUnscannedImageIsScannedBeforeItDeploys(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("1", 64)
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@"+digest)
	e.trivyReports(cleanReport)

	msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if !strings.Contains(msg, "being scanned") {
		t.Fatalf("message: %s", msg)
	}
	// Asking again doesn't queue a second scan.
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if n := e.count("SELECT count(*) FROM scans WHERE subject = $1 AND status = 'queued'", digest); n != 1 {
		t.Fatalf("queued scans: %d", n)
	}
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatalf("deployed before the scan: %d", n)
	}
	p := e.scanAs(agent, nil)
	if !p.ScanSecrets || p.Image != "ghcr.io/acme/api@"+digest {
		t.Fatalf("scan payload: %+v", p)
	}
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	if n := e.count("SELECT count(*) FROM image_secret_scans WHERE digest = $1 AND scanned", digest); n != 1 {
		t.Fatal("the search for secrets wasn't recorded")
	}
}

func TestTheGateRefusesBlockedVulnerabilities(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("2", 64))
	e.trivyReports(testReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, nil)

	msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if !strings.Contains(msg, "1 critical vulnerability") || !strings.Contains(msg, "CVE-2021-23337 in lodash") {
		t.Fatalf("message: %s", msg)
	}
	// The default bar finds only the critical one; medium finds two.
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "medium", "blockSecrets": true})
	msg = gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if !strings.Contains(msg, "2 medium or worse vulnerabilities") {
		t.Fatalf("message: %s", msg)
	}
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": false, "minSeverity": "high", "blockSecrets": true})
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'app.security_gate.set'"); n != 2 {
		t.Fatalf("gate changes audited: %d", n)
	}
}

func TestTheGateRefusesImagesWithSecrets(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("3", 64)
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@"+digest)
	e.trivyReports(cleanReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, []*agentv1.SecretFinding{{RuleId: "aws-access-key-id", Category: "AWS", Severity: "critical", Title: "AWS Access Key ID", File: "/app/.env", Line: 3}})

	msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if !strings.Contains(msg, "1 secret in its files") || !strings.Contains(msg, "aws-access-key-id in /app/.env:3") {
		t.Fatalf("message: %s", msg)
	}
	var loc string
	if err := e.app.QueryRow(context.Background(), "SELECT location FROM findings WHERE subject = $1 AND kind = 'secret'", digest).Scan(&loc); err != nil || loc != "/app/.env:3" {
		t.Fatalf("secret finding: %q %v", loc, err)
	}
	// Matching the SBOM again leaves secrets alone.
	if _, err := e.app.Exec(context.Background(), "UPDATE scans SET status = 'pending'"); err != nil {
		t.Fatal(err)
	}
	e.srv.matchScans(context.Background())
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))

	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "high", "blockSecrets": false})
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})

	// Once deployed, the Security tab counts the secret apart from vulnerabilities.
	if _, err := e.app.Exec(context.Background(), "UPDATE app_revisions SET resolved_image = spec->>'image'"); err != nil {
		t.Fatal(err)
	}
	var sec struct {
		Scan *struct {
			Counts  map[string]int64 `json:"counts"`
			Secrets int64            `json:"secrets"`
		} `json:"scan"`
		Findings []struct{ Kind, RuleID string } `json:"findings"`
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &sec)
	if sec.Scan == nil || sec.Scan.Secrets != 1 || sec.Scan.Counts["critical"] != 0 || sec.Scan.Counts["low"] != 1 || len(sec.Findings) != 2 || sec.Findings[0].Kind != "secret" {
		t.Fatalf("security tab: %+v", sec)
	}
}

func TestTheGateNeedsAnAgentThatLooksForSecrets(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("4", 64))
	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.5.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	if !strings.Contains(msg, "agent at 0.6.1") {
		t.Fatalf("message: %s", msg)
	}
	// 0.6.0 looked for secrets, but its search failed on every image.
	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.6.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	if msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{})); !strings.Contains(msg, "agent at 0.6.1") {
		t.Fatalf("0.6.0 message: %s", msg)
	}
	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.5.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	// Without the secrets check, 0.5.0 can scan for vulnerabilities.
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "high", "blockSecrets": false})
	if msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{})); !strings.Contains(msg, "being scanned") {
		t.Fatalf("message: %s", msg)
	}
}

func TestATaggedImageIsCheckedByItsDigest(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("5", 64)
	var looked []string
	e.srv.imageDigest = func(_ context.Context, image string, _ imagewatch.Auth) (string, error) {
		looked = append(looked, image)
		return digest, nil
	}
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api:1.4.2")
	e.trivyReports(cleanReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	p := e.scanAs(agent, nil)
	if p.Image != "ghcr.io/acme/api@"+digest || len(looked) == 0 || looked[0] != "ghcr.io/acme/api:1.4.2" {
		t.Fatalf("scanned %s after looking up %v", p.Image, looked)
	}
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
}

func TestChangingTheGateNeedsItsPermission(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("8", 64))
	user, userID := e.addUser("dev@test.local")
	e.addTeam(admin, "Devs", []uuid.UUID{c.Project.ID}, userID, "app:read", "environment:manage", "app:deploy")
	off := map[string]any{"blockVulnerabilities": false, "minSeverity": "high", "blockSecrets": false}
	user.must(200, "GET", appPath+"/security-gate", nil)
	if r := user.do("PUT", appPath+"/security-gate", off); r.Status != 403 {
		t.Fatalf("changed the gate without environment:security: %d", r.Status)
	}
	if r := admin.do("PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "severe", "blockSecrets": true}); r.Status != 400 {
		t.Fatalf("accepted a severity that doesn't exist: %d", r.Status)
	}
	ops, opsID := e.addUser("sec@test.local")
	e.addTeam(admin, "Security", []uuid.UUID{c.Project.ID}, opsID, "app:read", "environment:security")
	ops.must(200, "PUT", appPath+"/security-gate", off)
}

func TestARollbackSkipsTheGate(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("6", 64))
	gateOff(admin, appPath)
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "high", "blockSecrets": true})
	// A new image is refused...
	admin.must(204, "PUT", appPath, map[string]any{"spec": render.AppSpec{Image: "ghcr.io/acme/api@sha256:" + strings.Repeat("7", 64)}})
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	// ...but going back to the running one isn't checked.
	admin.must(202, "POST", appPath+"/rollback", map[string]any{"revision": 1})
}

func TestABuildIsHeldUntilItsScanPasses(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	e.trivyReports(cleanReport)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	if !p.ScanSecrets {
		t.Fatal("the build's scan doesn't look for secrets")
	}
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("8", 64))
	e.waitFor("the build to be held", "SELECT count(*) FROM build_gates WHERE status = 'waiting'")
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatalf("deployed before the scan: %d", n)
	}
	// Ticks before the scan arrives change nothing.
	e.srv.scanTick(context.Background())
	if n := e.count("SELECT count(*) FROM build_gates WHERE status = 'waiting'"); n != 1 {
		t.Fatal("the hold ended without a scan")
	}

	s.agent.reportScan(&agentv1.ScanResult{ScanId: p.BuildId, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM), SecretsScanned: true})
	e.waitFor("the build's scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())
	if n := e.count("SELECT count(*) FROM build_gates WHERE status = 'passed'"); n != 1 {
		t.Fatal("the build wasn't released")
	}
	if n := e.count("SELECT count(*) FROM deployments"); n != 1 {
		t.Fatalf("deployments after the scan: %d", n)
	}
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'build.gate' AND changes->>'outcome' = 'passed'"); n != 1 {
		t.Fatalf("release audited: %d", n)
	}
}

func TestABuildTheGateBlocksNeverDeploys(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	e.trivyReports(testReport)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("9", 64))
	e.waitFor("the build to be held", "SELECT count(*) FROM build_gates WHERE status = 'waiting'")
	s.agent.reportScan(&agentv1.ScanResult{ScanId: p.BuildId, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM), SecretsScanned: true})
	e.waitFor("the build's scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())

	var view struct {
		Builds []struct {
			Gate *struct{ Status, Message string } `json:"gate"`
		} `json:"builds"`
	}
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	if g := view.Builds[0].Gate; g == nil || g.Status != "blocked" || !strings.Contains(g.Message, "CVE-2021-23337") {
		t.Fatalf("gate: %+v", g)
	}
	if n := e.count("SELECT count(*) FROM deployments"); n != 0 {
		t.Fatalf("a blocked build deployed: %d", n)
	}
}

func TestAHeldBuildGivesUpEventually(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("a", 64))
	e.waitFor("the build to be held", "SELECT count(*) FROM build_gates WHERE status = 'waiting'")
	if _, err := e.owner.Exec(context.Background(), "UPDATE build_gates SET updated_at = now() - interval '3 hours'"); err != nil {
		t.Fatal(err)
	}
	e.srv.releaseHeldBuilds(context.Background())
	if n := e.count("SELECT count(*) FROM build_gates WHERE status = 'blocked' AND message LIKE '%gave up%'"); n != 1 {
		t.Fatal("the hold never ended")
	}
}

func TestPinnedImagesSplit(t *testing.T) {
	for in, want := range map[string][2]string{
		"ghcr.io/a/b@sha256:abc":     {"ghcr.io/a/b", "sha256:abc"},
		"ghcr.io/a/b:1.2@sha256:abc": {"ghcr.io/a/b", "sha256:abc"},
		"reg:5000/a/b@sha256:abc":    {"reg:5000/a/b", "sha256:abc"},
		"reg:5000/a/b:t@sha256:abc":  {"reg:5000/a/b", "sha256:abc"},
	} {
		repo, digest, ok := pinnedImage(in)
		if !ok || repo != want[0] || digest != want[1] {
			t.Errorf("%s: %s %s %v", in, repo, digest, ok)
		}
	}
	if _, _, ok := pinnedImage("nginx:alpine"); ok {
		t.Error("a tag counted as pinned")
	}
}

func TestARepoAppsFirstDeployCanBeRequested(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	admin.must(204, "PUT", s.envPath()+"/approval", map[string]any{"requireApproval": true, "allowSelfApproval": true})
	var res deployResult
	admin.must(202, "POST", s.appPath+"/deploy", map[string]any{}).json(t, &res)
	if res.Status != "requested" {
		t.Fatalf("status: %s", res.Status)
	}
}

// A deploy held for a scan names the app, and the app's gate check follows the scan, so the
// app's drawer can show it instead of a failed deploy.
func TestAHeldDeployNamesItsAppAndTheGateCheckFollowsTheScan(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("9", 64))
	e.trivyReports(cleanReport)

	r := admin.do("POST", appPath+"/deploy", map[string]any{})
	var body struct {
		Error struct{ Code, Reason, AppID string } `json:"error"`
	}
	r.json(t, &body)
	if r.Status != 409 || body.Error.Code != "security_gate" || body.Error.Reason != "scanning" || !strings.HasSuffix(appPath, "/"+body.Error.AppID) {
		t.Fatalf("held deploy: %d %s", r.Status, r.Body)
	}
	var check struct{ State, Message, Scan string }
	admin.must(200, "GET", appPath+"/security/gate", nil).json(t, &check)
	if check.State != "waiting" || check.Scan != "queued" || !strings.Contains(check.Message, "being scanned") {
		t.Fatalf("while scanning: %+v", check)
	}
	e.scanAs(agent, nil)
	admin.must(200, "GET", appPath+"/security/gate", nil).json(t, &check)
	if check.State != "passed" {
		t.Fatalf("after the scan: %+v", check)
	}
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	admin.must(200, "GET", appPath+"/security/gate", nil).json(t, &check)
	if check.State != "unchanged" {
		t.Fatalf("once deployed: %+v", check)
	}
}

func TestARefusedDeployNamesItsApp(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("8", 64))
	e.trivyReports(testReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, nil)
	r := admin.do("POST", appPath+"/deploy", map[string]any{})
	var body struct {
		Error struct{ Code, Reason, AppID, Message string } `json:"error"`
	}
	r.json(t, &body)
	if r.Status != 409 || body.Error.Reason != "blocked" || !strings.HasSuffix(appPath, "/"+body.Error.AppID) {
		t.Fatalf("refused deploy: %d %s", r.Status, r.Body)
	}
	var check struct{ State, Message string }
	admin.must(200, "GET", appPath+"/security/gate", nil).json(t, &check)
	if check.State != "blocked" || check.Message != body.Error.Message {
		t.Fatalf("gate check: %+v", check)
	}
	// The Security tab lists what the gate found in the image that would ship.
	var sec struct {
		Scan *scanSummary
		Next *struct {
			Scan     scanSummary
			Findings []struct{ RuleID string }
		}
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &sec)
	if sec.Scan != nil || sec.Next == nil || sec.Next.Scan.Counts["critical"] != 1 || len(sec.Next.Findings) == 0 {
		t.Fatalf("security: %+v", sec)
	}
}

// Until someone deploys, nothing scans the image. The gate check must not claim a scan is
// under way, or the canvas would hide Deploy and nobody could start one.
func TestTheGateCheckNamesAScanOnlyOnceOneIsQueued(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("7", 64))
	var before, after struct{ State, Scan string }
	admin.must(200, "GET", appPath+"/security/gate", nil).json(t, &before)
	if before.State != "waiting" || before.Scan != "" {
		t.Fatalf("before a deploy: %+v", before)
	}
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	admin.must(200, "GET", appPath+"/security/gate", nil).json(t, &after)
	if after.State != "waiting" || after.Scan != "queued" {
		t.Fatalf("after a deploy: %+v", after)
	}
}

func TestDeployingAnEnvironmentQueuesEveryNewImageAtOnce(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, _ := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("5", 64))
	e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web@sha256:" + strings.Repeat("6", 64)})
	gateError(t, admin.do("POST", c.envPath()+"/deploy", map[string]any{}))
	if n := e.count("SELECT count(*) FROM scans WHERE status = 'queued'"); n != 2 {
		t.Fatalf("queued scans: %d, want one per new image", n)
	}
}

// Builds can be reproducible: building again after a scan failed makes the same image, by
// digest. The old failure says nothing about the new build's own scan, which is on its way.
func TestBuildingAgainWaitsForItsOwnScan(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	e.trivyReports(cleanReport)
	s.deploy(admin)
	e.tick()
	digest := "sha256:" + strings.Repeat("8", 64)
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, digest)
	s.agent.reportScan(&agentv1.ScanResult{ScanId: p.BuildId, Kind: "image", Phase: "failed", Message: "The scan ended without a result."})
	e.waitFor("the failed scan", "SELECT count(*) FROM scans WHERE status = 'failed'")
	e.srv.scanTick(context.Background())
	if n := e.count("SELECT count(*) FROM build_gates WHERE status = 'blocked'"); n != 1 {
		t.Fatal("an image nobody could scan was let through")
	}

	admin.must(202, "POST", s.appPath+"/builds/"+p.BuildId+"/restart", nil)
	e.tick()
	again, _ := s.agent.readBuild()
	s.agent.finishBuild(again.BuildId, digest)
	e.waitFor("the second build to be held", "SELECT count(*) FROM build_gates WHERE status = 'waiting'")
	s.agent.reportScan(&agentv1.ScanResult{ScanId: again.BuildId, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM), SecretsScanned: true})
	e.waitFor("the second scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())
	if n := e.count("SELECT count(*) FROM deployments"); n != 1 {
		t.Fatalf("deployments: %d", n)
	}
}
