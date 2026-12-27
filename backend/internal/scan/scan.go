// Package scan reads what Trivy produces: CycloneDX SBOMs from the agents' scan steps, and
// the vulnerability reports the backend makes from them with `trivy sbom`.
package scan

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// maxSBOM caps an SBOM once unzipped, so a small upload can't expand without limit.
const maxSBOM = 256 << 20

// Severities, most severe first.
var Severities = []string{"critical", "high", "medium", "low", "unknown"}

// Unzip returns a gzipped SBOM's JSON.
func Unzip(gz []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("not a gzipped SBOM: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxSBOM+1))
	if err != nil {
		return nil, fmt.Errorf("reading the SBOM: %w", err)
	}
	if len(raw) > maxSBOM {
		return nil, errors.New("the SBOM is too large")
	}
	return raw, nil
}

// Packages checks that raw is a CycloneDX SBOM and counts the packages it lists.
func Packages(raw []byte) (int, error) {
	var bom struct {
		BOMFormat  string            `json:"bomFormat"`
		Components []json.RawMessage `json:"components"`
	}
	if err := json.Unmarshal(raw, &bom); err != nil {
		return 0, fmt.Errorf("the SBOM isn't valid JSON: %w", err)
	}
	if bom.BOMFormat != "CycloneDX" {
		return 0, fmt.Errorf("the SBOM isn't CycloneDX (got %q)", bom.BOMFormat)
	}
	return len(bom.Components), nil
}

// Facts is what an SBOM says about an image beyond its vulnerabilities.
type Facts struct {
	OS         string   // Such as "debian 12.8", or empty when Trivy found no OS
	OSPackages []string // Names of the packages the OS's package manager installed, sorted
	Arch       string   // What the OS packages are built for, such as arm64; empty when unknown
	// OSVersions is each OS package's version, written as the scanner's reports write it.
	OSVersions map[string]string
}

// osPurls are the package URL types of OS package managers. A library that happens to share
// a name with an OS package, such as an npm package named bash, isn't one.
var osPurls = []string{"pkg:apk/", "pkg:deb/", "pkg:rpm/"}

var purlArch = regexp.MustCompile(`[?&]arch=([A-Za-z0-9_]+)`)

// ReadFacts reads an SBOM's OS and OS packages.
func ReadFacts(raw []byte) (Facts, error) {
	var bom struct {
		BOMFormat  string `json:"bomFormat"`
		Components []struct {
			Type    string `json:"type"`
			Name    string `json:"name"`
			Version string `json:"version"`
			Purl    string `json:"purl"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &bom); err != nil {
		return Facts{}, fmt.Errorf("the SBOM isn't valid JSON: %w", err)
	}
	if bom.BOMFormat != "CycloneDX" {
		return Facts{}, fmt.Errorf("the SBOM isn't CycloneDX (got %q)", bom.BOMFormat)
	}
	out := Facts{OSPackages: []string{}, OSVersions: map[string]string{}}
	for _, c := range bom.Components {
		switch {
		case c.Type == "operating-system" && out.OS == "":
			out.OS = strings.TrimSpace(c.Name + " " + c.Version)
		case slices.ContainsFunc(osPurls, func(p string) bool { return strings.HasPrefix(c.Purl, p) }):
			out.OSPackages = append(out.OSPackages, c.Name)
			out.OSVersions[c.Name] = c.Version
			if m := purlArch.FindStringSubmatch(c.Purl); out.Arch == "" && m != nil && m[1] != "all" && m[1] != "noarch" {
				out.Arch = m[1]
			}
		}
	}
	slices.Sort(out.OSPackages)
	out.OSPackages = slices.Compact(out.OSPackages)
	return out, nil
}

// Finding is one vulnerability in one installed package.
type Finding struct {
	RuleID    string
	Package   string
	Installed string
	Fixed     string
	Severity  string // One of Severities
	Title     string
	Location  string // The report target or the package's path in the image
	URL       string
	Origin    string // One of the Origin constants
}

// Where a finding's package comes from, which decides what fixes it.
const (
	OriginOS      = "os"
	OriginLibrary = "library"
	// OriginRuntime came with the language's runtime that buildpacks installed: the runtime
	// itself, or what it brings along, such as Node's own npm. Building the app again with
	// newer buildpacks fixes it; changing the app doesn't.
	OriginRuntime = "runtime"
	// OriginHelper is a program a buildpack adds beside the app, such as the one that loads
	// certificates. Only a newer buildpack fixes it.
	OriginHelper = "helper"
)

// runtimeFiles are the files that Paketo's runtimes bring along. They're named one by one, and
// anything else in a runtime's layer counts as the app's: an install script can put packages
// there too, as a plain npm install -g does, and the security gate passes over what only
// newer buildpacks can fix.
var runtimeFiles = regexp.MustCompile(`^layers/paketo-buildpacks_(?:` + strings.Join([]string{
	`node-engine/node/lib/node_modules/(?:npm|corepack)/.+`,
	`cpython/cpython/lib/python[0-9.]+/(?:test/.+|site-packages/(?:pip|setuptools)(?:/|-[^/]+\.dist-info/).+)`,
	// Ruby's own gems, and the ones it bundles.
	`mri/mri/lib/ruby/gems/[^/]+/specifications/(?:default/[^/]+|(?:` + rubyBundled + `)-[0-9][^/]*\.gemspec)`,
	`bundler/bundler/specifications/bundler-[0-9][^/]*\.gemspec`,
	`dotnet-core-(?:aspnet-)?runtime/[^/]+/shared/Microsoft\.(?:NETCore|AspNetCore)\.App/.+`,
	`php-start/php-start/bin/procmgr-binary`,
}, "|") + `)$`)

const rubyBundled = `abbrev|base64|benchmark|bigdecimal|csv|debug|drb|getoptlong|irb|logger|matrix|minitest|mutex_m|net-ftp|net-imap|net-pop|net-smtp|nkf|observer|ostruct|power_assert|prime|pstore|racc|rake|rbs|rdoc|readline|reline|repl_type_completor|resolv-replace|rexml|rinda|rss|syslog|test-unit|typeprof|win32ole`

// goApp matches the programs that buildpacks compile from the app's Go code, and the package
// lists of those.
var goApp = regexp.MustCompile(`^layers/(?:sbom/launch/)?paketo-buildpacks_go-build/targets/`)

// fromRuntime tells whether a library in an image that buildpacks made came with the
// language's runtime, such as the npm that Node brings, rather than from the app.
func fromRuntime(pkg, location string) bool {
	location = strings.TrimPrefix(location, "/")
	// Go's own library sits in the app, and is as new as the compiler the buildpack chose.
	return runtimeFiles.MatchString(location) || pkg == "stdlib" && goApp.MatchString(location)
}

// helperPath matches the programs buildpacks add: a layer's own helper, what it runs before
// the app starts, the launcher, and the package lists that describe them. The app's files and
// its runtime live elsewhere.
var helperPath = regexp.MustCompile(`^/?(layers/[^/]+/(helper/helper|[^/]+/exec\.d/[^/]+)|cnb/(lifecycle|process)/[^/]+|layers/sbom/launch/(buildpacksio_lifecycle|[^/]+/helper)/.+)$`)

// origin tells where a package comes from, given the class and type Trivy put it in.
func origin(class, kind, pkg, location string) string {
	switch {
	case class == "os-pkgs":
		return OriginOS
	case kind == "gobinary" && helperPath.MatchString(location): // They're all written in Go
		return OriginHelper
	case fromRuntime(pkg, location):
		return OriginRuntime
	}
	return OriginLibrary
}

// originRank says which copy of a package found in several places is told about: the one
// that takes the most to fix. The gate leaves helpers out, so the app's own copy must not
// be left out with one.
var originRank = map[string]int{OriginHelper: 0, OriginRuntime: 1, OriginLibrary: 2, OriginOS: 2}

// Key identifies a finding within one image.
func (f Finding) Key() string { return f.RuleID + "|" + f.Package + "|" + f.Installed }

// ParseReport reads `trivy sbom --format json` output for the SBOM at sbomPath. brought is what
// buildpacks are known to have put in the image. A vulnerability reported for the same package
// in several places counts once, in the first place with the highest originRank.
func ParseReport(raw []byte, sbomPath string, brought Brought) ([]Finding, error) {
	var report struct {
		Results []struct {
			Target          string `json:"Target"`
			Class           string `json:"Class"`
			Type            string `json:"Type"`
			Vulnerabilities []struct {
				VulnerabilityID  string `json:"VulnerabilityID"`
				PkgName          string `json:"PkgName"`
				PkgPath          string `json:"PkgPath"`
				InstalledVersion string `json:"InstalledVersion"`
				FixedVersion     string `json:"FixedVersion"`
				Severity         string `json:"Severity"`
				Title            string `json:"Title"`
				PrimaryURL       string `json:"PrimaryURL"`
				Layer            struct {
					DiffID string `json:"DiffID"`
				} `json:"Layer"`
			} `json:"Vulnerabilities"`
		} `json:"Results"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("the scanner's report isn't valid JSON: %w", err)
	}
	seen := map[string]int{}
	out := []Finding{}
	for _, r := range report.Results {
		for _, v := range r.Vulnerabilities {
			if v.VulnerabilityID == "" || v.PkgName == "" {
				continue
			}
			sev := strings.ToLower(v.Severity)
			if !slices.Contains(Severities, sev) {
				sev = "unknown"
			}
			loc := target(r.Target, sbomPath)
			if v.PkgPath != "" {
				loc = v.PkgPath
			}
			url := v.PrimaryURL
			if !strings.HasPrefix(url, "https://") {
				url = ""
			}
			f := Finding{RuleID: v.VulnerabilityID, Package: v.PkgName, Installed: v.InstalledVersion, Fixed: v.FixedVersion,
				Severity: sev, Title: clip(v.Title, 500), Location: clip(loc, 500), URL: clip(url, 500), Origin: origin(r.Class, r.Type, v.PkgName, loc)}
			if f.Origin == OriginLibrary && v.PkgPath == "" && brought.layers[v.Layer.DiffID] {
				f.Origin = OriginRuntime
			}
			if i := slices.IndexFunc(brought.runtimes, func(a Runtime) bool { return a.name == v.PkgName && a.version == v.InstalledVersion }); i >= 0 && r.Type == "bitnami" {
				var affected bool
				if f, affected = brought.runtimes[i].finding(f); !affected {
					continue
				}
			}
			if i, ok := seen[f.Key()]; ok {
				if originRank[f.Origin] > originRank[out[i].Origin] {
					out[i] = f
				}
				continue
			}
			seen[f.Key()] = len(out)
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b Finding) int {
		if d := slices.Index(Severities, a.Severity) - slices.Index(Severities, b.Severity); d != 0 {
			return d
		}
		return strings.Compare(a.Package, b.Package)
	})
	return out, nil
}

// target drops the SBOM's own path from a report target, which Trivy names OS packages
// after: "/tmp/x/sbom.cdx.json (alpine 3.18.0)" becomes "alpine 3.18.0".
func target(t, sbomPath string) string {
	if sbomPath == "" || !strings.HasPrefix(t, sbomPath) {
		return t
	}
	t = strings.TrimSpace(strings.TrimPrefix(t, sbomPath))
	return strings.TrimSuffix(strings.TrimPrefix(t, "("), ")")
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
