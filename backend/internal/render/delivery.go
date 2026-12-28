package render

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Delivery is what decides which versions reach an app: the tags it follows, the branch it
// builds and how, and the updates that come by themselves. None of it is rendered. A revision
// holds it so it's reviewed, discarded and deployed with the app's other settings; what the
// platform acts on are its own tables, which a deploy brings in line.
//
// A nil part, or no Delivery at all, says nothing: the app keeps what it has. Revisions from
// before these settings were part of them have none.
type Delivery struct {
	AutoDeploy  *AutoDeploy  `json:"autoDeploy,omitempty"`  // Only for apps that run an image
	Repo        *RepoBuild   `json:"repo,omitempty"`        // Only for apps built from a repo
	BaseUpdates *BaseUpdates `json:"baseUpdates,omitempty"` // Every app has them; only buildpacks use them
}

// AutoDeploy is the policy an app follows its image's newer tags with.
type AutoDeploy struct {
	Enabled     bool   `json:"enabled"`
	Policy      string `json:"policy,omitempty"`
	SemverLevel string `json:"semverLevel,omitempty"`
	Prerelease  string `json:"prerelease,omitempty"`
	TagFilter   string `json:"tagFilter,omitempty"`
	DeployNow   bool   `json:"deployNow,omitempty"`
}

// RepoBuild is what a repo app builds, and how.
type RepoBuild struct {
	Branch    string `json:"branch"`
	WaitForCI bool   `json:"waitForCi"`
	RepoBuildOptions
}

// RepoBuildOptions are the settings that change what a build of the same commit makes.
type RepoBuildOptions struct {
	Builder    string            `json:"builder"`
	Dockerfile string            `json:"dockerfile"`
	Context    string            `json:"context"`
	Target     string            `json:"target,omitempty"`
	BuildArgs  map[string]string `json:"buildArgs,omitempty"`
	Static     *StaticBuild      `json:"static,omitempty"`
}

// StaticBuild is a site a script builds and a web server serves.
type StaticBuild struct {
	Script string `json:"script"`
	Output string `json:"output"`
}

// BaseUpdates choose when an app gets newer OS packages and runtimes by itself.
type BaseUpdates struct {
	Mode    string `json:"mode"`
	Rebuild bool   `json:"rebuild"`
}

// Clone copies it, so changing the copy leaves the original alone.
func (d *Delivery) Clone() *Delivery {
	if d == nil {
		return nil
	}
	out := &Delivery{}
	if d.AutoDeploy != nil {
		v := *d.AutoDeploy
		out.AutoDeploy = &v
	}
	if d.Repo != nil {
		v := *d.Repo
		v.BuildArgs = maps.Clone(v.BuildArgs)
		if v.Static != nil {
			st := *v.Static
			v.Static = &st
		}
		out.Repo = &v
	}
	if d.BaseUpdates != nil {
		v := *d.BaseUpdates
		out.BaseUpdates = &v
	}
	return out
}

// Same tells whether two sets of options build the same thing.
func (o RepoBuildOptions) Same(b RepoBuildOptions) bool {
	return o.Builder == b.Builder && o.Dockerfile == b.Dockerfile && o.Context == b.Context && o.Target == b.Target && maps.Equal(o.BuildArgs, b.BuildArgs) &&
		(o.Static == nil) == (b.Static == nil) && (o.Static == nil || *o.Static == *b.Static)
}

// Summary is how the change list shows an auto-deploy policy.
func (a *AutoDeploy) Summary() string {
	if a == nil || !a.Enabled {
		return "off"
	}
	var parts []string
	switch a.Policy {
	case "semver":
		parts = append(parts, "version numbers up to "+a.SemverLevel)
		if a.Prerelease != "" {
			parts = append(parts, "pre-releases "+a.Prerelease)
		}
	default:
		parts = append(parts, a.Policy+" order")
	}
	if a.TagFilter != "" {
		parts = append(parts, "tags matching "+a.TagFilter)
	}
	if a.DeployNow {
		parts = append(parts, "deployed right away")
	} else {
		parts = append(parts, "added as a change")
	}
	return strings.Join(parts, ", ")
}

// Summary is how the change list shows build options, next to the ones they replace or are
// replaced by. Build args show by name only, since a value can be anything: when just the
// value differs, the newer side says so.
func (o RepoBuildOptions) Summary(other *RepoBuildOptions, newer bool) string {
	if o.Builder == BuilderBuildpacks {
		parts := []string{"Buildpacks", "folder " + o.Context}
		if o.Static != nil {
			parts = append(parts, fmt.Sprintf("static site from %s, script %s", o.Static.Output, o.Static.Script))
		}
		return strings.Join(append(parts, o.args(other, newer)...), ", ")
	}
	parts := []string{o.Dockerfile, "folder " + o.Context}
	if o.Target != "" {
		parts = append(parts, "target "+o.Target)
	}
	return strings.Join(append(parts, o.args(other, newer)...), ", ")
}

func (o RepoBuildOptions) args(other *RepoBuildOptions, newer bool) []string {
	out := []string{}
	for _, name := range slices.Sorted(maps.Keys(o.BuildArgs)) {
		text := "build arg " + name
		if other != nil && newer {
			if was, ok := other.BuildArgs[name]; ok && was != o.BuildArgs[name] {
				text += " (new value)"
			}
		}
		out = append(out, text)
	}
	return out
}
