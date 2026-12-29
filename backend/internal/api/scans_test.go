package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/nacl/box"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/config"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

func withScanning(c *config.Config) {
	c.Scan = config.Scan{Enabled: true, TrivyImage: "aquasec/trivy:test", TrivyPath: "trivy", ServerURL: "http://trivy:4954",
		StorageRequest: "2Gi", StorageLimit: "10Gi", Concurrency: 3}
}

// gateOff turns an app's security gate off, for tests about what happens after
// a deploy.
func gateOff(admin *client, appPath string) {
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": false, "minSeverity": "high", "blockSecrets": false})
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const testSBOM = `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"name":"lodash"},{"name":"libcrypto3"}]}`

const testReport = `{"Results":[{"Target":"Node.js","Vulnerabilities":[
  {"VulnerabilityID":"CVE-2021-23337","PkgName":"lodash","InstalledVersion":"4.17.15","FixedVersion":"4.17.21","Severity":"CRITICAL","Title":"Command injection","PrimaryURL":"https://avd.aquasec.com/nvd/cve-2021-23337"},
  {"VulnerabilityID":"CVE-2020-28500","PkgName":"lodash","InstalledVersion":"4.17.15","FixedVersion":"4.17.21","Severity":"MEDIUM"}]},
 {"Target":"alpine 3.20","Vulnerabilities":[
  {"VulnerabilityID":"CVE-2024-9143","PkgName":"libcrypto3","InstalledVersion":"3.3.2-r0","Severity":"LOW"}]}]}`

func (a *fakeAgent) reportScan(r *agentv1.ScanResult) {
	a.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ScanResult{ScanResult: r}})
}

type buildsView struct {
	Builds []struct {
		ID   string `json:"id"`
		Scan *struct {
			Status  string           `json:"status"`
			Message string           `json:"message"`
			Counts  map[string]int64 `json:"counts"`
			Fixable int64            `json:"fixable"`
		} `json:"scan"`
	} `json:"builds"`
}

// builtAndScanned runs a build to success and returns its ID.
func builtAndScanned(t *testing.T, e *env, admin *client) (*buildSetup, string) {
	t.Helper()
	s := e.setupBuilds(admin)
	gateOff(admin, s.appPath)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	if p.TrivyImage != "aquasec/trivy:test" || p.ScanStorageRequest != "2Gi" || p.ScanStorageLimit != "10Gi" {
		t.Fatalf("scan settings missing from the build: %+v", p)
	}
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("c", 64))
	e.waitFor("the build to finish", "SELECT count(*) FROM builds WHERE status = 'succeeded'")
	return s, p.BuildId
}

