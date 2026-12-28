package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// compositeBuildpack lists others, the way Paketo's nodejs and web-servers do.
const compositeBuildpack = `api = "0.7"

[buildpack]
  id = "paketo-buildpacks/nodejs"
  version = "11.2.1"

[[order]]

  [[order.group]]
    id = "paketo-buildpacks/yarn-install"
    version = "2.8.1"

  [[order.group]]
    id = "paketo-buildpacks/node-run-script"
    optional = true
    version = "2.3.66"

[[order]]

  [[order.group]]
    id = "paketo-buildpacks/node-engine"
    version = "9.1.1"

  [[order.group]]
    id = "paketo-buildpacks/npm-install"
    version = "2.4.2"

  [[order.group]]
    id = "paketo-buildpacks/node-run-script"
    optional = true
    version = "2.3.66"

  [[order.group]]
    id = "paketo-buildpacks/npm-start"
    version = "2.6.2"
`

// orders reads a buildpack.toml's groups, one line of ids and versions per order.
func orders(toml string) string {
	var out []string
	for _, order := range strings.Split(toml, "[[order]]")[1:] {
		var line []string
		for _, group := range strings.Split(order, "[[order.group]]")[1:] {
			var id, version string
			for _, l := range strings.Split(group, "\n") {
				key, value, _ := strings.Cut(strings.TrimSpace(l), " = ")
				switch key {
				case "id":
					id = strings.TrimPrefix(strings.Trim(value, `"`), "paketo-buildpacks/")
				case "version":
					version = strings.Trim(value, `"`)
				}
			}
			line = append(line, id+"@"+version)
		}
		out = append(out, strings.Join(line, " "))
	}
	return strings.Join(out, "\n")
}

func TestPnpmTakesThePlaceOfNpm(t *testing.T) {
	dir, said, ok := prep(t, map[string]string{"pnpm-lock.yaml": "", "package.json": "{}"}, nil, nil)
	if !ok {
		t.Fatalf("said %q", said)
	}
	at := filepath.Join(dir, "extras", "pnpm")
	raw, err := os.ReadFile(filepath.Join(at, "paketo-buildpacks_nodejs", "11.2.1", "buildpack.toml"))
	if err != nil {
		t.Fatal(err)
	}
	want := "yarn-install@2.8.1 node-run-script@2.3.66\n" +
		"node-engine@9.1.1 aduana/pnpm@1 node-run-script@2.3.66 aduana/pnpm-prune@1 npm-start@2.6.2"
	if got := orders(string(raw)); got != want {
		t.Errorf("order:\n%s\nwant:\n%s", got, want)
	}
	if to, _ := os.Readlink(filepath.Join(at, "paketo-buildpacks_node-run-script", "2.3.66")); to == "" {
		t.Error("the builder's other buildpacks aren't linked")
	}
	for _, name := range []string{"aduana_pnpm", "aduana_pnpm-prune"} {
		for _, script := range []string{"detect", "build"} {
			file := filepath.Join(at, name, "1", "bin", script)
			if info, err := os.Stat(file); err != nil || info.Mode()&0o111 == 0 {
				t.Errorf("%s can't run: %v", file, err)
			} else if out, err := exec.Command("bash", "-n", file).CombinedOutput(); err != nil {
				t.Errorf("%s: %s", file, out)
			}
		}
	}
}

func TestOtherAppsKeepTheBuildersOwnBuildpacks(t *testing.T) {
	dir, _, ok := prep(t, map[string]string{"package-lock.json": "{}", "package.json": "{}"}, nil, nil)
	if _, err := os.Stat(filepath.Join(dir, "extras", "pnpm")); !ok || !os.IsNotExist(err) {
		t.Errorf("ok=%v, %v", ok, err)
	}
}

// In a workspace, an app's packages can be other folders of the repo, which its image
// wouldn't have.
func TestPnpmWorkspacesAreRefused(t *testing.T) {
	const lock, app = "pnpm-lock.yaml", "package.json"
	for name, c := range map[string]struct {
		files   map[string]string
		env     []string
		refused bool
	}{
		"settings only":      {map[string]string{lock: "", app: "{}", "pnpm-workspace.yaml": "allowBuilds:\n  esbuild: true\nonlyBuiltDependencies:\n  - esbuild\n"}, nil, false},
		"only itself":        {map[string]string{lock: "", app: "{}", "pnpm-workspace.yaml": "packages:\n  - '.' # this\n"}, nil, false},
		"no packages":        {map[string]string{lock: "", app: "{}", "pnpm-workspace.yaml": "packages: []\n"}, nil, false},
		"several":            {map[string]string{lock: "", app: "{}", "pnpm-workspace.yaml": "# all\npackages:\n- \"apps/*\"\n"}, nil, true},
		"on one line":        {map[string]string{lock: "", app: "{}", "pnpm-workspace.yaml": "packages: ['apps/*']\n"}, nil, true},
		"a folder of one":    {map[string]string{lock: "", "pnpm-workspace.yaml": "packages:\n  - apps/*\n", "apps/web/package.json": "{}"}, []string{"CONTEXT=apps/web"}, true},
		"beside a workspace": {map[string]string{lock: "", "pnpm-workspace.yaml": "packages:\n  - apps/*\n", "api/package.json": "{}", "api/package-lock.json": "{}"}, []string{"CONTEXT=api"}, false},
		"its own lockfile":   {map[string]string{"web/" + lock: "", "web/package.json": "{}"}, []string{"CONTEXT=web"}, false},
		"another language":   {map[string]string{lock: "", "pnpm-workspace.yaml": "packages:\n  - apps/*\n", "api/go.mod": ""}, []string{"CONTEXT=api"}, false},
	} {
		if _, said, ok := prep(t, c.files, nil, c.env); ok == c.refused || c.refused != strings.Contains(said, "pnpm workspace") {
			t.Errorf("%s: ok=%v, said %q", name, ok, said)
		}
	}
}

