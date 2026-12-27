package scan

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReadRuntimes(t *testing.T) {
	got := ReadRuntimes([]string{"node@24.24.0", "java@21.0.13.1", "java@1.8.0_513", "python@3.13.18", "node@24.24.0",
		"icu@79.1", "dotnet-core-aspnet-runtime@10.0.16", "node@$(id)", "node", "", "nginx@1.31.11\nphp@8", "ruby@3.4.13-preview1"})
	var names []string
	for _, r := range got {
		names = append(names, r.String())
	}
	if want := []string{"Node.js 24.24.0", "Java 21.0.13", "Java 8.0.513", "Python 3.13.18", "Ruby 3.4.13"}; !slices.Equal(names, want) {
		t.Errorf("got %q, want %q", names, want)
	}
	if kept := KnownRuntimes([]string{"node@24.24.0", "bad", "node@24.24.0", "icu@79.1"}); !slices.Equal(kept, []string{"node@24.24.0"}) {
		t.Errorf("kept %q", kept)
	}
}

func TestRuntimesAreAddedToThePackageList(t *testing.T) {
	sbom := []byte(`{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"type":"library","name":"express"}],"dependencies":[{"ref":"a"}]}`)
	same, err := withRuntimes(sbom, nil)
	if err != nil || string(same) != string(sbom) {
		t.Errorf("changed without a runtime: %s, %v", same, err)
	}
	out, err := withRuntimes(sbom, ReadRuntimes([]string{"node@24.24.0"}))
	if err != nil {
		t.Fatal(err)
	}
	var bom struct {
		SpecVersion  string
		Components   []struct{ Name, Purl string }
		Dependencies []any
	}
	if err := json.Unmarshal(out, &bom); err != nil {
		t.Fatal(err)
	}
	if bom.SpecVersion != "1.6" || len(bom.Dependencies) != 1 || len(bom.Components) != 2 || bom.Components[1].Purl != "pkg:bitnami/node@24.24.0" {
		t.Errorf("got %s", out)
	}
}