func (e *env) waitFor(what, query string) {
	e.t.Helper()
	for range 50 {
		var n int
		if err := e.app.QueryRow(context.Background(), query).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s", what)
}

func TestBuiltImagesAreScanned(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s, buildID := builtAndScanned(t, e, admin)

	var calls []string
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "version" {
			return []byte(`{"Version":"0.58.1"}`), nil
		}
		return []byte(testReport), nil
	}

	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	e.waitFor("the scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.matchScans(context.Background())

	if len(calls) == 0 || !strings.HasPrefix(calls[0], "sbom ") || !strings.Contains(calls[0], "--server http://trivy:4954") ||
		!strings.Contains(calls[0], "--cache-dir "+filepath.Join(os.TempDir(), "aduana-trivy")) {
		t.Fatalf("trivy calls: %v", calls)
	}
	var view buildsView
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	sc := view.Builds[0].Scan
	if sc == nil || sc.Status != "succeeded" || sc.Counts["critical"] != 1 || sc.Counts["medium"] != 1 || sc.Counts["low"] != 1 || sc.Fixable != 2 {
		t.Fatalf("scan summary: %+v", sc)
	}
	var findings struct {
		Findings []struct {
			RuleID   string `json:"ruleId"`
			Package  string `json:"package"`
			Fixed    string `json:"fixed"`
			Severity string `json:"severity"`
			URL      string `json:"url"`
		} `json:"findings"`
	}
	admin.must(200, "GET", s.appPath+"/builds/"+buildID+"/findings", nil).json(t, &findings)
	if len(findings.Findings) != 3 || findings.Findings[0].RuleID != "CVE-2021-23337" || findings.Findings[0].Fixed != "4.17.21" {
		t.Fatalf("findings: %+v", findings.Findings)
	}
	// The app's deployed image is the build's, so the app carries the same findings.
	var envApps struct {
		Security map[string]struct {
			Status string           `json:"status"`
			Digest string           `json:"digest"`
			Counts map[string]int64 `json:"counts"`
		} `json:"security"`
	}
	admin.must(200, "GET", s.envPath()+"/apps", nil).json(t, &envApps)
	if sec := envApps.Security[s.app.String()]; sec.Status != "succeeded" || sec.Counts["critical"] != 1 || sec.Digest != "sha256:"+strings.Repeat("c", 64) {
		t.Fatalf("app security: %+v", envApps.Security)
	}
	var appSec struct {
		Scan     *struct{ Status string } `json:"scan"`
		Findings []struct {
			RuleID string `json:"ruleId"`
		} `json:"findings"`
	}
	admin.must(200, "GET", s.appPath+"/security", nil).json(t, &appSec)
	if appSec.Scan == nil || len(appSec.Findings) != 3 {
		t.Fatalf("app security tab: %+v", appSec)
	}

	var version string
	if err := e.app.QueryRow(context.Background(), "SELECT trivy_version FROM scans").Scan(&version); err != nil || version != "0.58.1" {
		t.Fatalf("version %q, %v", version, err)
	}

	// A fixed CVE is resolved when the SBOM is matched again.
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		return []byte(strings.Replace(testReport, `"CVE-2020-28500"`, `""`, 1)), nil
	}
	if _, err := e.app.Exec(context.Background(), "UPDATE scans SET status = 'pending'"); err != nil {
		t.Fatal(err)
	}
	e.srv.matchScans(context.Background())
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	if c := view.Builds[0].Scan.Counts; c["medium"] != 0 || c["critical"] != 1 {
		t.Fatalf("after a re-match: %v", c)
	}

	// The agent can't report the same build twice.
	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "failed", Message: "late"})
	time.Sleep(200 * time.Millisecond)
	var scans int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans").Scan(&scans); err != nil || scans != 1 {
		t.Fatalf("scans: %d %v", scans, err)
	}
}

func TestFailedScansSayWhy(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s, buildID := builtAndScanned(t, e, admin)

	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "failed", Message: "The scanner couldn't read the image: UNAUTHORIZED"})
	e.waitFor("the scan", "SELECT count(*) FROM scans")
	var view buildsView
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	if sc := view.Builds[0].Scan; sc == nil || sc.Status != "failed" || !strings.Contains(sc.Message, "UNAUTHORIZED") {
		t.Fatalf("scan: %+v", sc)
	}
}

// Developers read that it failed, and operators find out why. Found by the security review of
// 2026-12.
func TestAScannersErrorStaysInTheLog(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s, buildID := builtAndScanned(t, e, admin)
	e.srv.runTrivy = func(context.Context, ...string) ([]byte, error) {
		return nil, errors.New("Matching against the vulnerability database failed: no network")
	}
	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	e.waitFor("the scan", "SELECT count(*) FROM scans")
	e.srv.matchScans(context.Background())
	var view buildsView
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	if sc := view.Builds[0].Scan; sc == nil || sc.Status != "failed" || !strings.Contains(sc.Message, "vulnerability database") || strings.Contains(sc.Message, "no network") {
		t.Fatalf("scan: %+v", sc)
	}
}

func TestANewerScannerIsExplained(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s, buildID := builtAndScanned(t, e, admin)
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.58.1"}`), nil
		}
		return nil, errors.New("Matching against the vulnerability database failed: FATAL CycloneDX decode error: invalid specification version")
	}
	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	e.waitFor("the scan", "SELECT count(*) FROM scans")
	e.srv.matchScans(context.Background())
	var view buildsView
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	if sc := view.Builds[0].Scan; sc == nil || !strings.Contains(sc.Message, "(0.58.1)") || !strings.Contains(sc.Message, "aquasec/trivy:test") {
		t.Fatalf("scan: %+v", sc)
	}
}

