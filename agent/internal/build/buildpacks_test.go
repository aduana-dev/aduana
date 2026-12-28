package build

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	agentv1 "aduana/proto/agent/v1"
)

func buildpackPayload() *agentv1.BuildPayload {
	return &agentv1.BuildPayload{
		BuildId: "0b6f3a1e-5d2c-4f7a-9e1b-2c3d4e5f6a7b", Builder: builderBuildpacks, CloneUrl: "https://bb/a/b.git", Branch: "main", Commit: "abc",
		Image: "reg.example.com/shop/api:abc", InsecureRegistry: true, BuilderImage: "paketo/builder@sha256:aa", BaseImage: "paketo/run:latest",
		AddonImages: []string{"paketo/rust@sha256:bb"}, CacheImage: "reg.example.com/shop/api:cache-1", BuildContext: "services/api",
		TrivyImage: "trivy:1", BuildEnv: map[string]string{"PIP_INDEX_URL": "https://pkgs/simple"},
	}
}

func packageSecrets() map[string][]byte {
	return map[string][]byte{
		"git_token": []byte("git"), "registry_config": []byte("{}"), "pull_config": []byte(`{"auths":{}}`),
		"binding/npm/type": []byte("npmrc"), "binding/npm/.npmrc": []byte("login"), "env/TOKEN": []byte("t"), "netrc": []byte("machine"), "ca.pem": []byte("PEM"),
	}
}

func steps(t *testing.T) map[string]corev1.Container {
	t.Helper()
	p := buildpackPayload()
	_, items := packageItems(packageSecrets())
	j := buildpackJob("b", p, items, true)
	addScan(j, p, false)
	out := map[string]corev1.Container{}
	for _, c := range append(j.Spec.Template.Spec.InitContainers, j.Spec.Template.Spec.Containers...) {
		out[c.Name] = c
	}
	return out
}

func mountsOf(c corev1.Container) []string {
	var out []string
	for _, m := range c.VolumeMounts {
		out = append(out, m.Name)
	}
	return out
}

// The app's code runs in the build step, so the registry login, which can push to every
// project's images, must never be there. The steps with the login never see the app's
// package logins either.
func TestLoginsStayOutOfTheStepsThatRunAppCode(t *testing.T) {
	all := steps(t)
	if want := []string{"addons", "analyze", "build", "clone", "detect", "export", "prepare", "restore", scanStep}; !slices.Equal(sortedKeys(all), want) {
		t.Fatalf("steps: %v", sortedKeys(all))
	}
	for name, c := range all {
		mounts := mountsOf(c)
		login := name == "analyze" || name == "restore" || name == exportStep || name == scanStep
		if slices.Contains(mounts, "docker") != login {
			t.Errorf("%s: registry login mounted = %v, want %v", name, !login, login)
		}
		if slices.Contains(mounts, "packages") != (name == "prepare") {
			t.Errorf("%s: package logins mounted = %v", name, name != "prepare")
		}
		if slices.Contains(mounts, "platform") != (name == "prepare" || name == "detect" || name == "build") {
			t.Errorf("%s: sees the copied package logins: %v", name, mounts)
		}
		if slices.Contains(mounts, "creds") != (name == "clone") {
			t.Errorf("%s: Git token mounted", name)
		}
		// export builds on whatever image this file names, so the app's code must not write it.
		for _, m := range c.VolumeMounts {
			if m.Name == "analyzed" && m.ReadOnly == (name == "analyze" || name == "restore") {
				t.Errorf("%s: the file naming the base image is read-only = %v", name, m.ReadOnly)
			}
		}
		if slices.Contains(mounts, "analyzed") != slices.Contains([]string{"analyze", "detect", "restore", "build", exportStep}, name) {
			t.Errorf("%s: sees which base image was chosen: %v", name, mounts)
		}
		if slices.Contains(mounts, "pull") != (name == "addons") {
			t.Errorf("%s: download login mounted", name)
		}
	}
}

