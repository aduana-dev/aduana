// Package imagewatch decides which of an image's tags an app should move to. It knows
// nothing about apps or the database; the API's watcher feeds it tags from the registry.
package imagewatch

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// Policy kinds.
const (
	Semver       = "semver"
	Alphabetical = "alphabetical"
	Numeric      = "numeric"
)

// Semver levels: how far from the current version a new tag may be.
const (
	Patch = "patch" // Same major and minor: 1.4.2 → 1.4.9
	Minor = "minor" // Same major: 1.4.2 → 1.9.0
	Major = "major" // Anything newer: 1.4.2 → 2.0.0
)

const maxPatternLen = 200

// Policy is how an app picks the tag to move to.
type Policy struct {
	Kind  string // Semver, Alphabetical or Numeric
	Level string // For Semver
	// Prerelease is a glob on the part after "-", such as "rc.*" or "preview.*". Empty
	// leaves pre-releases out, so only stable versions are picked.
	Prerelease string
	// Filter is an RE2 pattern a tag must match. Its first capture group, if it has one,
	// is what Alphabetical and Numeric compare instead of the whole tag.
	Filter string

	filter *regexp.Regexp
}

// Validate checks the policy on its own and prepares it for use.
func (p *Policy) Validate() error {
	switch p.Kind {
	case Semver:
		switch p.Level {
		case Patch, Minor, Major:
		default:
			return errors.New("choose patch, minor, or major updates")
		}
		if len(p.Prerelease) > maxPatternLen {
			return fmt.Errorf("keep the pre-release pattern under %d characters", maxPatternLen)
		}
		if _, err := path.Match(p.Prerelease, ""); err != nil {
			return errors.New("the pre-release pattern isn't valid. Use * as a wildcard, as in rc.*")
		}
	case Alphabetical, Numeric:
		p.Level, p.Prerelease = "", ""
	default:
		return errors.New("choose semver, alphabetical, or numeric ordering")
	}
	p.filter = nil
	if p.Filter != "" {
		if len(p.Filter) > maxPatternLen {
			return fmt.Errorf("keep the tag filter under %d characters", maxPatternLen)
		}
		re, err := regexp.Compile(p.Filter)
		if err != nil {
			return fmt.Errorf("the tag filter isn't a valid regular expression: %s", strings.TrimPrefix(err.Error(), "error parsing regexp: "))
		}
		p.filter = re
	}
	return nil
}

// SplitImage separates an image reference into the repository, as written, and its tag.
func SplitImage(image string) (repo, tag string, err error) {
	if strings.Contains(image, "@") {
		return "", "", errors.New("the image is pinned by digest. Use a tag, such as :1.4.2, to follow new versions")
	}
	slash := strings.LastIndex(image, "/")
	if i := strings.LastIndex(image, ":"); i > slash {
		return image[:i], image[i+1:], nil
	}
	return "", "", errors.New("the image has no tag. Add one, such as :1.4.2, to follow new versions")
}

// key is what a tag is compared by, or false when the tag doesn't fit the policy at all.
func (p *Policy) key(tag string) (string, bool) {
	k := tag
	if p.filter != nil {
		m := p.filter.FindStringSubmatch(tag)
		if m == nil {
			return "", false
		}
		if len(m) > 1 {
			k = m[1]
		}
	}
	switch p.Kind {
	case Semver:
		v := canonical(tag)
		if !semver.IsValid(v) {
			return "", false
		}
		return v, true
	case Numeric:
		if k == "" || strings.Trim(k, "0123456789") != "" {
			return "", false
		}
		return k, true
	}
	return k, true
}

func canonical(tag string) string {
	if strings.HasPrefix(tag, "v") {
		return tag
	}
	return "v" + tag
}

// Check says whether the current tag fits the policy, since new tags are found relative to it.
func (p *Policy) Check(current string) error {
	if p.filter != nil && !p.filter.MatchString(current) {
		return fmt.Errorf("the current tag %q doesn't match the tag filter", current)
	}
	if _, ok := p.key(current); ok {
		return nil
	}
	switch p.Kind {
	case Semver:
		return fmt.Errorf("the current tag %q isn't a version like 1.4.2", current)
	case Numeric:
		if p.filter != nil && p.filter.NumSubexp() > 0 {
			return fmt.Errorf("the part of %q the tag filter captures isn't a number", current)
		}
		return fmt.Errorf("the current tag %q isn't a number", current)
	}
	return fmt.Errorf("the current tag %q doesn't fit the policy", current)
}

// compare orders two keys of this policy.
func (p *Policy) compare(a, b string) int {
	switch p.Kind {
	case Semver:
		return semver.Compare(a, b)
	case Numeric:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if len(a) != len(b) {
			return len(a) - len(b)
		}
	}
	return strings.Compare(a, b)
}

// eligible says whether a semver candidate is within the level and pre-release rules.
func (p *Policy) eligible(current, candidate string) bool {
	if p.Kind != Semver {
		return true
	}
	if pre := semver.Prerelease(candidate); pre != "" {
		if p.Prerelease == "" {
			return false
		}
		if ok, _ := path.Match(p.Prerelease, pre[1:]); !ok {
			return false
		}
	}
	switch p.Level {
	case Patch:
		return semver.MajorMinor(candidate) == semver.MajorMinor(current)
	case Minor:
		return semver.Major(candidate) == semver.Major(current)
	}
	return true
}

// Rank lists the tags this policy may move to from current, newest first. It includes the
// current tag and older ones, so people can see what the policy matches.
func (p *Policy) Rank(current string, tags []string) []string {
	cur, ok := p.key(current)
	if !ok {
		return nil
	}
	type ranked struct{ tag, key string }
	var out []ranked
	for _, t := range tags {
		k, ok := p.key(t)
		if !ok || !p.eligible(cur, k) {
			continue
		}
		out = append(out, ranked{t, k})
	}
	slices.SortStableFunc(out, func(a, b ranked) int {
		if c := p.compare(b.key, a.key); c != 0 {
			return c
		}
		return strings.Compare(b.tag, a.tag)
	})
	tagsOut := make([]string, len(out))
	for i, r := range out {
		tagsOut[i] = r.tag
	}
	return tagsOut
}

// Newer says whether candidate comes after current under this policy.
func (p *Policy) Newer(current, candidate string) bool {
	cur, ok := p.key(current)
	if !ok {
		return false
	}
	k, ok := p.key(candidate)
	return ok && p.eligible(cur, k) && p.compare(k, cur) > 0
}

// Pick returns the newest tag after current, or false when there is none.
func (p *Policy) Pick(current string, tags []string) (string, bool) {
	for _, t := range p.Rank(current, tags) {
		if p.Newer(current, t) {
			return t, true
		}
		break // Ranked newest first, so nothing after this is newer either.
	}
	return "", false
}
