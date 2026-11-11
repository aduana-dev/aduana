package render

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// SecuritySpec holds an app's workload security settings. The zero value is the
// locked-down default, so revisions saved before these settings existed render exactly as before.
type SecuritySpec struct {
	// RunAsRoot lets the container run as root. Off means runAsNonRoot.
	RunAsRoot  bool   `json:"runAsRoot"`
	RunAsUser  *int64 `json:"runAsUser,omitempty"`
	RunAsGroup *int64 `json:"runAsGroup,omitempty"`
	FSGroup    *int64 `json:"fsGroup,omitempty"`

	AllowPrivilegeEscalation bool `json:"allowPrivilegeEscalation"`
	Privileged               bool `json:"privileged"`
	ReadOnlyRootFilesystem   bool `json:"readOnlyRootFilesystem"`
	// AddCapabilities are added back after dropping ALL.
	AddCapabilities []string `json:"addCapabilities"`
	// SeccompProfile is RuntimeDefault or Unconfined.
	SeccompProfile string `json:"seccompProfile"`
	// AutomountServiceAccountToken mounts the Kubernetes API token into the pods.
	AutomountServiceAccountToken bool `json:"automountServiceAccountToken"`
}

const (
	SeccompRuntimeDefault = "RuntimeDefault"
	SeccompUnconfined     = "Unconfined"
)

// Capabilities that can be added to a container.
var knownCapabilities = map[string]bool{
	"AUDIT_WRITE": true, "CHOWN": true, "DAC_OVERRIDE": true, "FOWNER": true, "FSETID": true,
	"KILL": true, "MKNOD": true, "NET_BIND_SERVICE": true, "NET_RAW": true, "SETFCAP": true,
	"SETGID": true, "SETPCAP": true, "SETUID": true, "SYS_CHROOT": true, "NET_ADMIN": true,
	"SYS_ADMIN": true, "SYS_PTRACE": true, "SYS_TIME": true, "IPC_LOCK": true,
}

func (s *SecuritySpec) normalize() {
	if s.SeccompProfile == "" {
		s.SeccompProfile = SeccompRuntimeDefault
	}
	caps := []string{}
	seen := map[string]bool{}
	for _, c := range s.AddCapabilities {
		c = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")
		if c != "" && !seen[c] {
			seen[c] = true
			caps = append(caps, c)
		}
	}
	sort.Strings(caps)
	s.AddCapabilities = caps
}

// validate checks the settings against the restricted Pod Security Standard, which every
// environment namespace enforces. The cluster would reject pods that break it.
func (s *SecuritySpec) validate() error {
	const restricted = "the environment enforces the restricted Pod Security Standard, so "
	if s.Privileged {
		return errors.New(restricted + "privileged containers aren't allowed")
	}
	if s.RunAsRoot {
		return errors.New(restricted + "containers must run as non-root")
	}
	if s.AllowPrivilegeEscalation {
		return errors.New(restricted + "privilege escalation must stay off")
	}
	switch s.SeccompProfile {
	case "", SeccompRuntimeDefault:
	case SeccompUnconfined:
		return errors.New(restricted + "the seccomp profile must be RuntimeDefault")
	default:
		return errors.New("the seccomp profile must be RuntimeDefault or Unconfined")
	}
	for _, c := range s.AddCapabilities {
		if !knownCapabilities[c] {
			return fmt.Errorf("%q isn't a known capability", c)
		}
		if c != "NET_BIND_SERVICE" {
			return fmt.Errorf(restricted+"only NET_BIND_SERVICE can be added, not %s", c)
		}
	}
	for name, id := range map[string]*int64{"user": s.RunAsUser, "group": s.RunAsGroup, "filesystem group": s.FSGroup} {
		if id != nil && (*id < 0 || *id > 2147483647) {
			return fmt.Errorf("the %s ID must be between 0 and 2147483647", name)
		}
	}
	if s.RunAsUser != nil && *s.RunAsUser == 0 {
		return errors.New(restricted + "the user ID can't be 0 (root)")
	}
	return nil
}