func TestBuildpackStepsHaveNoPrivileges(t *testing.T) {
	for name, c := range steps(t) {
		if name == scanStep {
			continue // The same step Dockerfile builds have.
		}
		sc := c.SecurityContext
		if sc == nil || !*sc.RunAsNonRoot || *sc.RunAsUser == 0 || *sc.AllowPrivilegeEscalation || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
			!slices.Equal(sc.Capabilities.Drop, []corev1.Capability{"ALL"}) {
			t.Errorf("%s: %+v", name, sc)
		}
	}
}

func TestBuildpackArguments(t *testing.T) {
	all := steps(t)
	has := func(name string, want ...string) {
		t.Helper()
		line := strings.Join(all[name].Command, "|")
		if !strings.Contains(line, strings.Join(want, "|")) {
			t.Errorf("%s: %q lacks %q", name, line, want)
		}
	}
	has("analyze", "-cache-image", "reg.example.com/shop/api:cache-1", "-run-image", "paketo/run:latest", "reg.example.com/shop/api:abc")
	has("restore", "-cache-image", "reg.example.com/shop/api:cache-1")
	has(exportStep, "-cache-image", "reg.example.com/shop/api:cache-1", "reg.example.com/shop/api:abc")
	has("addons", "paketo/rust@sha256:bb")
	has("prepare", "PIP_INDEX_URL=https://pkgs/simple")
	env := func(name, key string) string {
		for _, e := range all[name].Env {
			if e.Name == key {
				return e.Value
			}
		}
		return ""
	}
	if env("analyze", "CNB_INSECURE_REGISTRIES") != "reg.example.com" || env("build", "CONTEXT") != "services/api" || env("restore", "SSL_CERT_DIR") == "" {
		t.Error("the registry's settings or the source folder don't reach the steps")
	}
	if all["build"].ImagePullPolicy != corev1.PullIfNotPresent || pullPolicy("paketo/builder:latest") != corev1.PullAlways {
		t.Error("a node would keep an old builder, or download a pinned one each time")
	}
}

