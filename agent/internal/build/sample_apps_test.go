package build

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	agentv1 "aduana/proto/agent/v1"
)

// The sample apps check what the other tests can't: that the public images buildpack builds
// use still work together. They change without aduana changing. The test needs a cluster, so
// it only runs through `make check-buildpacks`, which CI does every week.

const (
	sampleApps      = "../../../deploy/ci/buildpacks/apps"
	sampleNamespace = "aduana-samples"
	sampleUser      = "sample"
	samplePassword  = "sample-password"
	// sampleTimeout is for one app, downloads included.
	sampleTimeout = 25 * time.Minute
)

// sampleSettings are the build variables of the apps that need some.
var sampleSettings = map[string]map[string]string{
	// The build variable the docs tell PHP developers to add.
	"php": {"BP_PHP_WEB_DIR": "public"},
	// What aduana sets for an app marked as a static site.
	"static":      staticSettings,
	"pnpm-static": staticSettings,
	"pnpm":        {"BP_NODE_RUN_SCRIPTS": "build"},
}

var staticSettings = map[string]string{"BP_NODE_RUN_SCRIPTS": "build", "BP_WEB_SERVER": "nginx", "BP_WEB_SERVER_ROOT": "dist", "BP_WEB_SERVER_ENABLE_PUSH_STATE": "true"}

// sampleRuntimes are the runtimes that must be reported, since an image's scan can't name them:
// without the report, their vulnerabilities would stop showing and nobody would notice. Trivy
// finds the others by itself.
var sampleRuntimes = map[string]string{"java": "java", "node": "node", "php": "php", "pnpm": "node", "pnpm-static": "nginx", "python": "python", "ruby": "ruby", "static": "nginx"}

// buildpackImages are the images aduana uses unless an operator picks others.
type buildpackImages struct {
	Builder   string   `json:"builder"`
	Addons    []string `json:"addons"`
	Lifecycle string   `json:"lifecycle"`

	base    string // The current base image, as repo@sha256:...
	oldBase string // The version before it
}

func TestSampleApps(t *testing.T) {
	kubeconfig, address := os.Getenv("ADUANA_TEST_KUBECONFIG"), os.Getenv("ADUANA_TEST_SERVER")
	if kubeconfig == "" || address == "" {
		t.Skip("needs a cluster: run make check-buildpacks")
	}
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	images := currentImages(t)
	t.Logf("builder %s\nadd-ons %v\nbase image %s\nthe one before %s", images.Builder, images.Addons, images.base, images.oldBase)

	server := serveSamples(t)
	commit := sampleRepo(t, server.git)
	createSampleNamespaces(t, cs, address)

	apps, err := os.ReadDir(sampleApps)
	if err != nil || len(apps) == 0 {
		t.Fatalf("no sample apps: %v", err)
	}
	for i, app := range apps {
		t.Run(app.Name(), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), sampleTimeout)
			defer cancel()
			s := &sample{T: t, cs: cs, name: app.Name(), image: address + "/samples/" + app.Name(), local: server.address + "/samples/" + app.Name(), images: images}

			built := s.build(ctx, fmt.Sprintf("%08d-0000-4000-8000-000000000000", i), address, commit)
			s.answers(ctx, "built", built)
			updated := s.rebase(ctx, fmt.Sprintf("%08d-0001-4000-8000-000000000000", i), built)
			s.answers(ctx, "updated", updated)
			s.onlyBaseChanged(built, updated)
		})
	}
}

// sample is one app on its way through a build and a base image update.
type sample struct {
	*testing.T
	cs     kubernetes.Interface
	name   string
	image  string // Its repository, as the cluster reaches it
	local  string // The same, as this test reaches it
	images buildpackImages
}

