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
	got, err := ParseReport([]byte(report), "", Brought{})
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
	if _, err := ParseReport([]byte("nope"), "", Brought{}); err == nil {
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
	got, err := ParseReport(raw, "/work/sbom.cdx.json", Brought{})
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
  {"Target":"layers/paketo-buildpacks_ca-certificates/helper/helper","Class":"lang-pkgs","Type":"gobinary","Vulnerabilities":[
    {"VulnerabilityID":"B","PkgName":"stdlib","InstalledVersion":"1.27.4","Severity":"HIGH"},{"VulnerabilityID":"C","PkgName":"stdlib","InstalledVersion":"1.27.4","Severity":"HIGH"}]},
  {"Target":"layers/paketo-buildpacks_go-build/targets/bin/app","Class":"lang-pkgs","Vulnerabilities":[{"VulnerabilityID":"B","PkgName":"stdlib","InstalledVersion":"1.27.4","Severity":"HIGH"}]}]}`
	got, err := ParseReport([]byte(raw), "sbom.json", Brought{})
	if err != nil {
		t.Fatal(err)
	}
	origins := map[string]string{}
	for _, f := range got {
		origins[f.RuleID] = f.Origin
	}
	if len(got) != 3 || origins["A"] != OriginOS || origins["B"] != OriginRuntime || origins["C"] != OriginHelper {
		t.Fatalf("origins: %v", origins)
	}
	for _, loc := range []string{"workspace/layers/x/helper/helper", "layers/x/helper/helper/other", "app/cnb/lifecycle/launcher", "layers/x/bin/helper", "layers/sbom/launch/x/targets/sbom.cdx.json"} {
		if origin("lang-pkgs", "gobinary", "x", loc) == OriginHelper {
			t.Errorf("%s counts as a buildpack's helper", loc)
		}
	}
}

// Comparing an app with a base image needs the OS, the architecture and the packages'
// versions, written as findings write them.
func TestReadFactsForComparingImages(t *testing.T) {
	f, err := ReadFacts([]byte(`{"bomFormat":"CycloneDX","components":[
		{"type":"operating-system","name":"ubuntu","version":"24.04"},
		{"type":"library","name":"adduser","version":"3.137ubuntu1","purl":"pkg:deb/ubuntu/adduser@3.137ubuntu1?arch=all&distro=ubuntu-24.04"},
		{"type":"library","name":"passwd","version":"1:4.13+dfsg1-4ubuntu3.2","purl":"pkg:deb/ubuntu/passwd@4.13%2Bdfsg1-4ubuntu3.2?arch=arm64&distro=ubuntu-24.04&epoch=1"},
		{"type":"library","name":"express","version":"4.0.0","purl":"pkg:npm/express@4.0.0"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.OS != "ubuntu 24.04" || f.Arch != "arm64" || len(f.OSVersions) != 2 || f.OSVersions["passwd"] != "1:4.13+dfsg1-4ubuntu3.2" {
		t.Errorf("got %+v", f)
	}
}

// Locations from real images.
func TestWhatCameWithTheBuildpack(t *testing.T) {
	for location, want := range map[string]bool{
		"layers/paketo-buildpacks_node-engine/node/lib/node_modules/npm/node_modules/tar/package.json":                                                        true,
		"layers/paketo-buildpacks_dotnet-core-aspnet-runtime/dotnet-core-aspnet-runtime/shared/Microsoft.NETCore.App/10.0.16/Microsoft.NETCore.App.deps.json": true,
		"layers/paketo-buildpacks_npm-install/launch-modules/node_modules/qs/package.json":                                                                    false,
		"layers/paketo-buildpacks_pip-install/packages/lib/python3.11/site-packages/flask-3.1.0.dist-info/METADATA":                                           false,
		"layers/paketo-buildpacks_go-build/targets/bin/demo":                                                                                                  false,
		"layers/sbom/launch/paketo-buildpacks_go-build/targets/sbom.cdx.json":                                                                                 false,
		"layers/sbom/launch/paketo-community_cargo/Cargo/sbom.cdx.json":                                                                                       false,
		"layers/sbom/launch/paketo-buildpacks_composer-install/composer-packages/sbom.cdx.json":                                                               false,
		// Brought by the runtimes of Python, Ruby and PHP.
		"layers/paketo-buildpacks_cpython/cpython/lib/python3.13/site-packages/pip-26.2.1.dist-info/METADATA":                     true,
		"layers/paketo-buildpacks_cpython/cpython/lib/python3.13/site-packages/setuptools/_vendor/zipp-3.23.0.dist-info/METADATA": true,
		"layers/paketo-buildpacks_cpython/cpython/lib/python3.13/test/test_importlib/metadata/data/example-21.12-py3.6.egg":       true,
		"layers/paketo-buildpacks_mri/mri/lib/ruby/gems/3.4.0/specifications/default/json-2.9.1.gemspec":                          true,
		"layers/paketo-buildpacks_mri/mri/lib/ruby/gems/3.4.0/specifications/net-imap-0.5.1.gemspec":                              true,
		"layers/paketo-buildpacks_php-start/php-start/bin/procmgr-binary":                                                         true,
		// Put in a runtime's layer by an install script: the first is a plain npm install -g.
		"layers/paketo-buildpacks_node-engine/node/lib/node_modules/lodash/package.json":                    false,
		"layers/paketo-buildpacks_node-engine/node/lib/node_modules/npm-evil/package.json":                  false,
		"layers/paketo-buildpacks_cpython/cpython/lib/python3.13/site-packages/pipx-1.0.dist-info/METADATA": false,
		"layers/paketo-buildpacks_mri/mri/lib/ruby/gems/3.4.0/specifications/rails-7.0.0.gemspec":           false,
		"layers/acme_deno-deps/deps/evil/package.json":                                                      false,
		"layers/acme_node-engine/node/lib/node_modules/npm/package.json":                                    false,
		"workspace/layers/paketo-buildpacks_node-engine/node/lib/node_modules/npm/package.json":             false,
		"workspace/BOOT-INF/lib/spring-core-6.1.0.jar":                                                      false,
		"Node.js": false,
	} {
		if got := fromRuntime("lib", location); got != want {
			t.Errorf("%s: %v", location, got)
		}
	}
	if !fromRuntime("stdlib", "layers/paketo-buildpacks_go-build/targets/bin/demo") {
		t.Error("Go's own library is as new as the compiler, which the app doesn't choose")
	}
	for _, program := range []string{"usr/local/bin/app", "layers/paketo-buildpacks_npm-install/launch-modules/node_modules/esbuild/bin/esbuild"} {
		if fromRuntime("stdlib", program) {
			t.Errorf("%s: whoever compiled it chose the compiler", program)
		}
	}
	if origin("lang-pkgs", "jar", "evil", "layers/x/y/exec.d/evil.jar") == OriginHelper {
		t.Error("a library passes for one of the programs buildpacks add")
	}
}
