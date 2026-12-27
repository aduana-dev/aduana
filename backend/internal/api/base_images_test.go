package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/config"
	"aduana/backend/internal/imagewatch"
	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

func digestOf(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// sbomOf is an Ubuntu image's package list.
func sbomOf(os string, packages map[string]string) string {
	comps := []string{fmt.Sprintf(`{"type":"operating-system","name":"ubuntu","version":%q}`, os)}
	for name, version := range packages {
		comps = append(comps, fmt.Sprintf(`{"type":"library","name":%q,"version":%q,"purl":"pkg:deb/ubuntu/%s@%s?arch=arm64&distro=ubuntu-24.04"}`, name, version, name, version))
	}
	return `{"bomFormat":"CycloneDX","components":[` + strings.Join(comps, ",") + `]}`
}

type vuln struct{ id, pkg, installed, fixed, severity, class, target, kind string }

func reportOf(vulns ...vuln) string {
	var results []string
	for _, v := range vulns {
		if v.class == "" {
			v.class, v.target = "os-pkgs", "ubuntu 24.04"
		}
		results = append(results, fmt.Sprintf(`{"Target":%q,"Class":%q,"Type":%q,"Vulnerabilities":[{"VulnerabilityID":%q,"PkgName":%q,"InstalledVersion":%q,"FixedVersion":%q,"Severity":%q}]}`,
			v.target, v.class, v.kind, v.id, v.pkg, v.installed, v.fixed, v.severity))
	}
	return `{"Results":[` + strings.Join(results, ",") + `]}`
}

const oldSSL, newSSL = "3.0.13-0ubuntu3.7", "3.0.13-0ubuntu3.18"

var (
	sslHole = vuln{id: "CVE-SSL", pkg: "libssl3t64", installed: oldSSL, fixed: newSSL, severity: "CRITICAL"}
	appHole = vuln{id: "CVE-APP", pkg: "lodash", installed: "4.17.15", fixed: "4.17.21", severity: "CRITICAL", class: "lang-pkgs", target: "workspace/node_modules/lodash/package.json"}
)

// baseSetup is an app that buildpacks built on base image b, which runs, while the registry
// has moved on to base image f. Its image holds an old OpenSSL and an old lodash.
type baseSetup struct {
	*buildSetup
	e     *env
	admin *client
	built string // The build's ID
}

func withRebase(c *config.Config) {
	withScanning(c)
	withBuildpacks(c)
	c.Buildpacks.Rebaser = "paketo/lifecycle:1"
}

func (e *env) baseSetup(admin *client) *baseSetup {
	e.t.Helper()
	s := &baseSetup{buildSetup: e.buildpackApp(admin, minRebaseAgent, builderOptions{}), e: e, admin: admin}
	e.srv.imagePlatforms = func(context.Context, string, imagewatch.Auth) (imagewatch.Platforms, error) {
		return imagewatch.Platforms{Digest: digestOf("f"), Images: map[string]string{"amd64": digestOf("1"), "arm64": digestOf("2")}}, nil
	}
	admin.must(200, "PUT", s.appPath+"/security-gate", map[string]any{"blockVulnerabilities": false, "minSeverity": "critical", "blockSecrets": false})
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.built = p.BuildId
	s.agent.finish(p.BuildId, digestOf("e"), "docker.io/paketo/run@"+digestOf("b"))
	e.waitFor("the build", "SELECT count(*) FROM deployments")
	s.matched(p.BuildId, sbomOf("24.04", map[string]string{"libssl3t64": oldSSL, "bash": "5.2"}), reportOf(sslHole, appHole))
	admin.must(200, "PUT", s.appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "critical", "blockSecrets": true, "ignoreUnfixed": true})
	return s
}

func (a *fakeAgent) finish(id, digest, base string) {
	a.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{BuildId: id, Phase: "succeeded", Digest: digest, BaseImage: base}}})
}