// install runs the real install script, with stand-ins for npm and pnpm.
func install(t *testing.T, app, lock, pnpm string) (dir, said, calls string, ok bool) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("needs Node")
	}
	dir = t.TempDir()
	for name, body := range map[string]string{
		"app/package.json": app, "app/pnpm-lock.yaml": lock, "bin/npm": "#!/bin/sh\necho \"npm $*\" >> \"$CALLS\"\n", "bin/pnpm": pnpm,
		"platform/bindings/npm/type": "npmrc", "platform/bindings/npm/.npmrc": "login", "platform/bindings/ca/type": "ca-certificates",
	} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", strings.NewReplacer("/dev/termination-log", dir+"/said", "/tmp/pnpm.log", dir+"/log").Replace(pnpmInstall))
	cmd.Dir = filepath.Join(dir, "app")
	cmd.Env = append(os.Environ(), "PATH="+dir+"/bin:"+os.Getenv("PATH"), "CALLS="+dir+"/calls", "CNB_LAYERS_DIR="+dir+"/layers", "CNB_PLATFORM_DIR="+dir+"/platform")
	out, err := cmd.CombinedOutput()
	rawSaid, _ := os.ReadFile(filepath.Join(dir, "said"))
	rawCalls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil && len(rawSaid) == 0 {
		t.Fatalf("%v: %s", err, out)
	}
	return dir, string(rawSaid), string(rawCalls), err == nil
}

const pnpmStub = "#!/bin/sh\n[ \"$1\" = --version ] && { echo 12.0.0; exit; }\necho \"pnpm $* config=$NPM_CONFIG_USERCONFIG\" >> \"$CALLS\"\n"

func TestPnpmVersion(t *testing.T) {
	for name, c := range map[string]struct{ app, lock, want string }{
		"packageManager": {`{"packageManager":"pnpm@10.4.1+sha512.ab","engines":{"pnpm":">=9"}}`, "", "10.4.1"},
		"devEngines":     {`{"devEngines":{"packageManager":{"name":"pnpm","version":"^11.0.0"}}}`, "", "^11.0.0"},
		"engines":        {`{"engines":{"pnpm":"9.x"}}`, "", "9.x"},
		"another one":    {`{"packageManager":"yarn@4.0.0"}`, "lockfileVersion: '9.0'\n", "12"},
		"old lockfile":   {`{}`, "lockfileVersion: 5.4\n", "7"},
		"older lockfile": {`{}`, "lockfileVersion: '6.0'\n\nsettings:\n", "8"},
		"nothing says":   {`{}`, "", "12"},
	} {
		_, said, calls, ok := install(t, c.app, c.lock, pnpmStub)
		if !ok || !strings.Contains(calls, " pnpm@"+c.want+"\n") {
			t.Errorf("%s: ok=%v said %q, ran %q, want version %s", name, ok, said, calls, c.want)
		}
	}
}

func TestPnpmInstallsWhatTheLockfileSays(t *testing.T) {
	dir, _, calls, _ := install(t, `{"scripts":{"start":"node x.js"}}`, "", pnpmStub)
	if want := "pnpm install --frozen-lockfile --prod=false config=" + dir + "/platform/bindings/npm/.npmrc\n"; !strings.Contains(calls, want) {
		t.Errorf("ran %q, want %q", calls, want)
	}
	types := func(dir, layer string) string {
		raw, _ := os.ReadFile(filepath.Join(dir, "layers", layer+".toml"))
		return string(raw)
	}
	if got := types(dir, "pnpm"); strings.Contains(got, "launch") {
		t.Errorf("pnpm is in the image of an app that doesn't call it: %q", got)
	}
	if got := types(dir, "downloads"); got != "[types]\ncache = true\n" {
		t.Errorf("downloads: %q", got)
	}
	dir, _, _, _ = install(t, `{"scripts":{"start":"pnpm run serve"}}`, "", pnpmStub)
	if got := types(dir, "pnpm"); !strings.Contains(got, "launch = true") {
		t.Errorf("the start script won't find pnpm: %q", got)
	}
}

func TestPnpmSaysHowToFixALockfile(t *testing.T) {
	for code, want := range map[string]string{"ERR_PNPM_OUTDATED_LOCKFILE": "Run pnpm install", "ERR_PNPM_IGNORED_BUILDS": "Run pnpm approve-builds", "ERR_PNPM_FETCH_401": "build log"} {
		if _, said, _, ok := install(t, "{}", "", "#!/bin/sh\n[ \"$1\" = --version ] && { echo 12.0.0; exit; }; { echo \""+code+"\"; exit 1; }\n"); ok || !strings.Contains(said, want) {
			t.Errorf("%s: ok=%v, said %q", code, ok, said)
		}
	}
}

// Without this, engines.node would be ignored and the newest Node used.
func TestPnpmPassesTheNodeVersion(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("needs jq")
	}
	for app, want := range map[string]string{`{"engines":{"node":">=22 <25"}}`: "version = \">=22 <25\"\nversion-source = \"package.json\"\n", `{}`: ""} {
		dir := t.TempDir()
		for name, body := range map[string]string{"package.json": app, "pnpm-lock.yaml": ""} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("bash", "-c", pnpmDetect)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "CNB_BUILD_PLAN_PATH="+dir+"/plan")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		plan, _ := os.ReadFile(filepath.Join(dir, "plan"))
		if got := string(plan); strings.Count(got, "version") != strings.Count(want, "version") || !strings.Contains(got, want) {
			t.Errorf("%s: plan %s", app, got)
		}
	}
}
