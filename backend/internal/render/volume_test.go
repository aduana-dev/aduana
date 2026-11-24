package render

import (
	"slices"
	"strings"
	"testing"
)

func withVolume(v Volume) func(*App) {
	return func(a *App) {
		a.Spec.Deploy = DeploySpec{Workload: WorkloadStateful}
		a.Spec.Volume = &v
		a.Spec.Normalize()
	}
}

func TestVolumeRendersAClaimPerInstance(t *testing.T) {
	a := app(withVolume(Volume{Name: "data-abc123", MountPath: "/var/lib/rabbitmq/", SizeGi: 10}))
	if err := a.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	sts := decodeAll(t, p.Manifests)["StatefulSet/checkout"]
	spec := sts["spec"].(map[string]any)
	claims := spec["volumeClaimTemplates"].([]any)
	if len(claims) != 1 {
		t.Fatalf("claims: %v", claims)
	}
	claim := claims[0].(map[string]any)
	meta := claim["metadata"].(map[string]any)
	labels := meta["labels"].(map[string]any)
	if meta["name"] != "data-abc123" || labels[labelAppID] != a.ID || labels[labelVolume] != "data-abc123" || labels[labelScope] != env.ID {
		t.Fatalf("claim metadata: %v", meta)
	}
	if got := claim["spec"].(map[string]any)["resources"].(map[string]any)["requests"].(map[string]any)["storage"]; got != "10Gi" {
		t.Fatalf("size: %v", got)
	}
	if _, ok := spec["persistentVolumeClaimRetentionPolicy"]; ok {
		t.Fatal("claims must be kept with the default retention")
	}
	pod := spec["template"].(map[string]any)["spec"].(map[string]any)
	mount := pod["containers"].([]any)[0].(map[string]any)["volumeMounts"].([]any)
	if m := mount[len(mount)-1].(map[string]any); m["name"] != "data-abc123" || m["mountPath"] != "/var/lib/rabbitmq" {
		t.Fatalf("mount: %v", mount)
	}
	if sc := pod["securityContext"].(map[string]any); sc["fsGroup"] != float64(1000) || sc["fsGroupChangePolicy"] != "OnRootMismatch" {
		t.Fatalf("security context: %v", sc)
	}
	if !p.PruneClaims || !slices.Equal(p.KeepClaims, []string{a.ID + "/data-abc123"}) {
		t.Fatalf("keep claims: %v %v", p.PruneClaims, p.KeepClaims)
	}
}

func TestVolumeKeepsTheTmpMountOfAReadOnlyRoot(t *testing.T) {
	a := app(withVolume(Volume{Name: "data-abc123", MountPath: "/data", SizeGi: 1}))
	a.Spec.Security = SecuritySpec{ReadOnlyRootFilesystem: true}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	pod := decodeAll(t, p.Manifests)["StatefulSet/checkout"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if mounts := pod["containers"].([]any)[0].(map[string]any)["volumeMounts"].([]any); len(mounts) != 2 {
		t.Fatalf("mounts: %v", mounts)
	}
}

func TestRestorableAppsKeepTheirClaims(t *testing.T) {
	e := env
	e.RestorableApps = []string{"gone-1"}
	p, err := EnvironmentBundle(e, []App{app()}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.KeepClaims, []string{"gone-1/*"}) {
		t.Fatalf("keep claims: %v", p.KeepClaims)
	}
}

func TestVolumeValidation(t *testing.T) {
	for _, c := range []struct {
		v      Volume
		stless bool
		want   string
	}{
		{Volume{Name: "data-abc123", MountPath: "data", SizeGi: 5}, false, "mount path"},
		{Volume{Name: "data-abc123", MountPath: "/", SizeGi: 5}, false, "at /"},
		{Volume{Name: "data-abc123", MountPath: "/etc/app", SizeGi: 5}, false, "under /etc"},
		{Volume{Name: "data-abc123", MountPath: "/data", SizeGi: 101}, false, "between 1 and 100 Gi"},
		{Volume{Name: "", MountPath: "/data", SizeGi: 5}, false, "no name"},
		{Volume{Name: "data-abc123", MountPath: "/data", SizeGi: 5}, true, "runs as stateful"},
	} {
		s := AppSpec{Image: "nginx:1", Port: 8080, Volume: &c.v, Deploy: DeploySpec{Workload: WorkloadStateful}}
		if c.stless {
			s.Deploy = DeploySpec{}
		}
		s.Normalize()
		if err := s.Validate(nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: got %v, want %q", c.v, err, c.want)
		}
	}
	if err := CheckVolumeChange(&Volume{Name: "data-a", SizeGi: 10}, &Volume{Name: "data-a", SizeGi: 5}); err == nil {
		t.Error("a volume shrank")
	}
	if err := CheckVolumeChange(&Volume{Name: "data-a", SizeGi: 10}, &Volume{Name: "data-a", SizeGi: 20}); err != nil {
		t.Error(err)
	}
	if n := NewVolumeName(); !volumeNamePattern.MatchString(n) {
		t.Errorf("name %q", n)
	}
}
