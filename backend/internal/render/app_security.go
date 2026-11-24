package render

import (
	"fmt"
	"strings"
)

// MinAppID is the lowest user or group ID an app may set. Lower IDs belong to the
// system accounts of most images.
const MinAppID = 100

// AppSecurity is what an app may change about its workload security. Everything else
// uses the locked-down defaults of SecuritySpec's zero value.
type AppSecurity struct {
	User    *int64 `json:"user,omitempty"`
	Group   *int64 `json:"group,omitempty"`
	FSGroup *int64 `json:"fsGroup,omitempty"`
	// ReadOnlyRootFilesystem leaves the app only /tmp to write to.
	ReadOnlyRootFilesystem bool `json:"readOnlyRootFilesystem,omitempty"`
}

func (a AppSecurity) validate() error {
	for _, f := range []struct {
		name string
		v    *int64
	}{{"user", a.User}, {"group", a.Group}, {"filesystem group", a.FSGroup}} {
		if f.v != nil && (*f.v < MinAppID || *f.v > 2147483647) {
			return fmt.Errorf("the %s ID must be at least %d", f.name, MinAppID)
		}
	}
	return nil
}

// Effective is the workload security the app runs with: the defaults plus its overrides.
func (a AppSecurity) Effective() SecuritySpec {
	sec := SecuritySpec{RunAsUser: a.User, RunAsGroup: a.Group, FSGroup: a.FSGroup, ReadOnlyRootFilesystem: a.ReadOnlyRootFilesystem}
	sec.normalize()
	return sec
}

// Summary is how the change list shows the overrides.
func (a AppSecurity) Summary() string {
	parts := []string{}
	for _, f := range []struct {
		label string
		v     *int64
	}{{"user", a.User}, {"group", a.Group}, {"fs group", a.FSGroup}} {
		if f.v != nil {
			parts = append(parts, fmt.Sprintf("%s %d", f.label, *f.v))
		}
	}
	if a.ReadOnlyRootFilesystem {
		parts = append(parts, "read-only root filesystem")
	}
	if len(parts) == 0 {
		return "Defaults"
	}
	return strings.Join(parts, ", ")
}
