package build

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	corev1 "k8s.io/api/core/v1"

	agentv1 "aduana/proto/agent/v1"
)

func TestBuildWithoutAScannerKeepsItsShape(t *testing.T) {
	spec := job("b", &agentv1.BuildPayload{Image: "reg:5000/a/b:t"}, false).Spec.Template.Spec
	if len(spec.InitContainers) != 1 || len(spec.Containers) != 1 || spec.Containers[0].Name != "build" {
		t.Fatalf("init %d, containers %v", len(spec.InitContainers), spec.Containers)
	}
}

func TestScanRunsAfterTheBuild(t *testing.T) {
	p := &agentv1.BuildPayload{Image: "reg:5000/a/b:abc", TrivyImage: "aquasec/trivy:test", InsecureRegistry: true,
		ScanStorageRequest: "2Gi", ScanStorageLimit: "10Gi"}
	spec := job("b", p, false).Spec.Template.Spec
	if len(spec.InitContainers) != 2 || spec.InitContainers[1].Name != "build" {
		t.Fatalf("init containers: %v", spec.InitContainers)
	}
	if len(spec.Containers) != 1 || spec.Containers[0].Name != scanStep || spec.Containers[0].Image != "aquasec/trivy:test" {
		t.Fatalf("containers: %v", spec.Containers)
	}
	s := spec.Containers[0]
	env := map[string]string{}
	for _, e := range s.Env {
		env[e.Name] = e.Value
	}
	if env["IMAGE_REPO"] != "reg:5000/a/b" || env["INSECURE"] != "true" || env["DOCKER_CONFIG"] != "/docker" {
		t.Fatalf("env: %v", env)
	}
	if got := s.Resources.Limits[corev1.ResourceEphemeralStorage]; got.String() != "10Gi" {
		t.Fatalf("limit: %v", s.Resources.Limits)
	}
	if got := s.Resources.Requests[corev1.ResourceEphemeralStorage]; got.String() != "2Gi" {
		t.Fatalf("request: %v", s.Resources.Requests)
	}
	// The scan never sees the Git token.
	for _, m := range s.VolumeMounts {
		if m.Name == "creds" || m.Name == "workspace" {
			t.Fatalf("scan mounts %s", m.Name)
		}
	}
	mounted := false
	for _, m := range spec.InitContainers[1].VolumeMounts {
		mounted = mounted || (m.Name == "out" && !m.ReadOnly)
	}
	if !mounted {
		t.Fatal("the build can't hand the digest to the scan")
	}
}