// matched reports a scan's package list and has it matched.
func (s *baseSetup) matched(scanID, sbom, report string) {
	s.e.t.Helper()
	s.e.trivyReports(report)
	s.agent.reportScan(&agentv1.ScanResult{ScanId: scanID, Kind: "image", Phase: "succeeded", Report: gzipped(s.e.t, sbom), SecretsScanned: true})
	s.e.waitFor("the scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	s.e.srv.scanTick(context.Background())
}

// newBase has the platform notice the new base image, and the cluster scan it.
func (s *baseSetup) newBase(sbom, report string) {
	s.e.t.Helper()
	if err := s.e.srv.checkBaseImage(context.Background()); err != nil {
		s.e.t.Fatal(err)
	}
	s.e.srv.scanTick(context.Background())
	p, _ := s.agent.readScan()
	if want := "paketo/run@" + digestOf("1"); p.Image != want {
		s.e.t.Fatalf("scanned %s, want %s", p.Image, want)
	}
	s.matched(p.ScanId, sbom, report)
}

func (s *baseSetup) patched() {
	s.newBase(sbomOf("24.04", map[string]string{"libssl3t64": newSSL, "bash": "5.2"}), reportOf())
}

func (s *baseSetup) view() *baseUpdateView {
	s.e.t.Helper()
	var out struct {
		BaseImage *baseUpdateView `json:"baseImage"`
	}
	s.admin.must(200, "GET", s.appPath+"/base-update", nil).json(s.e.t, &out)
	return out.BaseImage
}

// update asks for the update and returns what reached the agent.
func (s *baseSetup) update() (*agentv1.RebasePayload, map[string][]byte) {
	s.e.t.Helper()
	s.admin.must(202, "POST", s.appPath+"/base-update", nil)
	s.e.tick()
	return s.readRebase()
}

func (s *baseSetup) readRebase() (*agentv1.RebasePayload, map[string][]byte) {
	s.e.t.Helper()
	for range 20 {
		m := s.agent.mustRead().GetStartRebase()
		if m == nil {
			continue
		}
		p := &agentv1.RebasePayload{}
		if err := proto.Unmarshal(m.Payload, p); err != nil {
			s.e.t.Fatal(err)
		}
		return p, s.agent.open(m.Secrets)
	}
	s.e.t.Fatal("no rebase arrived")
	return nil, nil
}

// rebased reports the update done and its image scanned.
func (s *baseSetup) rebased(p *agentv1.RebasePayload, digest, sbom, report string) {
	s.e.t.Helper()
	s.agent.finish(p.BuildId, digest, p.BaseImage)
	s.e.waitFor("the update", "SELECT count(*) FROM builds WHERE kind = 'rebase' AND status = 'succeeded'")
	s.e.srv.scanTick(context.Background())
	sc, _ := s.agent.readScan()
	if !strings.HasSuffix(sc.Image, "@"+digest) {
		s.e.t.Fatalf("scanned %s", sc.Image)
	}
	s.matched(sc.ScanId, sbom, report)
}

func (s *baseSetup) patchedSBOM() string {
	return sbomOf("24.04", map[string]string{"libssl3t64": newSSL, "bash": "5.2"})
}

func conflictMessage(t *testing.T, r resp) string {
	t.Helper()
	if r.Status != 409 {
		t.Fatalf("got %d: %s", r.Status, r.Body)
	}
	return string(r.Body)
}

func TestABaseImageUpdateIsOfferedWithWhatItFixes(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	if v := s.view(); v != nil {
		t.Fatalf("offered before any base image is known: %+v", v)
	}
	if err := e.srv.checkBaseImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if v := s.view(); v == nil || v.Status != baseChecking {
		t.Fatalf("while the base image is scanned: %+v", v)
	}
	if msg := conflictMessage(t, admin.do("POST", s.appPath+"/base-update", nil)); !strings.Contains(msg, "still being checked") {
		t.Errorf("message: %s", msg)
	}
	s.patched()
	v := s.view()
	if v == nil || v.Status != baseAvailable || !v.Compared || v.Fixes != 1 || v.Counts["critical"] != 1 || v.Update != nil {
		t.Fatalf("view: %+v", v)
	}

	var found struct {
		Findings []findingView `json:"findings"`
	}
	admin.must(200, "GET", s.appPath+"/security", nil).json(t, &found)
	fixedBy := map[string]string{}
	for _, f := range found.Findings {
		fixedBy[f.RuleID] = f.FixedBy
	}
	if fixedBy["CVE-SSL"] != fixedByBaseUpdate || fixedBy["CVE-APP"] != fixedByApp {
		t.Errorf("what fixes what: %v", fixedBy)
	}

	// The registry is asked once an hour, not on every tick.
	asked := 0
	e.srv.imagePlatforms = func(context.Context, string, imagewatch.Auth) (imagewatch.Platforms, error) {
		asked++
		return imagewatch.Platforms{}, errors.New("no route")
	}
	check := func() { _ = e.srv.checkBaseImage(context.Background()) }
	check()
	if asked != 0 {
		t.Error("asked again within the hour")
	}
	if _, err := e.app.Exec(context.Background(), "UPDATE base_images SET checked_at = now() - interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	check()
	check()
	if asked != 1 || s.view().Status != baseAvailable {
		t.Errorf("a registry that can't be reached: asked %d times, %+v", asked, s.view())
	}
}

// A vulnerability published after the base image was matched shows for the app first. The
// update doesn't fix it when the new base image has the same package.
func TestAnUpdateOnlyFixesPackagesItChanges(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.newBase(sbomOf("24.04", map[string]string{"libssl3t64": oldSSL, "bash": "5.2"}), reportOf())
	if v := s.view(); v.Status != baseAvailable || v.Fixes != 0 || v.Adds != 0 {
		t.Fatalf("view: %+v", v)
	}
	// Newer packages can have vulnerabilities of their own, which the app should hear about.
	s.e.trivyReports(reportOf(vuln{id: "CVE-ZLIB", pkg: "zlib1g", installed: "2", severity: "LOW"}))
	if _, err := e.app.Exec(context.Background(), "UPDATE scans SET status = 'pending' WHERE subject = $1", digestOf("1")); err != nil {
		t.Fatal(err)
	}
	e.srv.matchScans(context.Background())
	if v := s.view(); v.Adds != 1 {
		t.Errorf("view: %+v", v)
	}
}

func TestUpdatingABaseImageKeepsPendingEditsPending(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	admin.must(204, "PUT", s.appPath+"/secrets/TOKEN", map[string]any{"value": "one"})
	admin.must(202, "POST", s.appPath+"/deploy", map[string]any{})
	// Two edits nobody deployed: a variable, and a new value for a secret.
	_, spec := e.appState(s.app)
	spec.Variables = map[string]string{"MODE": "unfinished"}
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})
	admin.must(204, "PUT", s.appPath+"/secrets/TOKEN", map[string]any{"value": "two"})

	p, secrets := s.update()
	if p.FromImage != "reg.test:5000/shop/shop@"+digestOf("e") || p.BaseImage != "paketo/run@"+digestOf("f") || !p.InsecureRegistry || !p.BaseChecked {
		t.Fatalf("payload: %+v", p)
	}
	if !strings.HasPrefix(p.Image, "reg.test:5000/shop/shop:") || !strings.Contains(p.Image, "-r"+strings.Repeat("f", 12)) || !strings.HasPrefix(p.ToolImage, "paketo/lifecycle@sha256:") {
		t.Errorf("images: %s, %s", p.Image, p.ToolImage)
	}
	if !strings.Contains(string(secrets["registry_config"]), "reg.test:5000") || secrets["git_token"] != nil {
		t.Errorf("sealed: %v", sealed(secrets))
	}
	if v := s.view(); v.Update == nil || v.Update.State != "updating" {
		t.Errorf("view while it runs: %+v", v)
	}
	if msg := conflictMessage(t, admin.do("POST", s.appPath+"/base-update", nil)); !strings.Contains(msg, "already being updated") {
		t.Errorf("message: %s", msg)
	}

	before := e.count("SELECT count(*) FROM deployments")
	s.agent.finish(p.BuildId, digestOf("9"), p.BaseImage)
	e.waitFor("the update to be held for its scan", "SELECT count(*) FROM build_gates WHERE status = 'waiting'")
	if v := s.view(); v.Update == nil || v.Update.State != "scanning" || e.count("SELECT count(*) FROM deployments") != before {
		t.Fatalf("view while it's scanned: %+v", v)
	}
	e.srv.scanTick(context.Background())
	sc, _ := s.agent.readScan()
	s.matched(sc.ScanId, s.patchedSBOM(), reportOf(appHole))

	// The library's vulnerability is as bad as before, which is no reason to keep the worse
	// image running.
	var gate string
	if err := e.app.QueryRow(context.Background(), "SELECT message FROM build_gates WHERE status = 'passed' AND build_id = $1", p.BuildId).Scan(&gate); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gate, "CVE-APP in lodash") {
		t.Errorf("the gate doesn't say what remains: %q", gate)
	}
	var running, latest []byte
	var pins, latestPins string
	if err := e.app.QueryRow(context.Background(), `SELECT d.spec, l.spec, d.secrets, l.secrets FROM apps a
		JOIN app_revisions d ON d.app_id = a.id AND d.number = a.deployed_revision
		JOIN app_revisions l ON l.app_id = a.id AND l.number = a.latest_revision AND l.number > d.number WHERE a.id = $1`, s.app).Scan(&running, &latest, &pins, &latestPins); err != nil {
		t.Fatalf("the edits aren't pending anymore: %v", err)
	}
	var runs, edits render.AppSpec
	if err := errors.Join(json.Unmarshal(running, &runs), json.Unmarshal(latest, &edits)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(runs.Image, digestOf("9")) || runs.ImageBuilder != "buildpacks" || len(runs.Variables) != 0 || !strings.Contains(pins, `"version": 1`) {
		t.Errorf("deployed: %+v with %s", runs, pins)
	}
	if edits.Image != runs.Image || edits.Variables["MODE"] != "unfinished" || !strings.Contains(latestPins, `"version": 2`) {
		t.Errorf("pending: %+v with %s", edits, latestPins)
	}
	if v := s.view(); v.Status != baseCurrent || v.Update != nil {
		t.Errorf("view once done: %+v", v)
	}
	var changes struct {
		Apps []appChanges `json:"apps"`
	}
	admin.must(200, "GET", s.envPath()+"/changes", nil).json(t, &changes)
	if len(changes.Apps) != 1 || len(changes.Apps[0].Items) != 2 {
		t.Errorf("pending changes: %+v", changes.Apps)
	}
	var history struct {
		Deployments []struct {
			BaseUpdate bool   `json:"baseUpdate"`
			CommitSha  string `json:"commitSha"`
			Message    string `json:"message"`
		} `json:"deployments"`
	}
	admin.must(200, "GET", s.appPath+"/deployments", nil).json(t, &history)
	if d := history.Deployments; !d[0].BaseUpdate || d[0].CommitSha == "" || d[0].Message != "Base image update" || d[1].BaseUpdate {
		t.Errorf("deployments: %+v", d)
	}
	if !hasEvent(admin.audit(""), "build.rebase", "success") {
		t.Error("the update isn't in the audit log")
	}
}