func sortedKeys(m map[string]corev1.Container) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// prep runs the real prepare script on a clone holding files.
func prep(t *testing.T, files, packages map[string]string, env []string, vars ...string) (dir, said string, ok bool) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir()) // The script compares real paths
	if err != nil {
		t.Fatal(err)
	}
	write := func(base string, m map[string]string) {
		for name, body := range m {
			p := filepath.Join(dir, base, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, d := range []string{"workspace", "platform", "meta"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("workspace", files)
	write("packages", packages)
	write("cnb/buildpacks", map[string]string{
		"paketo-buildpacks_nodejs/11.2.1/buildpack.toml":          compositeBuildpack,
		"paketo-buildpacks_npm-install/2.4.2/buildpack.toml":      "[buildpack]\n  id = \"paketo-buildpacks/npm-install\"\n",
		"paketo-buildpacks_node-run-script/2.3.66/buildpack.toml": "[buildpack]\n",
	})
	write("", map[string]string{"system.crt": "PUBLIC\n"})
	script := strings.NewReplacer("/workspace", dir+"/workspace", "/platform", dir+"/platform", "/packages", dir+"/packages", "/meta/", dir+"/meta/", "/extras", dir+"/extras", "/cnb/", dir+"/cnb/",
		"/dev/termination-log", dir+"/said", "/etc/ssl/certs/ca-certificates.crt", dir+"/system.crt").Replace(prepareScript)
	cmd := exec.Command("sh", append([]string{"-c", script, "prepare"}, vars...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	raw, _ := os.ReadFile(filepath.Join(dir, "said"))
	if err != nil && len(raw) == 0 {
		t.Fatalf("%v: %s", err, out)
	}
	return dir, string(raw), err == nil
}

func platformEnv(dir, name string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "platform", "env", name))
	if err != nil {
		return "(unset)"
	}
	return string(raw)
}

// The exported image holds the whole source folder, so a clone's history would ship with it.
func TestPrepareDropsTheGitHistory(t *testing.T) {
	dir, _, _ := prep(t, map[string]string{".git/config": "x", "main.go": "x"}, nil, nil)
	if _, err := os.Stat(filepath.Join(dir, "workspace", ".git")); !os.IsNotExist(err) {
		t.Fatal(".git is still there")
	}
	if _, err := os.Stat(filepath.Join(dir, "workspace", "main.go")); err != nil {
		t.Fatal("the app's files are gone")
	}
}

func TestPreparePassesLanguageVersions(t *testing.T) {
	pom := "<project><properties>\n  <java.version>21</java.version>\n</properties></project>"
	for name, c := range map[string]struct {
		files     map[string]string
		vars      []string
		key, want string
	}{
		"python minor":          {map[string]string{".python-version": "3.13\n"}, nil, "BP_CPYTHON_VERSION", "3.13.*"},
		"python patch":          {map[string]string{".python-version": "3.13.2"}, nil, "BP_CPYTHON_VERSION", "3.13.2"},
		"another interpreter":   {map[string]string{".python-version": "pypy3.10"}, nil, "BP_CPYTHON_VERSION", "(unset)"},
		"maven":                 {map[string]string{"pom.xml": pom}, nil, "BP_JVM_VERSION", "21"},
		"java file wins":        {map[string]string{"pom.xml": pom, ".java-version": "17"}, nil, "BP_JVM_VERSION", "17"},
		"the developer wins":    {map[string]string{"pom.xml": pom}, []string{"BP_JVM_VERSION=25"}, "BP_JVM_VERSION", "25"},
		"nothing says":          {map[string]string{"main.go": ""}, nil, "BP_JVM_VERSION", "(unset)"},
		"awkward value is kept": {nil, []string{"GREETING=a=b $(id) \"c\""}, "GREETING", `a=b $(id) "c"`},
	} {
		dir, _, _ := prep(t, c.files, nil, nil, c.vars...)
		if got := platformEnv(dir, c.key); got != c.want {
			t.Errorf("%s: %s = %q, want %q", name, c.key, got, c.want)
		}
	}
}

func TestPrepareExplainsWhyItStops(t *testing.T) {
	_, said, ok := prep(t, map[string]string{"main.go": ""}, nil, []string{"CONTEXT=services/api"})
	if ok || said != "The source folder services/api isn't in the repo." {
		t.Errorf("missing folder: ok=%v, said %q", ok, said)
	}
	if failure("prepare", said) != said || !strings.Contains(failure("detect", "exit 20"), "language") {
		t.Error("the person isn't told why")
	}
}

// Kubernetes adds hidden folders to a mounted Secret, and buildpacks refuse a folder of
// logins without a type.
func TestPrepareCopiesPackageLogins(t *testing.T) {
	dir, _, _ := prep(t, map[string]string{"package.json": "{}"}, map[string]string{
		"binding/npm/type": "npmrc", "binding/npm/.npmrc": "//pkgs/:_auth=x\n", "..data/binding/npm/type": "npmrc",
		"env/CARGO_REGISTRIES_ACME_TOKEN": "Basic x", "netrc": "machine pkgs login a password b\n", "ca.pem": "INTERNAL\n",
	}, nil)
	entries, _ := os.ReadDir(filepath.Join(dir, "platform", "bindings"))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"npm"}) {
		t.Fatalf("bindings: %v", names)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "platform", "bindings", "npm", ".npmrc"))
	if string(raw) != "//pkgs/:_auth=x\n" || platformEnv(dir, "CARGO_REGISTRIES_ACME_TOKEN") != "Basic x" {
		t.Errorf("a login is missing: %q", raw)
	}
	if raw, _ := os.ReadFile(platformEnv(dir, "NETRC")); !strings.Contains(string(raw), "machine pkgs") {
		t.Errorf("NETRC doesn't name the logins: %q", platformEnv(dir, "NETRC"))
	}
	if raw, _ := os.ReadFile(platformEnv(dir, "CARGO_HTTP_CAINFO")); string(raw) != "PUBLIC\nINTERNAL\n" {
		t.Errorf("certificates: %q", raw)
	}
}

