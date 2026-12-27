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
	Origin    string // OriginOS, OriginLibrary or OriginHelper
}

// Where a finding's package comes from, which decides what fixes it.
const (
	OriginOS      = "os"
	OriginLibrary = "library"
	// OriginHelper is a program a buildpack adds beside the app, such as the one that loads
	// certificates. Only a newer buildpack fixes it.
	OriginHelper = "helper"
)

// appLayer matches the layers that hold what the app's own files asked for, such as its npm
// packages, rather than what the buildpack brought. The package lists buildpacks leave in the
// image name the same layers.
var appLayer = regexp.MustCompile(`^layers/(sbom/launch/)?[^/]+[_-](install|build|publish|execute|update|cargo|maven|gradle|executable-jar|spring-boot|dist-zip)/`)

// FromBuildpack tells whether a library in an image that buildpacks made came with the
// language's runtime, such as the npm that Node brings, rather than from the app. Building
// the app again with a newer buildpack fixes it; changing the app doesn't.
func FromBuildpack(pkg, location string) bool {
	location = strings.TrimPrefix(location, "/")
	if pkg == "stdlib" {
		return true // Go's own library, as new as the compiler the buildpack chose
	}
	return strings.HasPrefix(location, "layers/") && !appLayer.MatchString(location)
}

// helperPath matches the programs buildpacks add: a layer's own helper, what it runs before
// the app starts, the launcher, and the package lists that describe them. The app's files and
// its runtime live elsewhere.
var helperPath = regexp.MustCompile(`^/?(layers/[^/]+/(helper/helper|[^/]+/exec\.d/[^/]+)|cnb/(lifecycle|process)/[^/]+|layers/sbom/launch/(buildpacksio_lifecycle|[^/]+/helper)/.+)$`)

func origin(class, location string) string {
	switch {
	case class == "os-pkgs":
		return OriginOS
	case helperPath.MatchString(location):
		return OriginHelper
	}
	return OriginLibrary
}

// Key identifies a finding within one image.
func (f Finding) Key() string { return f.RuleID + "|" + f.Package + "|" + f.Installed }

// ParseReport reads `trivy sbom --format json` output for the SBOM at sbomPath. A
// vulnerability reported for the same package in several places counts once, keeping the
// first place, except that the app's own copy comes before a buildpack helper's: the gate
// leaves helpers out, and must not leave the app's out with them.
func ParseReport(raw []byte, sbomPath string) ([]Finding, error) {
	var report struct {
		Results []struct {
			Target          string `json:"Target"`
			Class           string `json:"Class"`
			Vulnerabilities []struct {
				VulnerabilityID  string `json:"VulnerabilityID"`
				PkgName          string `json:"PkgName"`
				PkgPath          string `json:"PkgPath"`
				InstalledVersion string `json:"InstalledVersion"`
				FixedVersion     string `json:"FixedVersion"`
				Severity         string `json:"Severity"`
				Title            string `json:"Title"`
				PrimaryURL       string `json:"PrimaryURL"`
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
				Severity: sev, Title: clip(v.Title, 500), Location: clip(loc, 500), URL: clip(url, 500), Origin: origin(r.Class, loc)}
			if i, ok := seen[f.Key()]; ok {
				if out[i].Origin == OriginHelper && f.Origin != OriginHelper {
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