func TestReportsThatArentSBOMsAreRefused(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	s, buildID := builtAndScanned(t, e, admin)
	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "succeeded", Report: gzipped(t, `{"spdxVersion":"SPDX-2.3"}`)})
	e.waitFor("the scan", "SELECT count(*) FROM scans WHERE status = 'failed'")
	var sboms int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM sboms").Scan(&sboms); err != nil || sboms != 0 {
		t.Fatalf("stored %d SBOMs (%v)", sboms, err)
	}
}

func TestOneClusterCannotReportAnothersScan(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, buildID := builtAndScanned(t, e, admin)

	var other struct {
		InstallManifest string `json:"installManifest"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{Name: "o", BaseDomain: "o.test", GatewayClass: "g", ClusterIssuer: "i"}).json(t, &other)
	evil := e.newAgentKeys()
	evil.enroll(e.client(), tokenFrom(t, other.InstallManifest))
	if err := evil.connect(); err != nil {
		t.Fatal(err)
	}
	evil.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	time.Sleep(300 * time.Millisecond)
	var scans int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans").Scan(&scans); err != nil || scans != 0 {
		t.Fatalf("another cluster stored a scan: %d %v", scans, err)
	}
}

// A deployed image with no scan yet shows as waiting, so the app doesn't look stuck before
// its first result. Without an agent that can scan, there's nothing to wait for.
func TestUnscannedAppsShowAsWaiting(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, appPath := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("c", 64))
	var appSec struct {
		Scan *struct {
			Status string `json:"status"`
		} `json:"scan"`
		Findings []any `json:"findings"`
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &appSec)
	if appSec.Scan == nil || appSec.Scan.Status != "queued" || appSec.Findings == nil || len(appSec.Findings) != 0 {
		t.Fatalf("unscanned app: %+v", appSec)
	}
	var envApps struct {
		Security map[string]struct{ Status string } `json:"security"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &envApps)
	if len(envApps.Security) != 1 {
		t.Fatalf("canvas security: %+v", envApps.Security)
	}

	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.4.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	appSec.Scan = nil
	admin.must(200, "GET", appPath+"/security", nil).json(t, &appSec)
	if appSec.Scan != nil {
		t.Fatalf("waiting on an agent that can't scan: %+v", appSec.Scan)
	}
}

func TestBuildsCarryNoScannerWhenScanningIsOff(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	if p, _ := s.agent.readBuild(); p.TrivyImage != "" {
		t.Fatalf("scanner sent with scanning off: %s", p.TrivyImage)
	}
}

func (a *fakeAgent) readScan() (*agentv1.ScanPayload, map[string][]byte) {
	a.t.Helper()
	for range 20 {
		m := a.mustRead().GetStartScan()
		if m == nil {
			continue
		}
		p := &agentv1.ScanPayload{}
		if err := proto.Unmarshal(m.Payload, p); err != nil {
			a.t.Fatal(err)
		}
		raw, ok := box.OpenAnonymous(nil, m.Secrets.Sealed, a.sealPub, a.sealPriv)
		if !ok {
			a.t.Fatal("couldn't open scan credentials")
		}
		v := &agentv1.SecretValues{}
		if err := proto.Unmarshal(raw, v); err != nil {
			a.t.Fatal(err)
		}
		return p, v.Values
	}
	a.t.Fatal("no scan arrived")
	return nil, nil
}

// imageAppSetup deploys an image app pinned by digest on a connected cluster.
func imageAppSetup(t *testing.T, e *env, admin *client, image string) (*cluster, *fakeAgent, string) {
	t.Helper()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "api", render.AppSpec{Image: image})
	appPath := c.envPath() + "/apps/" + app.ID.String()
	gateOff(admin, appPath) // These tests are about scanning what's already deployed.
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	return c, agent, appPath
}