// Findings a rebase brings in still count.
func TestTheGateStopsAnUpdateThatMakesThingsWorse(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	p, _ := s.update()
	s.rebased(p, digestOf("9"), s.patchedSBOM(), reportOf(appHole, vuln{id: "CVE-NEW", pkg: "libssl3t64", installed: newSSL, fixed: "4", severity: "CRITICAL"}))
	if n := e.count("SELECT count(*) FROM build_gates WHERE status = 'blocked' AND message LIKE '%CVE-NEW%' AND message NOT LIKE '%CVE-APP%'"); n != 1 {
		t.Fatal("the gate let a new critical vulnerability through, or blamed an old one")
	}
	if v := s.view(); v.Status != baseAvailable || !strings.Contains(v.Failed, "CVE-NEW") {
		t.Errorf("the panel doesn't say why: %+v", v)
	}
	// The exception is only for the image made from the one that runs.
	if n := e.count("SELECT count(*) FROM deployments WHERE message = 'Base image update'"); n != 0 {
		t.Error("deployed anyway")
	}
}

func TestNewCodeWinsOverAnUpdate(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	p, _ := s.update()
	// A commit is built and deployed while the update runs.
	gateOff(admin, s.appPath)
	s.git.push("ffffffffffffffffffffffffffffffffffffffff")
	if _, err := e.app.Exec(context.Background(), "UPDATE repo_links SET last_polled_at = NULL"); err != nil {
		t.Fatal(err)
	}
	e.tick()
	b, _ := s.agent.readBuild()
	s.agent.finish(b.BuildId, digestOf("8"), "docker.io/paketo/run@"+digestOf("2"))
	e.waitFor("the new code", "SELECT count(*) FROM builds WHERE kind = 'build' AND image_digest LIKE 'sha256:888%'")
	s.agent.finish(p.BuildId, digestOf("9"), p.BaseImage)
	e.waitFor("the update to be dropped", "SELECT count(*) FROM build_gates WHERE status = 'dropped'")
	if _, spec := e.appState(s.app); !strings.HasSuffix(spec.Image, digestOf("8")) {
		t.Fatalf("runs %s", spec.Image)
	}
	if n := e.count("SELECT count(*) FROM deploy_runs WHERE status = 'superseded' AND build_id = $1", p.BuildId); n != 1 {
		t.Error("the update's run is still open")
	}
	// The new build already sits on a platform of the current base image.
	if v := s.view(); v == nil || v.Status != baseCurrent {
		t.Errorf("view: %+v", v)
	}
}