func TestPackageItemsStayInTheirFolder(t *testing.T) {
	data, items := packageItems(map[string][]byte{"git_token": []byte("t"), "binding/npm/.npmrc": []byte("a"), "binding/../../etc/x": []byte("b"), "env/../y": []byte("c")})
	if len(items) != 1 || items[0].Path != "binding/npm/.npmrc" || string(data[items[0].Key]) != "a" || len(data) != 1 {
		t.Fatalf("items %v, data %v", items, data)
	}
}

func TestBuildVariablesCannotReplaceTheCommits(t *testing.T) {
	got := envPairs(&agentv1.BuildPayload{BuildEnv: map[string]string{"BP_NODE_RUN_SCRIPTS": "build", "E_APP_NAME": "shop"},
		BuildArgs: map[string]string{"BP_NODE_RUN_SCRIPTS": "compile", "GIT_BRANCH": "spoofed", "bad name": "x"}})
	if !slices.Equal(got, []string{"BP_NODE_RUN_SCRIPTS=compile", "E_APP_NAME=shop"}) {
		t.Fatalf("got %q", got)
	}
}

func TestAddonsAreOrderedOnTheirOwn(t *testing.T) {
	dir := t.TempDir()
	extras := filepath.Join(dir, "extras")
	if err := os.MkdirAll(filepath.Join(dir, "img", "cnb", "buildpacks", "acme_rust", "1.2.3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extras, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
echo "$@" >> ` + dir + `/calls
if [ "$1" = config ]; then
  printf '%s' '{"config":{"Labels":{"io.buildpacks.buildpack.layers":"{\"acme/other\":{\"9.9.9\":{\"id\":\"no\"}}}","io.buildpacks.buildpackage.metadata":"{\"id\":\"acme/rust\",\"name\":\"Rust\",\"version\":\"1.2.3\",\"stacks\":[{\"id\":\"*\"}'"$(printf ',{\\"id\\":\\"s%s\\"}' $(seq 1 9000))"']}"}}}'
else
  tar c -C ` + dir + `/img cnb
fi
`
	if err := os.WriteFile(filepath.Join(dir, "crane"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(image string) (string, error) {
		cmd := exec.Command("bash", "-c", strings.ReplaceAll(addonScript, "/extras", extras), "addons", image)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// A pipe that closes early once failed this step at random, so once isn't enough.
	for range 40 {
		if err := os.Remove(filepath.Join(dir, "calls")); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if out, err := run("acme/rust:1"); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	order, _ := os.ReadFile(filepath.Join(extras, "order.toml"))
	if !strings.Contains(string(order), "id = \"acme/rust\"\n    version = \"1.2.3\"") {
		t.Errorf("order: %s", order)
	}
	if _, err := os.Stat(filepath.Join(extras, "cnb", "buildpacks", "acme_rust", "1.2.3")); err != nil {
		t.Error("the buildpack wasn't unpacked")
	}
	// Without a platform, an ARM node would get the Intel version.
	if calls, _ := os.ReadFile(filepath.Join(dir, "calls")); strings.Count(string(calls), "--platform linux/") != 2 {
		t.Errorf("calls: %s", calls)
	}
}

func TestExportSaysTheDigestAndBase(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	digest, base := "sha256:"+strings.Repeat("a", 64), "docker.io/paketo/run@sha256:"+strings.Repeat("b", 64)
	for name, body := range map[string]string{
		"report.toml":   "[image]\n  tags = [\"r/x:1\"]\n  digest = \"" + digest + "\"\n  manifest-size = 10\n",
		"analyzed.toml": "[image]\n  reference = \"r/x@sha256:old\"\n\n[run-image]\n  reference = \"" + base + "\"\n  image = \"paketo/run\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "workspace"), 0o755); err != nil {
		t.Fatal(err)
	}
	// As real builds leave them: Java's own package list is empty, and its compiler isn't in the
	// image. A login a link leads to must not come out.
	for name, body := range map[string]string{
		"sbom/launch/paketo_node-engine/node/sbom.cdx.json":  `{"components":[{"name":"Node Engine","purl":"pkg:generic/node@v24.24.0?checksum=1d72&download_url=https://nodejs.org/x"}]}`,
		"sbom/launch/paketo_npm-install/m/sbom.cdx.json":     `{"components":[{"name":"accepts","purl":"pkg:npm/accepts@2.0.0"}]}`,
		"sbom/launch/paketo_node-engine/node/sbom.spdx.json": `pkg:generic/spdx@1.0`,
		"sbom/build/paketo_go/sbom.cdx.json":                 `pkg:generic/go@1.27.5`,
		"paketo_jvm/jre.toml":                                "[types]\n  build = false\n  launch = true\n",
		"paketo_jvm/jre/release":                             "IMPLEMENTOR=\"BellSoft\"\nJAVA_RUNTIME_VERSION=\"21.0.13.1+5-LTS\"\nJAVA_VERSION=\"21.0.13.1\"\n",
		"paketo_jvm/jdk.toml":                                "[types]\n  build = true\n  launch = false\n",
		"paketo_jvm/jdk/release":                             "JAVA_VERSION=\"25.0.1\"\n",
		"docker/config.json":                                 `{"auths":{"reg":{"auth":"c2VjcmV0"}}}`,
	} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, name := range map[string]string{"paketo_jvm/evil.toml": "paketo_jvm/jre.toml", "paketo_jvm/evil/release": "docker/config.json"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, link)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(dir, name), filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	script := strings.NewReplacer("/cnb/lifecycle/exporter", "true", "/workspace", dir+"/workspace", "/analyzed/", dir+"/", "/layers/", dir+"/", "/tmp/digest", dir+"/digest", "/dev/termination-log", dir+"/said", "/out", dir+"/none").Replace(exportScript)
	if out, err := exec.Command("sh", "-c", script, "export").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if said, _ := os.ReadFile(filepath.Join(dir, "said")); string(said) != digest+"\n"+base+"\njava@21.0.13.1\nnode@24.24.0\n" {
		t.Fatalf("said %q", said)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: namespace}, Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
		{Name: exportStep, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: digest + "\n" + base + "\nnode@24.24.0\n"}}}}}}
	var got *agentv1.BuildUpdate
	if !finish(context.Background(), fake.NewSimpleClientset(pod), "p", "b", exportStep, readExport, func(u *agentv1.BuildUpdate) { got = u }) || got.Digest != digest || got.BaseImage != base || !slices.Equal(got.Runtimes, []string{"node@24.24.0"}) {
		t.Fatalf("reported %+v", got)
	}
}

// A build whose Secret is already there is a second start of one under way: removing the
// Secret would break it.
func TestASecondStartLeavesTheFirstAlone(t *testing.T) {
	p := buildpackPayload()
	name := jobName(p.BuildId)
	cs := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
	var last *agentv1.BuildUpdate
	Run(context.Background(), cs, p, packageSecrets(), func(u *agentv1.BuildUpdate) { last = u }, nil)
	if last == nil || last.Phase != "failed" {
		t.Fatalf("reported %+v", last)
	}
	if _, err := cs.CoreV1().Secrets(namespace).Get(context.Background(), name, metav1.GetOptions{}); err != nil {
		t.Fatalf("the running build's Secret is gone: %v", err)
	}
}