// build builds the app on the previous base image, so that there is an update to move to.
func (s *sample) build(ctx context.Context, id, address, commit string) string {
	s.Helper()
	p := &agentv1.BuildPayload{
		BuildId: id, Builder: builderBuildpacks, CloneUrl: "http://" + address + "/git/apps.git", Branch: "main", Commit: commit, GitUsername: sampleUser,
		BuildContext: s.name, Image: s.image + ":built", InsecureRegistry: true, CacheImage: s.image + ":cache",
		BuilderImage: s.images.Builder, AddonImages: s.images.Addons, BaseImage: s.images.oldBase,
		BuildEnv: sampleSettings[s.name],
	}
	secrets := map[string][]byte{"git_token": []byte(samplePassword), "registry_config": sampleLogin(address)}
	built := s.follow(ctx, "build", id, func(report func(*agentv1.BuildUpdate)) {
		Run(ctx, s.cs, p, secrets, report, func(*agentv1.ScanResult) {})
	})
	// The platform recognises a base image by this digest, which is the one for the node's
	// kind of processor.
	if want := s.digest(s.images.oldBase); digestOf(built.BaseImage) != want {
		s.Fatalf("built on %s, not on the base image asked for, %s", built.BaseImage, want)
	}
	s.Logf("runtimes: %v", built.Runtimes)
	if want := sampleRuntimes[s.name]; want != "" && !slices.ContainsFunc(built.Runtimes, func(r string) bool { return strings.HasPrefix(r, want+"@") }) {
		s.Errorf("the build reported %q, without %s", built.Runtimes, want)
	}
	return built.Digest
}

// rebase moves the built app to the current base image.
func (s *sample) rebase(ctx context.Context, id, digest string) string {
	s.Helper()
	address, _, _ := strings.Cut(s.image, "/")
	p := &agentv1.RebasePayload{
		BuildId: id, FromImage: s.image + "@" + digest, Image: s.image + ":updated", BaseImage: s.images.base,
		ToolImage: s.images.Lifecycle, InsecureRegistry: true,
	}
	updated := s.follow(ctx, "base image update", id, func(report func(*agentv1.BuildUpdate)) {
		Rebase(ctx, s.cs, p, map[string][]byte{"registry_config": sampleLogin(address)}, report)
	})
	if updated.Digest == digest {
		s.Fatal("the base image update left the image as it was")
	}
	return updated.Digest
}

// follow runs a build or an update, and prints its log only when it fails.
func (s *sample) follow(ctx context.Context, what, id string, run func(report func(*agentv1.BuildUpdate))) *agentv1.BuildUpdate {
	s.Helper()
	start := time.Now()
	var out strings.Builder
	end := &agentv1.BuildUpdate{Phase: "failed", Message: "it ended without a result"}
	run(func(u *agentv1.BuildUpdate) {
		out.WriteString(u.Log)
		if u.Phase != "running" {
			end = u
		}
	})
	// A finished pod keeps its files, about a gigabyte per app, until its Job goes.
	if err := Stop(context.WithoutCancel(ctx), s.cs, id); err != nil {
		s.Logf("removing the %s's Job: %v", what, err)
	}
	if end.Phase != "succeeded" || end.Digest == "" {
		s.Fatalf("%s: %s %s\n%s", what, end.Phase, end.Message, out.String())
	}
	s.Logf("%s took %s", what, time.Since(start).Round(time.Second))
	return end
}