func TestImageAppsAreScannedOnTheirCluster(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/registry-sources", registrySourceRequest{Name: "GHCR", Provider: "ghcr", Address: "ghcr.io/acme", Username: "robot", Secret: "ghcr-token"})
	digest := "sha256:" + strings.Repeat("d", 64)
	c, agent, appPath := imageAppSetup(t, e, admin, "ghcr.io/acme/api@"+digest)

	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.77.0"}`), nil
		}
		return []byte(testReport), nil
	}
	e.srv.scanTick(context.Background())
	p, creds := agent.readScan()
	if p.Image != "ghcr.io/acme/api@"+digest || p.ClusterId != c.ID.String() || p.TrivyImage != "aquasec/trivy:test" || p.StorageLimit != "10Gi" {
		t.Fatalf("payload: %+v", p)
	}
	if !strings.Contains(string(creds["registry_config"]), "ghcr.io") || !strings.Contains(string(creds["registry_config"]), "ghcr-token") {
		t.Fatalf("credentials: %s", creds["registry_config"])
	}
	if strings.Contains(p.String(), "ghcr-token") {
		t.Fatal("token in the signed payload")
	}

	// A second tick doesn't scan the same digest again.
	e.srv.scanTick(context.Background())
	var scans int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans").Scan(&scans); err != nil || scans != 1 {
		t.Fatalf("scans: %d %v", scans, err)
	}

	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())

	var appSec struct {
		Scan *struct {
			Status string           `json:"status"`
			Digest string           `json:"digest"`
			Counts map[string]int64 `json:"counts"`
		} `json:"scan"`
		Findings []struct{} `json:"findings"`
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &appSec)
	if appSec.Scan == nil || appSec.Scan.Status != "succeeded" || appSec.Scan.Digest != digest || appSec.Scan.Counts["critical"] != 1 || len(appSec.Findings) != 3 {
		t.Fatalf("security: %+v", appSec)
	}

	// Six hours on, the SBOM is matched again without another scan.
	if _, err := e.owner.Exec(context.Background(), "UPDATE scans SET finished_at = now() - interval '7 hours'"); err != nil {
		t.Fatal(err)
	}
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.77.0"}`), nil
		}
		return []byte(`{"Results":[]}`), nil
	}
	e.srv.scanTick(context.Background())
	admin.must(200, "GET", appPath+"/security", nil).json(t, &appSec)
	if appSec.Scan.Counts["critical"] != 0 || len(appSec.Findings) != 0 {
		t.Fatalf("after a re-check: %+v", appSec)
	}
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans").Scan(&scans); err != nil || scans != 1 {
		t.Fatalf("re-check scanned again: %d", scans)
	}
}