func TestAnUpdateWaitsForApprovalOnItsOwn(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	p, _ := s.update()
	s.rebased(p, digestOf("9"), s.patchedSBOM(), reportOf(appHole))
	if v := s.view(); v.Update == nil || v.Update.State != "approval" {
		t.Fatalf("view: %+v", v)
	}
	// Settings saved meanwhile don't get in its way, and don't ship with it.
	_, spec := e.appState(s.app)
	spec.Variables = map[string]string{"MODE": "unfinished"}
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": spec})
	var requests struct {
		Requests []struct{ ID, Summary string } `json:"requests"`
	}
	admin.must(200, "GET", s.envPath()+"/requests", nil).json(t, &requests)
	if len(requests.Requests) != 1 || requests.Requests[0].Summary != "Update the base image of shop" {
		t.Fatalf("requests: %+v", requests)
	}
	admin.must(202, "POST", s.envPath()+"/requests/"+requests.Requests[0].ID+"/approve", nil)
	if n := e.count(`SELECT count(*) FROM apps a JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
		WHERE a.id = $1 AND a.latest_revision > a.deployed_revision AND r.spec->>'image' LIKE '%' || $2 AND NOT coalesce(r.spec->'variables', '{}') ? 'MODE'`, s.app, digestOf("9")); n != 1 {
		t.Fatal("the update didn't deploy by itself")
	}
	if n := e.count("SELECT count(*) FROM deploy_runs WHERE build_id = $1 AND deployment_id IS NOT NULL", p.BuildId); n != 1 {
		t.Error("the deployment isn't part of the update's run")
	}
}

