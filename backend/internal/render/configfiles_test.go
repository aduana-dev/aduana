package render

import (
	"strings"
	"testing"
)

func withFiles(files ...ConfigFile) func(*App) {
	return func(a *App) {
		a.Spec.ConfigFiles = files
		a.Spec.Normalize()
	}
}

func TestConfigFilesMountReadOnlyFromTheirOwnConfigMap(t *testing.T) {
	a := app(withFiles(ConfigFile{Path: "/etc/nginx/conf.d//default.conf", Content: "server {}\r\n"}, ConfigFile{Path: "/app/config.yaml", Content: "a: 1\n"}))
	if err := a.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
	a.Spec.Security = SecuritySpec{ReadOnlyRootFilesystem: true}
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	all := decodeAll(t, p.Manifests)
	cm := all["ConfigMap/checkout.files"]
	if cm == nil {
		t.Fatalf("no files ConfigMap: %v", keysOf(all))
	}
	data := cm["data"].(map[string]any)
	if data["0-default.conf"] != "server {}\n" || data["1-config.yaml"] != "a: 1\n" {
		t.Fatalf("data: %v", data)
	}
	pod := all["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	mounts := pod["containers"].([]any)[0].(map[string]any)["volumeMounts"].([]any)
	if len(mounts) != 3 { // /tmp of the read-only root, and both files
		t.Fatalf("mounts: %v", mounts)
	}
	m := mounts[1].(map[string]any)
	if m["mountPath"] != "/etc/nginx/conf.d/default.conf" || m["subPath"] != "0-default.conf" || m["readOnly"] != true || m["name"] != configFilesVolume {
		t.Fatalf("mount: %v", m)
	}
	vols := pod["volumes"].([]any)
	if len(vols) != 2 || vols[1].(map[string]any)["configMap"].(map[string]any)["name"] != "checkout.files" {
		t.Fatalf("volumes: %v", vols)
	}
}

func TestEditingAConfigFileRollsTheApp(t *testing.T) {
	hash := func(content string) string {
		p, err := EnvironmentBundle(env, []App{app(withFiles(ConfigFile{Path: "/etc/app.conf", Content: content}))}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		tpl := decodeAll(t, p.Manifests)["Deployment/checkout"]["spec"].(map[string]any)["template"].(map[string]any)
		return tpl["metadata"].(map[string]any)["annotations"].(map[string]any)["aduana.io/config-hash"].(string)
	}
	if hash("a") == hash("b") {
		t.Fatal("editing a file's content must change the config hash")
	}
	if hash("a") != hash("a") {
		t.Fatal("the hash must be stable")
	}
}

func TestBlueGreenSlotsHaveTheirOwnFiles(t *testing.T) {
	a := app()
	blue, green := a.Spec, a.Spec
	blue.ConfigFiles = []ConfigFile{{Path: "/etc/app.conf", Content: "old"}}
	green.ConfigFiles = []ConfigFile{{Path: "/etc/app.conf", Content: "new"}}
	a.Workloads = []Workload{{Slot: SlotBlue, Spec: blue, Image: a.Image}, {Slot: SlotGreen, Spec: green, Image: a.Image}}
	a.ServeSlot = SlotBlue
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	all := decodeAll(t, p.Manifests)
	if all["ConfigMap/checkout-blue.files"]["data"].(map[string]any)["0-app.conf"] != "old" || all["ConfigMap/checkout-green.files"]["data"].(map[string]any)["0-app.conf"] != "new" {
		t.Fatalf("slot files: %v", keysOf(all))
	}
}

func TestConfigFileValidation(t *testing.T) {
	cases := []struct {
		name  string
		files []ConfigFile
		vol   *Volume
		want  string
	}{
		{"relative", []ConfigFile{{Path: "etc/app.conf"}}, nil, "full path"},
		{"root", []ConfigFile{{Path: "/"}}, nil, "isn't a file path"},
		{"proc", []ConfigFile{{Path: "/proc/x"}}, nil, "under /proc"},
		{"twice", []ConfigFile{{Path: "/a/b"}, {Path: "/a//b/"}}, nil, "two config files"},
		{"folder", []ConfigFile{{Path: "/a/b"}, {Path: "/a/b/c"}}, nil, "would be a folder"},
		{"in volume", []ConfigFile{{Path: "/data/app.conf"}}, &Volume{Name: "data-abc123", MountPath: "/data", SizeGi: 1}, "inside the volume"},
		{"binary", []ConfigFile{{Path: "/a", Content: "\xff"}}, nil, "must be text"},
		{"too big", []ConfigFile{{Path: "/a", Content: strings.Repeat("x", MaxConfigFileBytes)}, {Path: "/b", Content: "x"}}, nil, "at most 256 KiB"},
	}
	for _, c := range cases {
		a := app(withFiles(c.files...))
		if c.vol != nil {
			a.Spec.Deploy = DeploySpec{Workload: WorkloadStateful}
			a.Spec.Volume = c.vol
			a.Spec.Normalize()
		}
		err := a.Spec.Validate(nil)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	ok := app(withFiles(ConfigFile{Path: "/etc/app/config.yaml", Content: "x: 1"}))
	if err := ok.Spec.Validate(nil); err != nil {
		t.Fatal(err)
	}
}

func keysOf(m map[string]map[string]any) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}