// A failed scan is tried again after 5 minutes, then after 30, then every 6 hours: most
// failures pass, and an image that can't be scanned at all mustn't keep its cluster busy.
func TestFailedImageScansAreTriedAgainSoonThenRarely(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, appPath := imageAppSetup(t, e, admin, "docker.io/library/nginx@sha256:"+strings.Repeat("e", 64))
	e.srv.scanTick(context.Background())
	p, creds := agent.readScan()
	if string(creds["registry_config"]) != `{"auths":{}}` {
		t.Fatalf("public image got credentials: %s", creds["registry_config"])
	}
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "failed", Message: "The scanner couldn't read the image: MANIFEST_UNKNOWN"})
	e.waitFor("the failure", "SELECT count(*) FROM scans WHERE status = 'failed'")

	var appSec struct {
		Scan *struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"scan"`
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &appSec)
	if appSec.Scan == nil || appSec.Scan.Status != "failed" || !strings.Contains(appSec.Scan.Message, "MANIFEST_UNKNOWN") {
		t.Fatalf("security: %+v", appSec.Scan)
	}
	scans := func() (n int) {
		t.Helper()
		if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// lastFailed moves every failure so far at least that far back in time.
	lastFailed := func(ago string) {
		t.Helper()
		_, err := e.owner.Exec(context.Background(),
			"UPDATE scans SET finished_at = least(finished_at, now() - $1::interval), created_at = least(created_at, now() - $1::interval)", ago)
		if err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		tooSoon, due string
	}{{"4 minutes", "6 minutes"}, {"29 minutes", "31 minutes"}, {"5 hours", "7 hours"}, {"5 hours", "7 hours"}}
	for i, step := range steps {
		want := i + 1
		lastFailed(step.tooSoon)
		e.srv.scanTick(context.Background())
		if n := scans(); n != want {
			t.Fatalf("after failure %d, tried again within %s: %d scans", want, step.tooSoon, n)
		}
		lastFailed(step.due)
		e.srv.scanTick(context.Background())
		if n := scans(); n != want+1 {
			t.Fatalf("after failure %d, not tried again after %s: %d scans", want, step.due, n)
		}
		p, _ := agent.readScan()
		agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "failed", Message: "registry down"})
		e.waitFor("the failure", "SELECT (count(*) = "+strconv.Itoa(want+1)+")::int FROM scans WHERE status = 'failed'")
	}
}

// Each scan pulls a whole image. A cluster sent eleven at once had nothing left for its
// own control plane, the agent lost its lease, and six results were never read.
func TestAClusterRunsAFewScansAtATime(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { withScanning(c); c.Scan.Concurrency = 2 })
	admin, _ := e.signInAdmin()
	c, agent, _ := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("1", 64))
	for i, name := range []string{"web", "worker"} {
		app := e.createApp(admin, c, name, render.AppSpec{Image: "nginx@sha256:" + strings.Repeat(strconv.Itoa(i+2), 64)})
		appPath := c.envPath() + "/apps/" + app.ID.String()
		gateOff(admin, appPath)
		admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	}
	count := func(status string) (n int) {
		t.Helper()
		if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans WHERE status = $1", status).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	e.srv.scanTick(context.Background())
	if scanning, queued := count("scanning"), count("queued"); scanning != 2 || queued != 1 {
		t.Fatalf("%d scanning and %d queued, with room for 2", scanning, queued)
	}
	first, _ := agent.readScan()
	second, _ := agent.readScan()
	e.srv.scanTick(context.Background())
	if scanning := count("scanning"); scanning != 2 {
		t.Fatalf("a later round started more: %d scanning", scanning)
	}

	// A result, whatever it says, makes room: the next scan starts without waiting for
	// the next round.
	select {
	case <-e.srv.scanKick:
	default:
	}
	agent.reportScan(&agentv1.ScanResult{ScanId: first.ScanId, Kind: "image", Phase: "failed", Message: "registry down"})
	e.waitFor("the failure", "SELECT count(*) FROM scans WHERE status = 'failed'")
	select {
	case <-e.srv.scanKick:
	case <-time.After(2 * time.Second):
		t.Fatal("a result didn't start the next round")
	}
	e.srv.scanTick(context.Background())
	third, _ := agent.readScan()
	if third.ScanId == first.ScanId || third.ScanId == second.ScanId {
		t.Fatalf("the waiting scan wasn't the one sent: %s", third.ScanId)
	}
	if scanning, queued := count("scanning"), count("queued"); scanning != 2 || queued != 0 {
		t.Fatalf("%d scanning and %d queued after one finished", scanning, queued)
	}
}

// The agent that started a scan stopped, and another one connects: the scan's Job runs on
// in the cluster with nobody to read its result. The platform sends the scan again.
func TestAnAgentThatConnectsIsSentItsScansAgain(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, _ := imageAppSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("9", 64))
	e.srv.scanTick(context.Background())
	sent, _ := agent.readScan()
	var dispatched time.Time
	if err := e.app.QueryRow(context.Background(), "SELECT dispatched_at FROM scans").Scan(&dispatched); err != nil {
		t.Fatal(err)
	}

	agent.ws.CloseNow()
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	again, creds := agent.readScan()
	if again.ScanId != sent.ScanId || again.Image != sent.Image || len(creds["registry_config"]) == 0 {
		t.Fatalf("sent again: %+v, credentials %q", again, creds["registry_config"])
	}
	// It has as long as it had: an agent that keeps reconnecting can't keep a scan alive.
	var scans int
	var now time.Time
	if err := e.app.QueryRow(context.Background(), "SELECT count(*), max(dispatched_at) FROM scans").Scan(&scans, &now); err != nil || scans != 1 || !now.Equal(dispatched) {
		t.Fatalf("%d scans, sent at %s and now %s: %v", scans, dispatched, now, err)
	}
	agent.reportScan(&agentv1.ScanResult{ScanId: again.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
}

// An agent before 0.23.0 fails a scan it's sent twice, over the name of the Job it made
// the first time. It's left to report by itself.
func TestOlderAgentsArentSentAScanTwice(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, _ := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("8", 64))
	e.srv.scanTick(context.Background())
	agent.readScan()

	agent.ws.CloseNow()
	agent.version = "0.22.0"
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, raw, err := agent.ws.Read(ctx)
		cancel()
		if err != nil {
			break // Nothing more arrived.
		}
		m := &agentv1.ServerMessage{}
		if err := proto.Unmarshal(raw, m); err != nil {
			t.Fatal(err)
		}
		if m.GetStartScan() != nil {
			t.Fatal("an agent that can't follow a scan was sent it again")
		}
	}
}

func TestScansWaitForAnAgentThatCanRunThem(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, _ := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("f", 64))
	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.4.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	e.srv.scanTick(context.Background())
	var scans int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans").Scan(&scans); err != nil || scans != 0 {
		t.Fatalf("queued a scan for an agent that can't run it: %d", scans)
	}
}

func TestScansThatStopReportingTimeOut(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, _ := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("a", 64))
	e.srv.scanTick(context.Background())
	agent.readScan()
	if _, err := e.owner.Exec(context.Background(), "UPDATE scans SET dispatched_at = now() - interval '11 minutes'"); err != nil {
		t.Fatal(err)
	}
	e.srv.scanTick(context.Background())
	var msg string
	if err := e.app.QueryRow(context.Background(), "SELECT message FROM scans WHERE status = 'failed'").Scan(&msg); err != nil || !strings.Contains(msg, "timed out") {
		t.Fatalf("message %q, %v", msg, err)
	}
}

func TestScanNowChecksTheDeployedImageAgain(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, appPath := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("b", 64))
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.77.0"}`), nil
		}
		return []byte(testReport), nil
	}
	count := func(where string) int {
		t.Helper()
		var n int
		if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans WHERE "+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Nothing listed the image's packages yet, so Scan now sends a scan to the cluster.
	admin.must(202, "POST", appPath+"/security/scan", nil)
	admin.must(409, "POST", appPath+"/security/scan", nil) // Already under way
	e.srv.scanTick(context.Background())
	p, _ := agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "failed", Message: "registry down"})
	e.waitFor("the failure", "SELECT count(*) FROM scans WHERE status = 'failed'")

	// After a failure, Scan now tries the cluster again at once rather than in 6 hours.
	admin.must(202, "POST", appPath+"/security/scan", nil)
	e.srv.scanTick(context.Background())
	p, _ = agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM), ImageEnvRead: true})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())
	if n := count("status = 'succeeded'"); n != 1 {
		t.Fatalf("succeeded scans: %d", n)
	}

	// With the packages listed, Scan now only matches them again: no new pull.
	admin.must(202, "POST", appPath+"/security/scan", nil)
	if n := count("status = 'pending'"); n != 1 {
		t.Fatalf("pending re-checks: %d", n)
	}
	e.srv.scanTick(context.Background())
	if n := count("status = 'succeeded'"); n != 2 {
		t.Fatalf("succeeded scans after a re-check: %d", n)
	}
	if n := count("status IN ('queued', 'scanning')"); n != 0 {
		t.Fatalf("re-check pulled the image again: %d", n)
	}
	var sec struct {
		Scan *struct{ Status string } `json:"scan"`
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &sec)
	if sec.Scan == nil || sec.Scan.Status != "succeeded" {
		t.Fatalf("security: %+v", sec.Scan)
	}
	scans := 0
	for _, ev := range admin.audit("&action=app.security.") {
		if ev.Action == "app.security.scan" && ev.Outcome == "success" {
			scans++
		}
	}
	if scans != 3 {
		t.Fatalf("audited scans: %d", scans)
	}
}