func TestAnApprovalGoesStaleWhenOtherCodeDeployed(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	admin.must(204, "PUT", s.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	p, _ := s.update()
	s.rebased(p, digestOf("9"), s.patchedSBOM(), reportOf())
	if _, err := e.app.Exec(context.Background(), `UPDATE app_revisions SET spec = spec || '{"image":"reg.test:5000/shop/shop@`+digestOf("8")+`"}', resolved_image = NULL`); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := e.app.QueryRow(context.Background(), "SELECT id::text FROM deploy_requests WHERE status = 'pending'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	conflictMessage(t, admin.do("POST", s.envPath()+"/requests/"+id+"/approve", nil))
	if n := e.count("SELECT count(*) FROM deployments WHERE message = 'Base image update'"); n != 0 {
		t.Fatal("an update of an image that no longer runs was deployed")
	}
}

func TestAnotherOSVersionNeedsARebuild(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.newBase(sbomOf("26.04", map[string]string{"libssl3t64": "4"}), reportOf())
	v := s.view()
	if v.Status != baseRebuild || v.RebuildID == nil || v.RebuildID.String() != s.built {
		t.Fatalf("view: %+v", v)
	}
	if msg := conflictMessage(t, admin.do("POST", s.appPath+"/base-update", nil)); !strings.Contains(msg, "built again") {
		t.Errorf("message: %s", msg)
	}
}

func TestAnUpdateThatFailsSaysWhyAndCanBeTriedAgain(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	p, _ := s.update()
	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "failed", Message: "The base image couldn't be updated."}}})
	e.waitFor("the failure", "SELECT count(*) FROM builds WHERE kind = 'rebase' AND status = 'failed'")
	if v := s.view(); v.Status != baseAvailable || v.Failed == "" || v.Update != nil {
		t.Fatalf("view: %+v", v)
	}
	admin.must(202, "POST", s.appPath+"/builds/"+p.BuildId+"/restart", nil)
	if n := e.count("SELECT count(*) FROM builds WHERE kind = 'rebase' AND status = 'queued'"); n != 1 {
		t.Fatal("trying again didn't start another update")
	}
}

