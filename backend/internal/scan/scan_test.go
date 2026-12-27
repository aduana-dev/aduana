package scan

import (
	"bytes"
	"compress/gzip"
	"os"
	"slices"
	"strings"
	"testing"
)

func gz(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPackagesNeedsCycloneDX(t *testing.T) {
	raw, err := Unzip(gz(t, `{"bomFormat":"CycloneDX","components":[{"name":"a"},{"name":"b"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := Packages(raw); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := Packages([]byte(`{"spdxVersion":"SPDX-2.3"}`)); err == nil {
		t.Fatal("accepted SPDX")
	}
	if _, err := Unzip([]byte("plain")); err == nil {
		t.Fatal("accepted an ungzipped SBOM")
	}
}

// A trimmed `trivy sbom --format json` report.
const report = `{
  "SchemaVersion": 2,
  "ArtifactType": "cyclonedx",
  "Results": [
    {"Target": "alpine 3.20 (alpine 3.20.3)", "Class": "os-pkgs", "Vulnerabilities": [
      {"VulnerabilityID": "CVE-2024-0002", "PkgName": "libcrypto3", "InstalledVersion": "3.3.2-r0", "FixedVersion": "3.3.2-r1", "Severity": "HIGH", "Title": "openssl: bad thing", "PrimaryURL": "https://avd.aquasec.com/nvd/cve-2024-0002"},
      {"VulnerabilityID": "CVE-2024-0003", "PkgName": "busybox", "InstalledVersion": "1.36.1-r29", "Severity": "LOW", "PrimaryURL": "javascript:alert(1)"}
    ]},
    {"Target": "Node.js", "Class": "lang-pkgs", "Vulnerabilities": [
      {"VulnerabilityID": "CVE-2024-0001", "PkgName": "lodash", "PkgPath": "app/node_modules/lodash/package.json", "InstalledVersion": "4.17.15", "FixedVersion": "4.17.21", "Severity": "CRITICAL", "Title": "Prototype pollution"},
      {"VulnerabilityID": "CVE-2024-0001", "PkgName": "lodash", "PkgPath": "app/other/lodash/package.json", "InstalledVersion": "4.17.15", "FixedVersion": "4.17.21", "Severity": "CRITICAL"},
      {"VulnerabilityID": "GHSA-x", "PkgName": "left-pad", "InstalledVersion": "1.0.0", "Severity": "WHATEVER"}
    ]},
    {"Target": "empty", "Class": "lang-pkgs"}
  ]
}`

func TestParseReport(t *testing.T) {
	got, err := ParseReport([]byte(report), "")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, f := range got {
		order = append(order, f.Severity+":"+f.RuleID)
	}
	if strings.Join(order, ",") != "critical:CVE-2024-0001,high:CVE-2024-0002,low:CVE-2024-0003,unknown:GHSA-x" {
		t.Fatalf("order: %v", order)
	}
	first := got[0]
	if first.Fixed != "4.17.21" || first.Location != "app/node_modules/lodash/package.json" || first.Package != "lodash" {
		t.Fatalf("first: %+v", first)
	}
	if got[1].Location != "alpine 3.20 (alpine 3.20.3)" || got[1].URL == "" {
		t.Fatalf("os package: %+v", got[1])
	}
	if got[2].URL != "" {
		t.Fatalf("kept an unsafe link: %q", got[2].URL)
	}
	if _, err := ParseReport([]byte("nope"), ""); err == nil {
		t.Fatal("accepted a broken report")
	}
}

// Real output of aquasec/trivy:0.58.1 for alpine:3.18.0: the SBOM a scan step reports, and
// what `trivy sbom --format json --scanners vuln` made of it (trimmed to the fields read).
func TestRealTrivyOutput(t *testing.T) {
	sbom, err := os.ReadFile("testdata/sbom-alpine-3.18.0.cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := Packages(sbom); err != nil || n != 16 {
		t.Fatalf("packages: %d %v", n, err)
	}
	raw, err := os.ReadFile("testdata/trivy-sbom-alpine-3.18.0.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseReport(raw, "/work/sbom.cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Location != "alpine 3.18.0" {
		t.Fatalf("location: %q", got[0].Location)
	}
	counts := map[string]int{}
	for _, f := range got {
		counts[f.Severity]++
		if f.RuleID == "" || f.Package == "" || f.Installed == "" {
			t.Fatalf("incomplete finding: %+v", f)
		}
	}
	if len(got) != 49 || counts["critical"] != 3 || counts["high"] != 6 {
		t.Fatalf("%d findings: %v", len(got), counts)
	}
	if got[0].Severity != "critical" || got[0].URL == "" {
		t.Fatalf("first: %+v", got[0])
	}
}

func TestReadFacts(t *testing.T) {
	raw, err := os.ReadFile("testdata/sbom-alpine-3.18.0.cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	f, err := ReadFacts(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.OS != "alpine 3.18.0" {
		t.Errorf("OS = %q", f.OS)
	}
	for _, want := range []string{"busybox", "busybox-binsh", "musl"} {
		if !slices.Contains(f.OSPackages, want) {
			t.Errorf("%s missing from %v", want, f.OSPackages)
		}
	}
	// A language package with an OS package's name isn't an OS package.
	f, err = ReadFacts([]byte(`{"bomFormat":"CycloneDX","components":[{"type":"library","name":"bash","purl":"pkg:npm/bash@1.0.0"},{"type":"library","name":"sudo","purl":"pkg:deb/debian/sudo@1.9"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.OS != "" || !slices.Equal(f.OSPackages, []string{"sudo"}) {
		t.Errorf("got %+v", f)
	}
}

// The gate leaves buildpack helpers out, so the app's own copy of the same library must be
// the one that's kept.
func TestOriginOfFindings(t *testing.T) {
	raw := `{"Results":[
  {"Target":"ubuntu 24.04","Class":"os-pkgs","Vulnerabilities":[{"VulnerabilityID":"A","PkgName":"openssl","InstalledVersion":"3","Severity":"HIGH"}]},
  {"Target":"layers/paketo-buildpacks_ca-certificates/helper/helper","Class":"lang-pkgs","Vulnerabilities":[
    {"VulnerabilityID":"B","PkgName":"stdlib","InstalledVersion":"1.27.4","Severity":"HIGH"},{"VulnerabilityID":"C","PkgName":"stdlib","InstalledVersion":"1.27.4","Severity":"HIGH"}]},
  {"Target":"layers/paketo-buildpacks_go-build/targets/bin/app","Class":"lang-pkgs","Vulnerabilities":[{"VulnerabilityID":"B","PkgName":"stdlib","InstalledVersion":"1.27.4","Severity":"HIGH"}]}]}`
	got, err := ParseReport([]byte(raw), "sbom.json")
	if err != nil {
		t.Fatal(err)
	}
	origins := map[string]string{}
	for _, f := range got {
		origins[f.RuleID] = f.Origin
	}
	if len(got) != 3 || origins["A"] != OriginOS || origins["B"] != OriginLibrary || origins["C"] != OriginHelper {
		t.Fatalf("origins: %v", origins)
	}
	for _, loc := range []string{"workspace/layers/x/helper/helper", "layers/x/helper/helper/other", "app/cnb/lifecycle/launcher", "layers/x/bin/helper", "layers/sbom/launch/x/targets/sbom.cdx.json"} {
		if origin("lang-pkgs", loc) == OriginHelper {
			t.Errorf("%s counts as a buildpack's helper", loc)
		}
	}
}