// singleFileSBOM is what a scanner lists for a .NET app published as one file: the base
// image's few OS packages and nothing of the app's, whose libraries are inside the file.
const singleFileSBOM = `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[
  {"type":"library","name":"libc6","purl":"pkg:deb/ubuntu/libc6@2.43"},
  {"type":"library","name":"libssl3t64","purl":"pkg:deb/ubuntu/libssl3t64@3.5.5"}]}`

func stubTrivy(e *env) {
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.77.0"}`), nil
		}
		return []byte(`{"Results":[]}`), nil
	}
}

// Online Boutique's cart service had no icon: its packages tell nothing. What its base
// image sets does.
func TestASingleFileDotnetAppIsToldByWhatItsImageSets(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("7", 64)
	c, agent, _ := imageAppSetup(t, e, admin, "docker.io/shop/cartservice@"+digest)
	stubTrivy(e)
	e.srv.scanTick(context.Background())
	p, _ := agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, singleFileSBOM), ImageEnvRead: true,
		ImageEnvNames: []string{"PATH", "DOTNET_RUNNING_IN_CONTAINER", "PATH", "not a name", "API_KEY=hunter2", strings.Repeat("A", 200)}})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())

	var tech string
	var names []string
	if err := e.app.QueryRow(context.Background(), "SELECT tech, env_names FROM sboms WHERE digest = $1", digest).Scan(&tech, &names); err != nil {
		t.Fatal(err)
	}
	if tech != "dotnet" {
		t.Fatalf("tech %q", tech)
	}
	// An agent's word is taken for names only: no values, nothing that isn't a name.
	if strings.Join(names, ",") != "PATH,DOTNET_RUNNING_IN_CONTAINER" {
		t.Fatalf("names stored: %q", names)
	}
	var listed struct {
		Apps []struct{ Name, Tech string } `json:"apps"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &listed)
	if len(listed.Apps) != 1 || listed.Apps[0].Tech != "dotnet" {
		t.Fatalf("the app's icon: %+v", listed.Apps)
	}

	// Packages that tell come first: a Node.js app on a .NET base image is a Node.js app.
	node := `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"type":"library","name":"koa","purl":"pkg:npm/koa@3.0.0",
	  "properties":[{"name":"aquasecurity:trivy:FilePath","value":"app/node_modules/koa/package.json"}]}]}`
	if tech, err := e.srv.imageTech(context.Background(), digest, []byte(node)); err != nil || tech != "nodejs" {
		t.Fatalf("with packages of its own: %q, %v", tech, err)
	}
}

// An image scanned before agents read configurations has no icon and nothing to find one
// with. Scan now has the cluster scan it once more, and after that only matches again.
func TestScanNowScansAgainAnImageThatToldNothing(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("6", 64)
	c, agent, appPath := imageAppSetup(t, e, admin, "docker.io/shop/cartservice@"+digest)
	stubTrivy(e)
	count := func(where string) (n int) {
		t.Helper()
		if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM scans WHERE "+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Scanned by an agent before 0.24.0, which says nothing of the configuration.
	e.srv.scanTick(context.Background())
	p, _ := agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, singleFileSBOM)})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())
	var tech string
	var unread bool
	if err := e.app.QueryRow(context.Background(), "SELECT tech, env_names IS NULL FROM sboms WHERE digest = $1", digest).Scan(&tech, &unread); err != nil || tech != "" || !unread {
		t.Fatalf("tech %q, configuration unread %v: %v", tech, unread, err)
	}

	// While the cluster's agent can't read it, Scan now only matches again.
	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.23.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	admin.must(202, "POST", appPath+"/security/scan", nil)
	if n := count("status = 'queued'"); n != 0 {
		t.Fatalf("an agent that can't read configurations was asked to scan again: %d", n)
	}
	e.srv.scanTick(context.Background())

	// Once it can, the image is scanned again, and tells.
	if _, err := e.owner.Exec(context.Background(), "UPDATE clusters SET agent_version = '0.24.0' WHERE id = $1", c.ID); err != nil {
		t.Fatal(err)
	}
	admin.must(202, "POST", appPath+"/security/scan", nil)
	if n := count("status = 'queued'"); n != 1 {
		t.Fatalf("queued scans: %d", n)
	}
	e.srv.scanTick(context.Background())
	p, _ = agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, singleFileSBOM), ImageEnvRead: true, ImageEnvNames: []string{"DOTNET_RUNNING_IN_CONTAINER"}})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(context.Background())
	if err := e.app.QueryRow(context.Background(), "SELECT tech FROM sboms WHERE digest = $1", digest).Scan(&tech); err != nil || tech != "dotnet" {
		t.Fatalf("tech after the new scan: %q, %v", tech, err)
	}

	// Now that it told, Scan now only matches again.
	admin.must(202, "POST", appPath+"/security/scan", nil)
	if queued, pending := count("status = 'queued'"), count("status = 'pending'"); queued != 0 || pending != 1 {
		t.Fatalf("an image that told was scanned again: %d queued, %d pending", queued, pending)
	}
	e.srv.scanTick(context.Background())
	if err := e.app.QueryRow(context.Background(), "SELECT tech FROM sboms WHERE digest = $1", digest).Scan(&tech); err != nil || tech != "dotnet" {
		t.Fatalf("tech after matching again: %q, %v", tech, err)
	}

	// A later scan that couldn't read the registry keeps what an earlier one read.
	if err := e.srv.q.UpsertSBOM(context.Background(), store.UpsertSBOMParams{Digest: digest, Sbom: gzipped(t, singleFileSBOM), PackageCount: 2}); err != nil {
		t.Fatal(err)
	}
	if names, err := e.srv.q.ImageEnvNames(context.Background(), digest); err != nil || len(names) != 1 {
		t.Fatalf("names after a scan that read none: %v, %v", names, err)
	}
}

func TestScanNowNeedsADeployedImage(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "api", render.AppSpec{Image: "nginx:1"})
	r := admin.must(409, "POST", c.envPath()+"/apps/"+app.ID.String()+"/security/scan", nil)
	if !strings.Contains(string(r.Body), "Deploy it first") {
		t.Fatalf("body: %s", r.Body)
	}
}

// Canvases refresh as a scan moves on, so a card's Scanning label doesn't wait for a poll.
func TestScanProgressRefreshesCanvases(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, agent, _ := imageAppSetup(t, e, admin, "nginx@sha256:"+strings.Repeat("9", 64))
	refreshed, stop := e.srv.hub.subscribe(c.Env.ID)
	defer stop()
	drain := func() {
		for {
			select {
			case <-refreshed:
			default:
				return
			}
		}
	}
	expect := func(what string) {
		t.Helper()
		select {
		case <-refreshed:
		case <-time.After(3 * time.Second):
			t.Fatalf("no canvas refresh after %s", what)
		}
		drain()
	}
	drain()
	e.srv.queueImageScans(context.Background())
	expect("queueing")
	e.srv.dispatchScans(context.Background())
	expect("sending")
	p, _ := agent.readScan()
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "failed", Message: "nope"})
	expect("the result")
}

func TestScansMatchOnATrivyServer(t *testing.T) {
	e := newEnv(t, withScanning, func(c *config.Config) {
		c.Scan.ServerURL = "http://trivy:4954"
	})
	admin, _ := e.signInAdmin()
	s, buildID := builtAndScanned(t, e, admin)

	var calls []string
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "version" {
			return []byte(`{"Version":"0.58.1"}`), nil
		}
		return []byte(testReport), nil
	}
	s.agent.reportScan(&agentv1.ScanResult{ScanId: buildID, Kind: "image", Phase: "succeeded", Report: gzipped(t, testSBOM)})
	e.waitFor("the scan", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.matchScans(context.Background())

	// The server keeps the database, so the client never downloads one.
	if len(calls) == 0 || !strings.Contains(calls[0], "--server http://trivy:4954") || strings.Contains(calls[0], "--db-repository") {
		t.Fatalf("trivy calls: %v", calls)
	}
	var view buildsView
	admin.must(200, "GET", s.appPath+"/builds", nil).json(t, &view)
	if sc := view.Builds[0].Scan; sc == nil || sc.Status != "succeeded" || sc.Counts["critical"] != 1 {
		t.Fatalf("scan summary: %+v", sc)
	}
}