func TestRepositoryDropsOnlyTheTag(t *testing.T) {
	for in, want := range map[string]string{
		"reg:5000/a/b:t":   "reg:5000/a/b",
		"reg:5000/a/b":     "reg:5000/a/b",
		"ghcr.io/x/y:1.2":  "ghcr.io/x/y",
		"nginx:alpine":     "nginx",
		"localhost:5000/a": "localhost:5000/a",
	} {
		if got := repository(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

// Runs the real scan script with a stub trivy, then parses its output as the agent does.
func runScan(t *testing.T, trivy string, insecure string) (string, []byte, error) {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "digest"), []byte("sha256:abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trivy"), []byte("#!/bin/sh\n"+trivy), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/out/", out+"/", "/tmp/", dir+"/").Replace(scanScript)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "IMAGE_REPO=reg:5000/a/b", "INSECURE=" + insecure, "ARGS_LOG=" + filepath.Join(dir, "args")}
	log, err := cmd.Output()
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	report, perr := parseScan(bytes.NewReader(log))
	return string(args), report.sbom, perr
}

func TestScanScriptReportsTheSBOM(t *testing.T) {
	sbom := `{"bomFormat":"CycloneDX","components":[` + strings.Repeat(`{"name":"pkg"},`, 200) + `{"name":"last"}]}`
	// The stub writes the SBOM to the --output path, as trivy does.
	stub := `echo "$@" > "$ARGS_LOG"
while [ $# -gt 0 ]; do if [ "$1" = "--output" ]; then shift; printf '%s' '` + sbom + `' > "$1"; fi; shift; done
`
	args, report, err := runScan(t, stub, "true")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, "reg:5000/a/b@sha256:abc") || !strings.Contains(args, "--insecure") || !strings.Contains(args, "cyclonedx") {
		t.Fatalf("args: %s", args)
	}
	zr, err := gzip.NewReader(bytes.NewReader(report))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if string(got) != sbom {
		t.Fatalf("sbom: %q", got)
	}

	args, _, err = runScan(t, stub, "false")
	if err != nil || strings.Contains(args, "--insecure") {
		t.Fatalf("secure registry: %s %v", args, err)
	}
}

func TestScanScriptReportsAFailure(t *testing.T) {
	_, _, err := runScan(t, "echo 'UNAUTHORIZED: authentication required' >&2\nexit 1\n", "false")
	if err == nil || !strings.Contains(err.Error(), "UNAUTHORIZED") {
		t.Fatalf("err: %v", err)
	}
}

func TestParseScanNeedsAWholeReport(t *testing.T) {
	if _, err := parseScan(strings.NewReader("Scanning x\n" + sbomBegin + "\nAAAA\n")); err == nil {
		t.Fatal("accepted a report with no end marker")
	}
	if _, err := parseScan(strings.NewReader("")); err == nil {
		t.Fatal("accepted an empty log")
	}
}

// The log of a real scan step: aquasec/trivy:0.58.1 running scanScript on alpine:3.18.0.
func TestParseScanReadsARealScanLog(t *testing.T) {
	f, err := os.Open("testdata/scan-alpine-3.18.0.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := parseScan(f)
	if err != nil {
		t.Fatal(err)
	}
	if r.secretsScanned {
		t.Fatal("a scan that didn't look for secrets says it did")
	}
	zr, err := gzip.NewReader(bytes.NewReader(r.sbom))
	if err != nil {
		t.Fatal(err)
	}
	sbom, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sbom), `"bomFormat": "CycloneDX"`) || !strings.Contains(string(sbom), "busybox") {
		t.Fatalf("not the image's SBOM: %.200s", sbom)
	}
}

func TestScanJobsScanThePinnedImageOnly(t *testing.T) {
	p := &agentv1.ScanPayload{ScanId: "0123456789abcdef0123456789", Image: "ghcr.io/a/b@sha256:abc", TrivyImage: "aquasec/trivy:test", StorageLimit: "10Gi"}
	j := scanJob("scan-x", p, false)
	spec := j.Spec.Template.Spec
	if len(spec.InitContainers) != 0 || len(spec.Containers) != 1 || spec.Containers[0].Image != "aquasec/trivy:test" {
		t.Fatalf("containers: %+v", spec.Containers)
	}
	env := map[string]string{}
	for _, e := range spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["IMAGE_REF"] != "ghcr.io/a/b@sha256:abc" || env["INSECURE"] != "false" {
		t.Fatalf("env: %v", env)
	}
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Fatal("scan pods must not get a service account token")
	}
	if *j.Spec.ActiveDeadlineSeconds != scanDeadline {
		t.Fatal("no deadline")
	}
}

func TestScanScriptTakesAnImageRef(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "trivy"), []byte("#!/bin/sh\necho \"$@\" > \"$ARGS_LOG\"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/tmp/", dir+"/").Replace(scanScript)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "IMAGE_REF=ghcr.io/a/b@sha256:abc", "INSECURE=false", "ARGS_LOG=" + filepath.Join(dir, "args")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v %s", err, out)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if !strings.Contains(string(args), "ghcr.io/a/b@sha256:abc") {
		t.Fatalf("args: %s", args)
	}
}