// answers runs an image the way aduana runs apps, and waits for its greeting.
func (s *sample) answers(ctx context.Context, what, digest string) {
	s.Helper()
	yes, no := true, false
	pods := s.cs.CoreV1().Pods(sampleNamespace)
	name := s.name + "-" + what
	_, err := pods.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: &no, ImagePullSecrets: []corev1.LocalObjectReference{{Name: "registry"}},
			Containers: []corev1.Container{{
				Name: "app", Image: s.image + "@" + digest, Env: []corev1.EnvVar{{Name: "PORT", Value: "8080"}},
				SecurityContext: &corev1.SecurityContext{RunAsNonRoot: &yes, AllowPrivilegeEscalation: &no,
					Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		s.Fatalf("starting the %s app: %v", what, err)
	}
	defer func() {
		now := int64(0)
		_ = pods.Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{GracePeriodSeconds: &now})
	}()

	want, last := "hello from "+s.name, ""
	for range 120 {
		p, err := pods.Get(ctx, name, metav1.GetOptions{})
		if err == nil && p.Status.Phase == corev1.PodRunning {
			body, err := pods.ProxyGet("http", name, "8080", "/", nil).DoRaw(ctx)
			if strings.Contains(string(body), want) {
				return
			}
			last = fmt.Sprintf("%.200s %v", body, err)
		} else if err == nil {
			last = string(p.Status.Phase)
			for _, c := range p.Status.ContainerStatuses {
				if c.State.Waiting != nil {
					last += " " + c.State.Waiting.Reason + " " + c.State.Waiting.Message
				}
			}
			if p.Status.Phase == corev1.PodFailed {
				break
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	logs, _ := pods.GetLogs(name, &corev1.PodLogOptions{}).DoRaw(context.WithoutCancel(ctx))
	s.Fatalf("the %s app didn't answer %q. Last: %s\n%s", what, want, last, logs)
}

// onlyBaseChanged checks that an update put the current base image under the app, for the
// same kind of processor, and left the app's own files alone.
func (s *sample) onlyBaseChanged(built, updated string) {
	s.Helper()
	before, after := s.config(s.local+"@"+built), s.config(s.local+"@"+updated)
	old, current := s.config(s.images.oldBase), s.config(s.images.base)
	if before.Architecture != runtime.GOARCH || after.Architecture != runtime.GOARCH {
		s.Errorf("built for %s and updated for %s on a %s node", before.Architecture, after.Architecture, runtime.GOARCH)
	}
	was, is, from, to := before.RootFS.DiffIDs, after.RootFS.DiffIDs, old.RootFS.DiffIDs, current.RootFS.DiffIDs
	if len(was) <= len(from) || !slices.Equal(was[:len(from)], from) {
		s.Fatal("the built app doesn't sit on the previous base image")
	}
	if len(is) <= len(to) || !slices.Equal(is[:len(to)], to) {
		s.Fatal("the updated app doesn't sit on the current base image")
	}
	if !slices.Equal(was[len(from):], is[len(to):]) {
		s.Error("the update changed the app's own files")
	}
}

// options read an image for the node's kind of processor, which is this computer's too.
func (s *sample) options(image string) []crane.Option {
	opts := []crane.Option{crane.WithPlatform(&v1.Platform{OS: "linux", Architecture: runtime.GOARCH})}
	if strings.HasPrefix(image, s.local) {
		opts = append(opts, crane.Insecure, crane.WithAuth(&authn.Basic{Username: sampleUser, Password: samplePassword}))
	}
	return opts
}

func (s *sample) digest(image string) string {
	s.Helper()
	digest, err := crane.Digest(image, s.options(image)...)
	if err != nil {
		s.Fatal(err)
	}
	return digest
}

func (s *sample) config(image string) *v1.ConfigFile {
	s.Helper()
	raw, err := crane.Config(image, s.options(image)...)
	if err != nil {
		s.Fatal(err)
	}
	var c v1.ConfigFile
	if err := json.Unmarshal(raw, &c); err != nil {
		s.Fatal(err)
	}
	return &c
}

func digestOf(image string) string {
	_, digest, _ := strings.Cut(image, "@")
	return digest
}

// currentImages reads the images the Helm chart sets by default, and which base image the
// builder names. Like aduana, it turns each tag without a digest into the one it stands for now.
func currentImages(t *testing.T) buildpackImages {
	t.Helper()
	f, err := os.Open("../../../charts/aduana/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var values struct {
		Config struct {
			Buildpacks buildpackImages `json:"buildpacks"`
		} `json:"config"`
	}
	if err := yaml.NewYAMLOrJSONDecoder(f, 4096).Decode(&values); err != nil {
		t.Fatal(err)
	}
	out := values.Config.Buildpacks
	if out.Builder == "" || out.Lifecycle == "" || len(out.Addons) == 0 {
		t.Fatalf("the chart's values name no buildpack images: %+v", out)
	}
	pin := func(image string) string {
		t.Helper()
		if strings.Contains(image, "@") {
			return image
		}
		digest, err := crane.Digest(image)
		if err != nil {
			t.Fatal(err)
		}
		return repository(image) + "@" + digest
	}
	raw, err := crane.Config(out.Builder)
	if err != nil {
		t.Fatal(err)
	}
	var config v1.ConfigFile
	var builder struct {
		Images []struct {
			Image string `json:"image"`
		} `json:"images"`
	}
	if err := errors.Join(json.Unmarshal(raw, &config), json.Unmarshal([]byte(config.Config.Labels["io.buildpacks.builder.metadata"]), &builder)); err != nil || len(builder.Images) == 0 {
		t.Fatalf("%s names no base image: %v", out.Builder, err)
	}
	base := builder.Images[0].Image
	out.base = pin(base)
	tags, err := crane.ListTags(repository(base))
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range newestVersions(tags) {
		if image := pin(repository(base) + ":" + tag); image != out.base {
			out.oldBase = image
			break
		}
	}
	if out.oldBase == "" {
		t.Fatalf("%s has no version before the current one", base)
	}
	out.Builder, out.Lifecycle = pin(out.Builder), pin(out.Lifecycle)
	for i := range out.Addons {
		out.Addons[i] = pin(out.Addons[i])
	}
	return out
}

// newestVersions keeps the tags that are versions, such as 0.0.181, newest first.
func newestVersions(tags []string) []string {
	type version struct {
		tag   string
		parts []int
	}
	var versions []version
	for _, tag := range tags {
		v := version{tag: tag}
		for _, part := range strings.Split(tag, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				break
			}
			v.parts = append(v.parts, n)
		}
		if len(v.parts) == 3 && strings.Count(tag, ".") == 2 {
			versions = append(versions, v)
		}
	}
	slices.SortFunc(versions, func(a, b version) int { return slices.Compare(b.parts, a.parts) })
	var out []string
	for _, v := range versions {
		out = append(out, v.tag)
	}
	return out
}

func TestNewestVersions(t *testing.T) {
	got := newestVersions([]string{"0.0.9", "latest", "0.0.10", "0.0", "0.1.0-rc1", "0.0.10-amd64", "0.0.2"})
	if want := []string{"0.0.10", "0.0.9", "0.0.2"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

type sampleServer struct {
	git     string // The folder whose repos it serves under /git/
	address string
}

// serveSamples runs what an installation has around a cluster: a Git server and a registry,
// both of which ask for a login.
func serveSamples(t *testing.T) sampleServer {
	t.Helper()
	listener, err := net.Listen("tcp", os.Getenv("ADUANA_TEST_LISTEN"))
	if err != nil {
		t.Fatal(err)
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	quiet := log.New(io.Discard, "", 0)
	out := sampleServer{git: t.TempDir(), address: listener.Addr().String()}
	mux := http.NewServeMux()
	mux.Handle("/v2/", registry.New(registry.Logger(quiet), registry.WithBlobHandler(registry.NewDiskBlobHandler(t.TempDir()))))
	mux.Handle("/git/", &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"), Root: "/git",
		Env: []string{"GIT_PROJECT_ROOT=" + out.git, "GIT_HTTP_EXPORT_ALL=1"}, Logger: quiet,
	})
	server := &http.Server{ErrorLog: quiet, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != sampleUser || password != samplePassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="samples"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return out
}

// sampleRepo puts the sample apps in a Git repo of their own, and returns its commit.
func sampleRepo(t *testing.T, root string) string {
	t.Helper()
	work := t.TempDir()
	if err := os.CopyFS(work, os.DirFS(sampleApps)); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", work, "-c", "user.name=aduana", "-c", "user.email=aduana@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("add", "-A", "-f")
	git("commit", "-q", "-m", "sample apps")
	git("clone", "-q", "--bare", work, filepath.Join(root, "apps.git"))
	return git("rev-parse", "HEAD")
}

func sampleLogin(address string) []byte {
	auth := base64.StdEncoding.EncodeToString([]byte(sampleUser + ":" + samplePassword))
	return fmt.Appendf(nil, `{"auths":{%q:{"auth":%q}}}`, address, auth)
}

// createSampleNamespaces makes the builds' namespace, and one for the apps with the limits
// aduana puts on every environment.
func createSampleNamespaces(t *testing.T, cs kubernetes.Interface, address string) {
	t.Helper()
	ctx := t.Context()
	for name, labels := range map[string]map[string]string{namespace: nil, sampleNamespace: {"pod-security.kubernetes.io/enforce": "restricted"}} {
		if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cs.CoreV1().Secrets(sampleNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "registry"}, Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: sampleLogin(address)},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}