func TestUpdatingABaseImageNeedsARecentAgentAndTheDeployPermission(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	if _, err := e.app.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.17.0'"); err != nil {
		t.Fatal(err)
	}
	if msg := conflictMessage(t, admin.do("POST", s.appPath+"/base-update", nil)); !strings.Contains(msg, minRebaseAgent) {
		t.Errorf("message: %s", msg)
	}
	if n := e.count("SELECT count(*) FROM builds WHERE kind = 'rebase'"); n != 0 {
		t.Error("queued for an agent that would ignore it")
	}
	for _, r := range e.srv.Routes() {
		if strings.HasSuffix(r.Path, "/base-update") && r.Method == "POST" && r.Perm != "app:deploy" {
			t.Errorf("updating needs %s", r.Perm)
		}
	}
}

func TestTheBuilderNamesTheBaseImage(t *testing.T) {
	e := newEnv(t, withRebase, func(c *config.Config) { c.Buildpacks.BaseImage = "" })
	e.srv.imageLabels = func(_ context.Context, image string, _ imagewatch.Auth) (map[string]string, error) {
		if image != "paketo/builder:latest" {
			return nil, errors.New("asked for " + image)
		}
		return map[string]string{"io.buildpacks.builder.metadata": `{"images":[{"image":"docker.io/paketo/run:latest"}],"stack":{"runImage":{"image":"old"}}}`}, nil
	}
	if got, err := e.srv.builderBaseImage(context.Background()); err != nil || got != "docker.io/paketo/run:latest" {
		t.Fatalf("base image: %s, %v", got, err)
	}
}

func TestUpdatingABaseImageOverMCP(t *testing.T) {
	e := newEnv(t, withRebase, func(c *config.Config) {
		c.PublicURL, c.MCP = "http://localhost", config.MCP{Enabled: true, ConnectionDays: 7}
	})
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	m := e.mcpSession(admin.mcpConnect("write").access)
	app := map[string]any{"project": "Shop", "environment": "staging", "app": "shop"}
	var got struct {
		BaseImage string `json:"baseImage"`
	}
	callTool(t, m, "get_app", app, false, &got)
	if !strings.Contains(got.BaseImage, "fixes 1 known") {
		t.Errorf("get_app: %q", got.BaseImage)
	}
	plan := planOf(t, m, "update_base_image", app)
	if plan.Status != "needs_confirmation" || e.count("SELECT count(*) FROM builds WHERE kind = 'rebase'") != 0 {
		t.Fatalf("the first call did something: %+v", plan)
	}
	app["confirmation"] = plan.Confirmation
	if done := planOf(t, m, "update_base_image", app); done.Status != "deploying" {
		t.Fatalf("update: %+v", done)
	}
	if n := e.count("SELECT count(*) FROM builds WHERE kind = 'rebase' AND status = 'queued'"); n != 1 {
		t.Fatalf("updates queued: %d", n)
	}
}