// A stub trivy that writes an SBOM for the first run and the given secrets for a run
// with --scanners secret, as the real one does with --output.
func secretsStub(secrets string, fail bool) string {
	failSecrets := ""
	if fail {
		failSecrets = `if [ "$mode" = secret ]; then echo 'secret scanner exploded' >&2; exit 1; fi
`
	}
	return `echo "$@" >> "$ARGS_LOG"
mode=sbom
for a in "$@"; do if [ "$a" = secret ]; then mode=secret; fi; done
` + failSecrets + `while [ $# -gt 0 ]; do if [ "$1" = "--output" ]; then shift; if [ "$mode" = secret ]; then printf '` + secrets + `' > "$1"; else printf '{}' > "$1"; fi; fi; shift; done
`
}

func runSecretScan(t *testing.T, stub string, scanSecrets bool) (string, scanReport, error) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "trivy"), []byte("#!/bin/sh\n"+stub), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/tmp/", dir+"/").Replace(scanScript)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "IMAGE_REF=ghcr.io/a/b@sha256:abc", "INSECURE=false",
		"ARGS_LOG=" + filepath.Join(dir, "args"), "SCAN_SECRETS=" + map[bool]string{true: "true", false: "false"}[scanSecrets]}
	log, err := cmd.Output()
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	tpl, _ := os.ReadFile(filepath.Join(dir, "secrets.tpl"))
	if scanSecrets && !strings.Contains(string(tpl), ".RuleID") {
		t.Fatalf("template not written: %q", tpl)
	}
	r, perr := parseScan(bytes.NewReader(log))
	return string(args), r, perr
}

func TestScanScriptLooksForSecrets(t *testing.T) {
	lines := `S\taws-access-key-id\tAWS\tCRITICAL\t/app/.env\t3\tAWS Access Key ID\nS\tgithub-pat\tGitHub\tHIGH\t/root/.git-credentials\t1\tGitHub Personal Access Token\n`
	args, r, err := runSecretScan(t, secretsStub(lines, false), true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, "--scanners secret") || !strings.Contains(args, "@") || strings.Count(args, "ghcr.io/a/b@sha256:abc") != 2 {
		t.Fatalf("args: %s", args)
	}
	if !r.secretsScanned || len(r.secrets) != 2 || r.sbom == nil {
		t.Fatalf("report: %+v", r)
	}
	f := r.secrets[0]
	if f.RuleId != "aws-access-key-id" || f.Category != "AWS" || f.Severity != "critical" || f.File != "/app/.env" || f.Line != 3 || f.Title != "AWS Access Key ID" {
		t.Fatalf("finding: %+v", f)
	}
}

