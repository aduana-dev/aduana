package scan

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Buildpacks unpack a language's runtime, such as Node, as plain files, and Trivy lists no
// package for it: its vulnerabilities would never show. Trivy's database does know them, in
// the advisories Bitnami publishes for the software in its images. So a build reports the
// runtimes it put in an image, and they are added to the image's package list under
// Bitnami's names before it's matched.

// Runtime is a language runtime or server in an image, such as Node 24.24.0.
type Runtime struct {
	name    string // Bitnami's name for it
	label   string // What people call it
	version string
	line    int // How many parts of a version name a release line, whose fixes a rebuild brings
}

// runtimes are what buildpacks install, by their name for it. Go and .NET aren't here: Trivy
// finds those by itself.
var runtimes = map[string]Runtime{
	"node":   {name: "node", label: "Node.js", line: 1},
	"java":   {name: "java", label: "Java", line: 1},
	"python": {name: "python", label: "Python", line: 2},
	"php":    {name: "php", label: "PHP", line: 2},
	"ruby":   {name: "ruby", label: "Ruby", line: 2},
	"nginx":  {name: "nginx", label: "nginx", line: 1},
	"httpd":  {name: "apache", label: "Apache HTTP Server", line: 2},
}

var runtimeEntry = regexp.MustCompile(`^([a-z0-9-]{1,40})@([0-9]{1,6}(?:\.[0-9]{1,6}){1,3})(?:[_+-][0-9A-Za-z.+_-]{0,40})?$`)

// javaEight is how Java 8 writes its versions: 1.8.0_513 is what others call 8.0.513.
var javaEight = regexp.MustCompile(`^java@1\.8\.0_([0-9]{1,6})`)

// ReadRuntimes reads the runtimes a build reported, as name@version, and leaves out what it
// doesn't know. The report comes from a cluster, so nothing else in it is used.
func ReadRuntimes(reported []string) []Runtime {
	var out []Runtime
	for _, entry := range reported {
		if m := javaEight.FindStringSubmatch(entry); m != nil {
			entry = "java@8.0." + m[1]
		}
		m := runtimeEntry.FindStringSubmatch(entry)
		if m == nil {
			continue
		}
		r, ok := runtimes[m[1]]
		if !ok {
			continue
		}
		// Vendors add a fourth number to Java's versions, which the advisories don't have.
		r.version = strings.Join(firstN(strings.Split(m[2], "."), 3), ".")
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// KnownRuntimes keeps the entries that ReadRuntimes understands, to store them.
func KnownRuntimes(reported []string) []string {
	out := []string{}
	for _, entry := range reported {
		if len(ReadRuntimes([]string{entry})) == 1 && !slices.Contains(out, entry) && len(out) < 20 {
			out = append(out, entry)
		}
	}
	return out
}

// Brought is what buildpacks put in an image rather than the app.
type Brought struct {
	runtimes []Runtime
	layers   map[string]bool // The image layers that hold a runtime and nothing of the app's
}

// ReadBrought tells what buildpacks brought from an image's package list and the runtimes its
// build reported. A runtime can bring packages that are listed without saying where they are,
// such as the ones pip carries inside itself. Those are known by their layer, since buildpacks
// put each runtime in one of its own.
func ReadBrought(sbom []byte, reported []string) (Brought, error) {
	var bom struct {
		Components []component `json:"components"`
	}
	if err := json.Unmarshal(sbom, &bom); err != nil {
		return Brought{}, fmt.Errorf("the SBOM isn't valid JSON: %w", err)
	}
	out := Brought{runtimes: ReadRuntimes(reported), layers: map[string]bool{}}
	for _, c := range bom.Components {
		layer, file := c.property("LayerDiffID"), c.property("FilePath")
		if layer == "" || file == "" {
			continue
		}
		mine, seen := out.layers[layer]
		out.layers[layer] = fromRuntime(c.Name, file) && (mine || !seen)
	}
	return out, nil
}

// AddTo adds the runtimes to the package list they were read with.
func (b Brought) AddTo(sbom []byte) ([]byte, error) { return withRuntimes(sbom, b.runtimes) }

func (r Runtime) String() string { return r.label + " " + r.version }

// IsRuntime tells whether a finding is about a runtime that was added to a package list,
// rather than about a package that has its name.
func IsRuntime(pkg, installed, location string) bool {
	for _, r := range runtimes {
		if r.label == pkg {
			r.version = installed
			return location == r.String()
		}
	}
	return false
}

// withRuntimes adds runtimes to a CycloneDX package list.
func withRuntimes(sbom []byte, add []Runtime) ([]byte, error) {
	if len(add) == 0 {
		return sbom, nil
	}
	var bom map[string]json.RawMessage
	if err := json.Unmarshal(sbom, &bom); err != nil {
		return nil, fmt.Errorf("the SBOM isn't valid JSON: %w", err)
	}
	var components []json.RawMessage
	if raw, ok := bom["components"]; ok {
		if err := json.Unmarshal(raw, &components); err != nil {
			return nil, fmt.Errorf("the SBOM's components can't be read: %w", err)
		}
	}
	for _, r := range add {
		purl := "pkg:bitnami/" + r.name + "@" + r.version
		c, err := json.Marshal(map[string]string{"bom-ref": purl, "type": "library", "name": r.name, "version": r.version, "purl": purl})
		if err != nil {
			return nil, err
		}
		components = append(components, c)
	}
	raw, err := json.Marshal(components)
	if err != nil {
		return nil, err
	}
	bom["components"] = raw
	return json.Marshal(bom)
}

// revision is what Bitnami adds to a version for its own builds of it: 21.0.13-1115-0.
var revision = regexp.MustCompile(`-[0-9].*$`)

// finding turns what was matched for a runtime into a finding. It reports false when the
// runtime has the fix after all: advisories can name a revision of the very version
// installed, which only Bitnami's own builds have.
func (r Runtime) finding(f Finding) (Finding, bool) {
	var fixes []string
	inLine := ""
	installed := numbers(r.version)
	for _, v := range strings.Split(f.Fixed, ",") {
		v = strings.TrimSpace(v)
		plain := revision.ReplaceAllString(v, "")
		n := numbers(plain)
		if r.name == "java" && len(n) >= 3 && n[0] == 1 && n[1] == 8 {
			n = []int{8, 0, n[2]}
			plain = fmt.Sprintf("8.0.%d", n[2])
		}
		if len(n) == 0 {
			continue
		}
		if slices.Equal(firstN(n, r.line), firstN(installed, r.line)) {
			if plain != v && slices.Compare(installed, n) >= 0 {
				return f, false
			}
			if slices.Compare(n, installed) > 0 && (inLine == "" || slices.Compare(n, numbers(inLine)) < 0) {
				inLine = plain
			}
		}
		if !slices.Contains(fixes, plain) {
			fixes = append(fixes, plain)
		}
	}
	f.Package, f.Location = r.label, r.String()
	if inLine != "" {
		f.Fixed, f.Origin = inLine, OriginRuntime
		return f, true
	}
	// Only another release line has the fix. The app chooses that one.
	f.Fixed, f.Origin = strings.Join(fixes, ", "), OriginLibrary
	return f, true
}

func firstN[T any](s []T, n int) []T { return s[:min(n, len(s))] }

// numbers are the parts of a version such as 24.24.0, or nil for one that has others.
func numbers(version string) []int {
	var out []int
	for _, part := range strings.Split(version, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}