// The fixed versions are ones the advisories really name.
func TestWhatFixesARuntime(t *testing.T) {
	const javaFixes = "1.8.513-9-0, 11.0.33-1115-0, 17.0.21-35-0, 21.0.13-1115-0, 21.0.13-35-0, 25.0.5-1115-0"
	for name, c := range map[string]struct {
		runtime, fixed string
		wantFixed      string // Empty when it isn't a finding
		origin         string
	}{
		"a newer patch release":          {"node@22.10.0", "20.20.0, 22.22.0, 24.13.0", "22.22.0", OriginRuntime},
		"a newer minor of the same line": {"node@24.1.0", "20.20.0, 24.13.0", "24.13.0", OriginRuntime},
		"the nearest of two":             {"nginx@1.31.2", "1.30.7, 1.31.9, 1.31.4", "1.31.4", OriginRuntime},
		"another line only":              {"python@3.13.18", "3.16.0", "3.16.0", OriginLibrary},
		"an old line that gets no fixes": {"node@18.20.0", "22.22.0, 24.13.0", "22.22.0, 24.13.0", OriginLibrary},
		"no fix yet":                     {"node@24.24.0", "", "", OriginLibrary},
		"java before the fix":            {"java@21.0.12", javaFixes, "21.0.13", OriginRuntime},
		"java with the fix":              {"java@21.0.13.1", javaFixes, "-", ""},
		"java 8 before the fix":          {"java@1.8.0_492", javaFixes, "8.0.513", OriginRuntime},
		"java 8 with the fix":            {"java@1.8.0_513", javaFixes, "-", ""},
	} {
		r := ReadRuntimes([]string{c.runtime})
		if len(r) != 1 {
			t.Fatalf("%s: %s wasn't read", name, c.runtime)
		}
		report := fmt.Sprintf(`{"Results":[{"Class":"lang-pkgs","Type":"bitnami","Vulnerabilities":[{"VulnerabilityID":"CVE-1","PkgName":%q,"InstalledVersion":%q,"FixedVersion":%q,"Severity":"CRITICAL"}]}]}`,
			r[0].name, r[0].version, c.fixed)
		got, err := ParseReport([]byte(report), "", Brought{runtimes: r})
		if err != nil {
			t.Fatal(err)
		}
		if c.wantFixed == "-" {
			if len(got) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if len(got) == 1 && !IsRuntime(got[0].Package, got[0].Installed, got[0].Location) {
			t.Errorf("%s: not told apart from a package", name)
		}
		if len(got) != 1 || got[0].Fixed != c.wantFixed || got[0].Origin != c.origin || got[0].Location != r[0].String() || !strings.HasPrefix(got[0].Location, got[0].Package) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if IsRuntime("Node.js", "22.10.0", "workspace/x") || IsRuntime("node", "22.10.0", "Node.js 22.10.0") {
		t.Error("takes a package for a runtime")
	}
	// An image of Bitnami's own has such packages too. Nobody added those.
	got, err := ParseReport([]byte(`{"Results":[{"Target":"opt/bitnami","Class":"lang-pkgs","Type":"bitnami","Vulnerabilities":[{"VulnerabilityID":"CVE-1","PkgName":"node","InstalledVersion":"22.10.0","FixedVersion":"22.22.0","Severity":"HIGH"}]}]}`), "", Brought{})
	if err != nil || len(got) != 1 || got[0].Origin != OriginLibrary || got[0].Package != "node" {
		t.Errorf("got %+v, %v", got, err)
	}
}

// A package that both the app and its runtime have takes a change to the app as well.
func TestTheCopyThatTakesMostToFixCounts(t *testing.T) {
	v := `"Vulnerabilities":[{"VulnerabilityID":"A","PkgName":"tar","InstalledVersion":"7.0.0","FixedVersion":"7.1.0","Severity":"HIGH"}]`
	for _, targets := range [][]string{
		{"layers/paketo-buildpacks_node-engine/node/lib/node_modules/npm/node_modules/tar/package.json", "workspace/node_modules/tar/package.json"},
		{"workspace/node_modules/tar/package.json", "layers/paketo-buildpacks_node-engine/node/lib/node_modules/npm/node_modules/tar/package.json"},
	} {
		got, err := ParseReport(fmt.Appendf(nil, `{"Results":[{"Target":%q,"Class":"lang-pkgs",%s},{"Target":%q,"Class":"lang-pkgs",%s}]}`, targets[0], v, targets[1], v), "", Brought{})
		if err != nil || len(got) != 1 || got[0].Origin != OriginLibrary {
			t.Errorf("%v: %+v, %v", targets, got, err)
		}
	}
}

// Python brings pip, which carries certifi inside itself: an old one there says nothing about
// the app. The paths are from a real image.
func TestWhatARuntimeCarriesInsideItself(t *testing.T) {
	const python, app, lists = "sha256:python", "sha256:app", "sha256:lists"
	component := func(name, layer, file string) string {
		props := fmt.Sprintf(`{"name":"aquasecurity:trivy:LayerDiffID","value":%q}`, layer)
		if file != "" {
			props += fmt.Sprintf(`,{"name":"aquasecurity:trivy:FilePath","value":%q}`, file)
		}
		return fmt.Sprintf(`{"type":"library","name":%q,"properties":[%s]}`, name, props)
	}
	brought, err := ReadBrought([]byte(`{"bomFormat":"CycloneDX","components":[`+strings.Join([]string{
		component("certifi", python, ""),
		component("pip", python, "layers/paketo-buildpacks_cpython/cpython/lib/python3.13/site-packages/pip-26.2.1.dist-info/METADATA"),
		component("flask", app, "layers/paketo-buildpacks_pip-install/packages/lib/python3.13/site-packages/flask-3.1.3.dist-info/METADATA"),
		component("flask", lists, ""),
	}, ",")+`]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for layer, want := range map[string]string{python: OriginRuntime, app: OriginLibrary, lists: OriginLibrary, "": OriginLibrary} {
		got, err := ParseReport(fmt.Appendf(nil, `{"Results":[{"Target":"Python","Class":"lang-pkgs","Type":"python-pkg","Vulnerabilities":[{"VulnerabilityID":"A","PkgName":"certifi","InstalledVersion":"1","FixedVersion":"2","Severity":"CRITICAL","Layer":{"DiffID":%q}}]}]}`, layer), "", brought)
		if err != nil || len(got) != 1 || got[0].Origin != want {
			t.Errorf("in layer %q: %+v, %v", layer, got, err)
		}
	}
}