// Found by the security review of 2026-12. A cluster says itself which digest its build made,
// so a hostile one could name another cluster's image and "scan" it as holding nothing.
func TestAClusterCannotReplaceAnothersPackageList(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	var owner uuid.UUID // Another cluster, which scanned the image first
	if err := e.app.QueryRow(context.Background(), "INSERT INTO clusters SELECT (jsonb_populate_record(NULL::clusters, to_jsonb(c) || jsonb_build_object('id', gen_random_uuid(), 'name', 'owner'))).* FROM clusters c LIMIT 1 RETURNING id").Scan(&owner); err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE scans SET cluster_id = $1", owner)
	admin.must(202, "POST", s.appPath+"/builds", nil)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finish(p.BuildId, digestOf("e"), "docker.io/paketo/run@"+digestOf("b"))
	e.waitFor("the forged build", "SELECT count(*) - 1 FROM builds WHERE status = 'succeeded'")
	s.agent.reportScan(&agentv1.ScanResult{ScanId: p.BuildId, Kind: "image", Phase: "succeeded", Report: gzipped(t, sbomOf("26.04", nil)), SecretsScanned: true})
	e.waitFor("the forged scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	if n := e.count("SELECT count(*) FROM sboms WHERE digest = $1 AND scan_id IN (SELECT id FROM scans WHERE cluster_id = $2)", digestOf("e"), owner); n != 1 {
		t.Fatal("the other cluster's package list was replaced")
	}
}

// Found by the security review of 2026-12.
func TestARebaseKeepsTheBaseImageThePlatformChose(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	p, _ := s.update()
	s.agent.finish(p.BuildId, digestOf("9"), "docker.io/paketo/run@"+digestOf("b"))
	e.waitFor("the update", "SELECT count(*) FROM builds WHERE kind = 'rebase' AND status = 'succeeded'")
	if n := e.count("SELECT count(*) FROM builds WHERE id = $1 AND base_image = $2", p.BuildId, p.BaseImage); n != 1 {
		t.Fatal("a cluster can say an app is still on the old base image, and have it updated again and again")
	}
}

// Found by the security review of 2026-12. An app that runs another project's image, by
// digest, would have aduana push a new tag beside it and show that project's commit.
func TestAnotherProjectsImageIsntUpdated(t *testing.T) {
	e := newEnv(t, withRebase)
	admin, _ := e.signInAdmin()
	s := e.baseSetup(admin)
	s.patched()
	path := e.createProjectEnv(admin, s.cluster, "Other")
	parts := strings.Split(path, "/")
	id := uuid.New()
	e.exec("INSERT INTO apps (id, environment_id, name, latest_revision) VALUES ($1, $2, 'copycat', 1)", id, parts[len(parts)-1])
	e.exec("INSERT INTO app_revisions (app_id, number, spec, secrets) SELECT $1, 1, r.spec, '[]' FROM app_revisions r JOIN apps a ON a.id = r.app_id AND r.number = a.deployed_revision WHERE a.id = $2", id, s.app)
	e.exec("UPDATE apps SET deployed_revision = 1 WHERE id = $1", id)
	if msg := conflictMessage(t, admin.do("POST", path+"/apps/"+id.String()+"/base-update", nil)); !strings.Contains(msg, "no base image") {
		t.Errorf("message: %s", msg)
	}
	// A copy in the same project still is.
	if s.view().Status != baseAvailable {
		t.Error("the app that built the image lost its update")
	}
}
