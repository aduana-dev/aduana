package build

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	agentv1 "aduana/proto/agent/v1"
)

func rebasePayload() *agentv1.RebasePayload {
	return &agentv1.RebasePayload{BuildId: "0b6f3a1e-5d2c-4f7a-9e1b-2c3d4e5f6a7b", FromImage: "reg.example.com/shop/api@sha256:aa", Image: "reg.example.com/shop/api:abc-rbb-1",
		BaseImage: "paketo/run@sha256:bb", ToolImage: "lifecycle@sha256:cc", InsecureRegistry: true}
}

// The rebaser is the only container, so it's the only one with the registry login, and it
// has no privileges, no Git token and no package logins.
func TestARebaseIsOneContainerWithoutPrivileges(t *testing.T) {
	j := rebaseJob("b", rebasePayload(), true, true)
	spec := j.Spec.Template.Spec
	if len(spec.InitContainers) != 0 || len(spec.Containers) != 1 {
		t.Fatalf("containers: %d and %d", len(spec.InitContainers), len(spec.Containers))
	}
	c := spec.Containers[0]
	if got := mountsOf(c); !slices.Equal(got, []string{"docker", "tmp", "ca"}) {
		t.Errorf("mounts: %v", got)
	}
	sc := c.SecurityContext
	if !*sc.RunAsNonRoot || *sc.RunAsUser == 0 || *sc.AllowPrivilegeEscalation || !*sc.ReadOnlyRootFilesystem || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		!slices.Equal(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) || *spec.AutomountServiceAccountToken {
		t.Errorf("security: %+v", sc)
	}
	if len(spec.ImagePullSecrets) != 1 || spec.ImagePullSecrets[0].Name != "b"+pullSuffix {
		t.Errorf("the tool's login isn't used: %v", spec.ImagePullSecrets)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if env["CNB_INSECURE_REGISTRIES"] != "reg.example.com" || env["CNB_USER_ID"] != "1001" || !strings.HasPrefix(env["SSL_CERT_DIR"], "/registry-ca:") {
		t.Errorf("variables: %v", env)
	}
}

// The tool refuses a base image from an address it doesn't know. Only the platform, which
// compares the OS versions, may tell it to go ahead.
func TestARebaseIsForcedOnlyWhenTheBaseWasChecked(t *testing.T) {
	p := rebasePayload()
	line := func() string {
		return strings.Join(rebaseJob("b", p, false, false).Spec.Template.Spec.Containers[0].Command, " ")
	}
	want := "/cnb/lifecycle/rebaser -report /dev/termination-log -previous-image reg.example.com/shop/api@sha256:aa -run-image paketo/run@sha256:bb reg.example.com/shop/api:abc-rbb-1"
	if got := line(); got != want {
		t.Errorf("command: %s", got)
	}
	p.BaseChecked = true
	if got := line(); !strings.Contains(got, "-force reg.example.com/") {
		t.Errorf("command: %s", got)
	}
}

// What lifecycle 0.21.32 writes.
func TestRebasedDigest(t *testing.T) {
	d := "sha256:9277c6b6b4e050c90816c394fa3969b30e5076752a88fd1a22e03b2ac45be5be"
	if got := rebasedDigest("[image]\n  tags = [\"reg/p/go:abc-r1\"]\n  digest = \"" + d + "\"\n  manifest-size = 2048\n"); got != d {
		t.Errorf("digest: %q", got)
	}
	if got := rebasedDigest("ERROR: failed to rebase"); got != "" {
		t.Errorf("digest from no report: %q", got)
	}
}
