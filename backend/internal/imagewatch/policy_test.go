package imagewatch

import (
	"slices"
	"testing"
)

func TestPick(t *testing.T) {
	semverTags := []string{"latest", "1.4.1", "1.4.2", "1.4.9", "1.5.0", "1.9.0", "2.0.0", "1.9.1-rc.1", "2.1.0-alpha", "v1.10.0-preview.abc123", "nope"}
	cases := []struct {
		name    string
		policy  Policy
		current string
		tags    []string
		want    string // Empty when nothing should be picked
	}{
		{"patch stays on minor", Policy{Kind: Semver, Level: Patch}, "1.4.2", semverTags, "1.4.9"},
		{"minor stays on major", Policy{Kind: Semver, Level: Minor}, "1.4.2", semverTags, "1.9.0"},
		{"major takes anything newer", Policy{Kind: Semver, Level: Major}, "1.4.2", semverTags, "2.0.0"},
		{"already newest", Policy{Kind: Semver, Level: Patch}, "1.4.9", semverTags, ""},
		{"rc channel", Policy{Kind: Semver, Level: Minor, Prerelease: "rc.*"}, "1.9.0", semverTags, "1.9.1-rc.1"},
		{"preview channel with v prefix", Policy{Kind: Semver, Level: Minor, Prerelease: "preview.*"}, "1.9.0", semverTags, "v1.10.0-preview.abc123"},
		{"alpha channel", Policy{Kind: Semver, Level: Major, Prerelease: "alpha*"}, "2.0.0", semverTags, "2.1.0-alpha"},
		{"stable beats its own rc", Policy{Kind: Semver, Level: Patch, Prerelease: "rc.*"}, "1.4.2-rc.1", []string{"1.4.2-rc.1", "1.4.2"}, "1.4.2"},
		{"semver with filter", Policy{Kind: Semver, Level: Major, Filter: `^1\.`}, "1.4.2", semverTags, "1.9.0"},
		{"numeric beats string order", Policy{Kind: Numeric}, "99", []string{"98", "99", "120", "latest", "1a"}, "120"},
		{"alphabetical", Policy{Kind: Alphabetical, Filter: `^main-`}, "main-20261101", []string{"main-20261101", "main-20261115", "dev-20261120", "latest"}, "main-20261115"},
		{"numeric capture group", Policy{Kind: Numeric, Filter: `^build-(\d+)-[0-9a-f]+$`}, "build-9-abc", []string{"build-9-abc", "build-10-def", "build-x-ff", "other-50-aa"}, "build-10-def"},
		{"alphabetical capture group", Policy{Kind: Alphabetical, Filter: `^[0-9a-f]{7}-(\d{8})$`}, "abc1234-20261101", []string{"fff9999-20261020", "0001111-20261110"}, "0001111-20261110"},
		{"numeric leading zeros", Policy{Kind: Numeric}, "007", []string{"007", "08", "0010"}, "0010"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := c.policy.Validate(); err != nil {
				t.Fatal(err)
			}
			if err := c.policy.Check(c.current); err != nil {
				t.Fatal(err)
			}
			got, ok := c.policy.Pick(c.current, c.tags)
			if c.want == "" {
				if ok {
					t.Fatalf("picked %q, want nothing", got)
				}
				return
			}
			if !ok || got != c.want {
				t.Fatalf("picked %q (%v), want %q", got, ok, c.want)
			}
		})
	}
}

func TestRank(t *testing.T) {
	p := Policy{Kind: Semver, Level: Minor}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	got := p.Rank("1.4.2", []string{"1.4.1", "2.0.0", "1.9.0", "1.4.2", "1.5.0-rc.1", "latest"})
	want := []string{"1.9.0", "1.4.2", "1.4.1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestCheck(t *testing.T) {
	cases := []struct {
		policy  Policy
		current string
	}{
		{Policy{Kind: Semver, Level: Minor}, "latest"},
		{Policy{Kind: Semver, Level: Minor, Filter: `^2\.`}, "1.4.2"},
		{Policy{Kind: Numeric}, "abc123"},
		{Policy{Kind: Numeric, Filter: `^build-(\w+)$`}, "build-x"},
		{Policy{Kind: Alphabetical, Filter: `^main-`}, "dev-1"},
	}
	for _, c := range cases {
		if err := c.policy.Validate(); err != nil {
			t.Fatal(err)
		}
		if err := c.policy.Check(c.current); err == nil {
			t.Errorf("%+v accepted current tag %q", c.policy, c.current)
		}
	}
}

func TestValidate(t *testing.T) {
	bad := []Policy{
		{Kind: "newest"},
		{Kind: Semver},
		{Kind: Semver, Level: "huge"},
		{Kind: Semver, Level: Minor, Prerelease: "rc["},
		{Kind: Alphabetical, Filter: "(unclosed"},
	}
	for _, p := range bad {
		if err := p.Validate(); err == nil {
			t.Errorf("%+v is valid, want an error", p)
		}
	}
}

func TestSplitImage(t *testing.T) {
	cases := []struct{ image, repo, tag string }{
		{"nginx:1.25", "nginx", "1.25"},
		{"ghcr.io/acme/checkout:1.4.2", "ghcr.io/acme/checkout", "1.4.2"},
		{"localhost:5000/demo:1.0.0", "localhost:5000/demo", "1.0.0"},
	}
	for _, c := range cases {
		repo, tag, err := SplitImage(c.image)
		if err != nil || repo != c.repo || tag != c.tag {
			t.Errorf("SplitImage(%q) = %q, %q, %v", c.image, repo, tag, err)
		}
	}
	for _, image := range []string{"nginx", "localhost:5000/demo", "nginx@sha256:abc"} {
		if _, _, err := SplitImage(image); err == nil {
			t.Errorf("SplitImage(%q) accepted it", image)
		}
	}
}