func TestScanScriptWithoutSecretsLooksOnlyForPackages(t *testing.T) {
	args, r, err := runSecretScan(t, secretsStub("", false), false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(args, "secret") || r.secretsScanned {
		t.Fatalf("looked for secrets: %s %+v", args, r)
	}
}

func TestScanScriptFindsNoSecrets(t *testing.T) {
	_, r, err := runSecretScan(t, secretsStub("", false), true)
	if err != nil || !r.secretsScanned || len(r.secrets) != 0 {
		t.Fatalf("report: %+v %v", r, err)
	}
}

func TestAFailedSecretScanKeepsThePackages(t *testing.T) {
	_, r, err := runSecretScan(t, secretsStub("", true), true)
	if err != nil {
		t.Fatal(err)
	}
	if r.secretsScanned || !strings.Contains(r.secretsMessage, "exploded") || r.sbom == nil {
		t.Fatalf("report: %+v", r)
	}
}

func TestParseScanDropsAnUnfinishedSecretList(t *testing.T) {
	log := sbomBegin + "\nH4sIAAAAAAAA/wMAAAAAAAAAAAA=\n" + sbomEnd + "\n" + secretsBegin + "\nS\tr\tc\tHIGH\t/f\t1\tt\n"
	r, err := parseScan(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if r.secretsScanned || len(r.secrets) != 0 || r.secretsMessage == "" {
		t.Fatalf("report: %+v", r)
	}
}

func TestSecretLinesNeverCarryMore(t *testing.T) {
	if parseSecret("S\tonly\tthree") != nil || parseSecret("X\tr\tc\tHIGH\t/f\t1\tt") != nil {
		t.Fatal("accepted a malformed line")
	}
	f := parseSecret("S\tr\tc\tweird\t/f\tnope\ttitle\twith\ttabs")
	if f == nil || f.Severity != "unknown" || f.Line != 0 || f.Title != "title\twith\ttabs" {
		t.Fatalf("finding: %+v", f)
	}
}

func TestJobsPassTheSecretsSwitch(t *testing.T) {
	envOf := func(c corev1.Container) map[string]string {
		m := map[string]string{}
		for _, e := range c.Env {
			m[e.Name] = e.Value
		}
		return m
	}
	b := job("b", &agentv1.BuildPayload{Image: "reg:5000/a/b:t", TrivyImage: "aquasec/trivy:test", ScanSecrets: true}, false).Spec.Template.Spec
	if envOf(b.Containers[0])["SCAN_SECRETS"] != "true" {
		t.Fatal("the build's scan step doesn't look for secrets")
	}
	sc := scanJob("scan-x", &agentv1.ScanPayload{ScanId: "0123456789abcdef0123456789", Image: "a@sha256:b", TrivyImage: "t"}, false).Spec.Template.Spec
	if envOf(sc.Containers[0])["SCAN_SECRETS"] != "false" {
		t.Fatal("a scan looks for secrets it wasn't asked to")
	}
}

// Trivy runs a --template against its list of results (types.Results), not the whole
// report, so the template must range over ".". These types mirror the fields it reads.
type trivySecret struct {
	RuleID, Category, Severity, Title, Match string
	StartLine                                int
}

type trivyResult struct {
	Target  string
	Secrets []trivySecret
}

func TestSecretsTemplateRunsOnTrivysResultsList(t *testing.T) {
	tpl, err := template.New("output template").Parse(secretsTemplate)
	if err != nil {
		t.Fatal(err)
	}
	results := []trivyResult{
		{Target: "/app/app.env", Secrets: []trivySecret{{RuleID: "github-pat", Category: "GitHub", Severity: "CRITICAL",
			Title: "GitHub Personal Access Token", StartLine: 1, Match: "GITHUB_TOKEN=ghp_****"}}},
		{Target: "/etc/os-release"},
	}
	var out strings.Builder
	if err := tpl.Execute(&out, results); err != nil {
		t.Fatalf("template can't run on a results list: %v", err)
	}
	if strings.Contains(out.String(), "ghp_") {
		t.Fatal("the template printed the matched secret")
	}
	var found []*agentv1.SecretFinding
	for _, line := range strings.Split(out.String(), "\n") {
		if f := parseSecret(line); f != nil {
			found = append(found, f)
		}
	}
	if len(found) != 1 || found[0].RuleId != "github-pat" || found[0].File != "/app/app.env" || found[0].Line != 1 || found[0].Severity != "critical" {
		t.Fatalf("findings: %+v", found)
	}
}

// What aquasec/trivy:0.76.2 printed with secretsTemplate for an image holding a GitHub token.
func TestParseSecretReadsRealTrivyOutput(t *testing.T) {
	raw, err := os.ReadFile("testdata/trivy-secrets-0.76.2.txt")
	if err != nil {
		t.Fatal(err)
	}
	var found []*agentv1.SecretFinding
	for _, line := range strings.Split(string(raw), "\n") {
		if f := parseSecret(line); f != nil {
			found = append(found, f)
		}
	}
	if len(found) != 1 || found[0].RuleId != "github-pat" || found[0].Title != "GitHub Personal Access Token" || found[0].Severity != "critical" {
		t.Fatalf("findings: %+v", found)
	}
}
