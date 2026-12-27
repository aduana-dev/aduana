package build

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	agentv1 "aduana/proto/agent/v1"
)

func cloneEnv(p *agentv1.BuildPayload) map[string]string {
	out := map[string]string{}
	for _, e := range job("b", p, false).Spec.Template.Spec.InitContainers[0].Env {
		out[e.Name] = e.Value
	}
	return out
}

func TestCloneSettingsFollowTheConnection(t *testing.T) {
	strict := cloneEnv(&agentv1.BuildPayload{GitAuth: "bearer"})
	if strict["SKIP_TLS_VERIFY"] != "false" || strict["GIT_AUTH"] != "bearer" {
		t.Fatalf("strict: %v", strict)
	}
	if cloneEnv(&agentv1.BuildPayload{SkipTlsVerify: true})["SKIP_TLS_VERIFY"] != "true" {
		t.Fatal("skip not applied")
	}
	for k, v := range strict {
		if strings.Contains(v, "token") && k != "GIT_AUTH" {
			t.Fatalf("token in the Job spec: %s=%s", k, v)
		}
	}
}

// Runs the real script with a stub git that records its arguments.
func runClone(t *testing.T, env map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	creds := filepath.Join(dir, "creds")
	if err := os.MkdirAll(creds, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(creds, "git_token"), []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	stub := filepath.Join(dir, "git")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> "+log+"\necho >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer("/creds/", creds+"/", "/workspace", filepath.Join(dir, "ws")).Replace(cloneScript)
	if err := os.MkdirAll(filepath.Join(dir, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "HOME=" + dir, "CLONE_URL=https://bb/scm/a/b.git", "BRANCH=main", "COMMIT=abc", "GIT_USERNAME=x-token-auth"}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	raw, _ := os.ReadFile(log)
	return string(raw)
}

func TestBitbucketClonesWithAnAuthorizationHeader(t *testing.T) {
	calls := runClone(t, map[string]string{"GIT_AUTH": "bearer", "SKIP_TLS_VERIFY": "false"})
	if !strings.Contains(calls, "-c|http.extraHeader=Authorization: Bearer s3cret|clone|") {
		t.Fatalf("calls: %s", calls)
	}
	if strings.Contains(calls, "sslVerify") {
		t.Fatal("certificate checks were turned off without being asked")
	}
	if !strings.Contains(calls, "--branch|main|https://bb/scm/a/b.git|") || !strings.Contains(calls, "checkout|-q|abc|") {
		t.Fatalf("calls: %s", calls)
	}
}

func TestAnonymousCloneSendsNoCredentials(t *testing.T) {
	calls := runClone(t, map[string]string{"GIT_AUTH": "none", "SKIP_TLS_VERIFY": "false"})
	if strings.Contains(calls, "Authorization") || strings.Contains(calls, "credential.helper") || strings.Contains(calls, "s3cret") {
		t.Fatalf("credentials were sent: %s", calls)
	}
	if !strings.Contains(calls, "clone|-q|--no-checkout|--depth|50|--branch|main|https://bb/scm/a/b.git|") {
		t.Fatalf("calls: %s", calls)
	}
}

func TestSkipTLSAddsSSLVerifyFalse(t *testing.T) {
	calls := runClone(t, map[string]string{"GIT_AUTH": "bearer", "SKIP_TLS_VERIFY": "true"})
	if !strings.Contains(calls, "-c|http.sslVerify=false|clone|") {
		t.Fatalf("calls: %s", calls)
	}
}

// Runs the real build script with a stub buildctl that prints one argument per line.
func TestBuildPassesGitBuildArgs(t *testing.T) {
	dir := t.TempDir()
	meta := filepath.Join(dir, "meta")
	if err := os.MkdirAll(meta, 0o755); err != nil {
		t.Fatal(err)
	}
	message := "Fix the \"cart\"; echo pwned $(id)\n\nLonger body, with = signs\n"
	for name, v := range map[string]string{"GIT_COMMIT_SHA": "0123abcd\n", "GIT_AUTHOR": "Ada Lovelace\n", "GIT_COMMIT_MESSAGE": message} {
		if err := os.WriteFile(filepath.Join(meta, name), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stub := filepath.Join(dir, "buildctl-daemonless.sh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(inClone(t, buildScript, ""), "/meta/", meta+"/")
	extra := buildArgs(&agentv1.BuildPayload{BuildArgs: map[string]string{"E_APP_NAME": "shop", "E_PROJECT_NAME": "My $(project)", "bad name": "x", "GIT_BRANCH": "spoofed"}})
	cmd := exec.Command("sh", append([]string{"-c", script, "build"}, extra...)...)
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "DOCKERFILE=Dockerfile", "IMAGE=r/x:1", "INSECURE=false",
		"GIT_COMMIT_SHA=from-payload", "GIT_BRANCH=main", "GIT_REPO_OWNER=acme", "GIT_REPO_NAME=shop"}
	out, _ := cmd.Output() // The stub fails the build on purpose, after printing its arguments.
	args := map[string]bool{}
	for _, a := range strings.Split(string(out), "\x00") {
		args[a] = true
	}
	for _, want := range []string{
		"build-arg:GIT_COMMIT_SHA=0123abcd", "build-arg:GIT_AUTHOR=Ada Lovelace", "build-arg:GIT_BRANCH=main",
		"build-arg:GIT_REPO_OWNER=acme", "build-arg:GIT_REPO_NAME=shop",
		"build-arg:GIT_COMMIT_MESSAGE=" + strings.TrimRight(message, "\n"),
		"build-arg:E_APP_NAME=shop", "build-arg:E_PROJECT_NAME=My $(project)",
	} {
		if !args[want] {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(string(out), "spoofed") || strings.Contains(string(out), "bad name") {
		t.Errorf("payload args override GIT_* or carry invalid names: %q", out)
	}
}

func TestCloneRecordsTheCommitForTheBuild(t *testing.T) {
	j := job("b", &agentv1.BuildPayload{Commit: "abc", Branch: "main", RepoOwner: "acme", RepoName: "shop"}, false)
	spec := j.Spec.Template.Spec
	mounted := func(c int, init bool) bool {
		list := spec.Containers
		if init {
			list = spec.InitContainers
		}
		for _, m := range list[c].VolumeMounts {
			if m.MountPath == "/meta" {
				return true
			}
		}
		return false
	}
	if !mounted(0, true) || !mounted(0, false) {
		t.Fatal("the clone and build steps don't share /meta")
	}
	env := map[string]string{}
	for _, e := range spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["GIT_REPO_OWNER"] != "acme" || env["GIT_REPO_NAME"] != "shop" || env["GIT_BRANCH"] != "main" || env["GIT_COMMIT_SHA"] != "abc" {
		t.Fatalf("build env: %v", env)
	}
	if !strings.Contains(cloneScript, "--format=%an > /meta/GIT_AUTHOR") {
		t.Fatal("the clone doesn't record the author")
	}
}

// The build context and target reach buildctl; the Dockerfile stays relative to the repo root.
func TestBuildUsesContextAndTarget(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "buildctl-daemonless.sh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := inClone(t, buildScript, "services/api", "docker")
	clone := cloneOf(script)
	run := func(env ...string) map[string]bool {
		cmd := exec.Command("sh", "-c", script, "build")
		cmd.Env = append([]string{"PATH=" + dir + ":/usr/bin:/bin", "DOCKERFILE=docker/api.Dockerfile", "IMAGE=r/x:1", "INSECURE=false"}, env...)
		out, _ := cmd.Output()
		args := map[string]bool{}
		for _, a := range strings.Split(string(out), "\x00") {
			args[a] = true
		}
		return args
	}
	args := run("CONTEXT=services/api", "TARGET=runtime")
	for _, want := range []string{"context=" + clone + "/services/api", "dockerfile=" + clone + "/docker", "filename=api.Dockerfile", "target=runtime"} {
		if !args[want] {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	args = run("CONTEXT=.", "TARGET=")
	if !args["context="+clone] {
		t.Errorf("the default context isn't the repo root: %v", args)
	}
	for a := range args {
		if strings.HasPrefix(a, "target=") {
			t.Errorf("an empty target is passed: %v", args)
		}
	}
}

func TestBuildContextStaysInTheClone(t *testing.T) {
	for in, want := range map[string]string{"": ".", ".": ".", "services/api": "services/api", "./a/": "a", "../../etc": "etc", "/abs": "abs"} {
		if got := buildContext(in); got != want {
			t.Errorf("buildContext(%q) = %q, want %q", in, got, want)
		}
	}
	if target("bad stage; rm") != "" || target("runtime") != "runtime" {
		t.Error("target doesn't keep only stage names")
	}
}

func TestStopDeletesTheBuildJob(t *testing.T) {
	id := "0b6f3a1e-5d2c-4f7a-9e1b-2c3d4e5f6a7b"
	cs := fake.NewSimpleClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: jobName(id), Namespace: namespace}})
	if err := Stop(context.Background(), cs, id); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.BatchV1().Jobs(namespace).Get(context.Background(), jobName(id), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the Job is still there: %v", err)
	}
	// A build with no Job, such as one that already finished and was cleaned up, is fine.
	if err := Stop(context.Background(), cs, id); err != nil {
		t.Fatal(err)
	}
	// Anything that isn't a build id names no Job.
	if err := Stop(context.Background(), cs, "../other"); err == nil {
		t.Fatal("stopped something that isn't a build")
	}
}

// inClone makes a script work on a clone with some folders, in place of /workspace.
func inClone(t *testing.T, script string, folders ...string) string {
	t.Helper()
	// The scripts compare real paths, and the temporary folder can be behind a link itself.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range folders {
		if err := os.MkdirAll(filepath.Join(root, "workspace", f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return strings.NewReplacer("/workspace", root+"/workspace", "/dev/termination-log", root+"/said").Replace(script)
}

var cloneIn = regexp.MustCompile(`in (/\S+/workspace)/\*\)`)

// cloneOf is the folder inClone put in place of /workspace.
func cloneOf(script string) string { return cloneIn.FindStringSubmatch(script)[1] }

// A repo can hold a link where its source folder or its Dockerfile's folder should be. The
// steps that read those folders also hold the registry login, which can push to every
// project's images: following the link would build the login into the image.
func TestALinkedFolderNeverReachesTheLogin(t *testing.T) {
	login := t.TempDir()
	if err := os.WriteFile(filepath.Join(login, "config.json"), []byte("login"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		script, tool string
		link, to     string // A link in the clone, and where it leads
		env          []string
		refused      bool
	}{
		"context":               {buildScript, "buildctl-daemonless.sh", "web", login, []string{"CONTEXT=web", "DOCKERFILE=Dockerfile"}, true},
		"folder in the context": {buildScript, "buildctl-daemonless.sh", "x", filepath.Dir(login), []string{"CONTEXT=x/" + filepath.Base(login), "DOCKERFILE=Dockerfile"}, true},
		"Dockerfile's folder":   {buildScript, "buildctl-daemonless.sh", "x", login, []string{"CONTEXT=.", "DOCKERFILE=x/config.json"}, true},
		"above the clone":       {buildScript, "buildctl-daemonless.sh", "web", "..", []string{"CONTEXT=web", "DOCKERFILE=Dockerfile"}, true},
		"within the clone":      {buildScript, "buildctl-daemonless.sh", "web", "real", []string{"CONTEXT=web", "DOCKERFILE=Dockerfile"}, false},
		"export":                {exportScript, "exporter", "x", filepath.Dir(login), []string{"CONTEXT=x/" + filepath.Base(login)}, true},
		"export of the clone":   {exportScript, "exporter", "x", login, []string{"CONTEXT=real"}, false},
		"prepare":               {prepareScript, "none", "web", login, []string{"CONTEXT=web"}, true},
	} {
		script := inClone(t, c.script, "real")
		clone := cloneOf(script)
		if err := os.Symlink(c.to, filepath.Join(clone, c.link)); err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, c.tool), []byte("#!/bin/sh\ntouch "+bin+"/ran\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(script, "/cnb/lifecycle/", bin+"/"), "step")
		cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "IMAGE=r/x:1", "INSECURE=false"}, c.env...)
		out, err := cmd.CombinedOutput()
		_, ran := os.Stat(filepath.Join(bin, "ran"))
		said, _ := os.ReadFile(filepath.Join(filepath.Dir(clone), "said"))
		if c.refused && (err == nil || ran == nil || !strings.Contains(string(said), "in the repo")) {
			t.Errorf("%s: not refused; ran the tool: %v, said %q, %s", name, ran == nil, said, out)
		}
		if !c.refused && ran != nil {
			t.Errorf("%s: refused: %s", name, out)
		}
	}
}

// The commit an app has run for months can be older than what a build clones.
func TestCloningACommitThatIsNotRecent(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", filepath.Join(dir, "repo"), "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.Mkdir(filepath.Join(dir, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "the one that runs")
	old := git("rev-parse", "HEAD")
	for i := range 60 {
		git("commit", "-q", "--allow-empty", "-m", fmt.Sprint(i))
	}
	// Some servers hand out any commit, and others only what a branch leads to.
	for _, any := range []string{"true", "false"} {
		git("config", "uploadpack.allowAnySHA1InWant", any)
		work, meta := filepath.Join(dir, "work-"+any), filepath.Join(dir, "meta-"+any)
		if err := os.Mkdir(meta, 0o755); err != nil {
			t.Fatal(err)
		}
		script := strings.NewReplacer("/workspace", work, "/meta", meta).Replace(cloneScript)
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = append(os.Environ(), "HOME="+dir, "GIT_AUTH=none", "BRANCH=main", "COMMIT="+old, "CLONE_URL=file://"+filepath.Join(dir, "repo"), "GIT_PROTOCOL_VERSION=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.version", "GIT_CONFIG_VALUE_0=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("any commit %s: %v\n%s", any, err, out)
		}
		if got, _ := os.ReadFile(filepath.Join(meta, "GIT_COMMIT_SHA")); strings.TrimSpace(string(got)) != old {
			t.Errorf("any commit %s: checked out %s, want %s", any, got, old)
		}
	}
}
