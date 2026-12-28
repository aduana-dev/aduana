package build

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentv1 "aduana/proto/agent/v1"
)

// Buildpack builds turn a repo into an image without a Dockerfile. The Cloud Native
// Buildpacks lifecycle runs as one container per phase rather than all in one, so that the
// app's own code, such as an npm postinstall script, never runs where the registry login is:
//
//	clone, addons, prepare, analyze*, detect, restore*, build, export*   (* has the login)
//
// The steps need no privileges, unlike BuildKit.
const (
	builderBuildpacks = "buildpacks"
	// addonImage downloads add-on buildpacks. They are images holding only files, with no
	// shell to copy them out with.
	addonImage  = "gcr.io/go-containerregistry/crane/debug:v0.22.1"
	platformAPI = "0.15"
	// buildpackUser is the user Paketo's builders run as.
	buildpackUser = int64(1001)
	pullSuffix    = "-pull"

	exportStep = "export"

	// analyzedFile names the base image. It's kept from the build step, which runs the app's
	// code: export builds on whatever image it names, and has the registry login.
	analyzedFile = "/analyzed/analyzed.toml"
	analyzedFlag = "-analyzed " + analyzedFile
)

// Keys of the sealed values that hold the logins of private package registries.
const (
	packageBinding = "binding/" // binding/<name>/<file>: a file a buildpack reads by its type
	packageEnv     = "env/"     // env/<NAME>: a variable that holds a secret
	packageNetrc   = "netrc"
	packageCA      = "ca.pem"
)

// addonScript puts the buildpacks of each image given as an argument under /extras, with an
// order that tries each of them on its own. The platform is named because the download
// would otherwise default to Intel. Files get the current user, who can't set other owners.
// The archive is unpacked whole: its paths start with a slash, which tar drops but still
// matches a filter against. The label is read without pipes: under pipefail, a reader that
// stops early fails the step now and then.
const addonScript = `set -e
set -o pipefail
case "$(uname -m)" in aarch64 | arm64) arch=arm64 ;; *) arch=amd64 ;; esac
: > /extras/order.toml
for image in "$@"; do
  echo "Adding $image"
  config=$(crane config --platform "linux/$arch" "$image")
  label=${config#*io.buildpacks.buildpackage.metadata}
  id=${label#*'\"id\":\"'}; id=${id%%'\"'*}
  version=${label#*'\"version\":\"'}; version=${version%%'\"'*}
  if [ "$label" = "$config" ] || [ -z "$id" ] || [ -z "$version" ]; then echo "$image doesn't hold a buildpack"; exit 1; fi
  crane export --platform "linux/$arch" "$image" - | tar x -o -C /extras 2>/tmp/tar.log || { cat /tmp/tar.log; exit 1; }
  printf '[[order]]\n  [[order.group]]\n    id = "%s"\n    version = "%s"\n' "$id" "$version" >> /extras/order.toml
done
`

// prepareScript readies the clone for the buildpacks: it drops the Git history, which would
// otherwise end up in the image, writes the build's variables as platform files, passes on
// the language versions Paketo doesn't read, and copies package registry logins to where
// buildpacks look. The logins are copied because a mounted Secret also holds hidden folders,
// which buildpacks take for broken logins. For an app that uses pnpm, it also adds aduana's own
// buildpack for it.
//
// Its arguments are the variables, as NAME=value. What the developer set wins.
var prepareScript = `set -e
` + insideScript + `rm -rf /workspace/.git
app=$(inside "/workspace/${CONTEXT:-.}") || say "The source folder ${CONTEXT} isn't in the repo."
cd "$app"
` + pnpmScript + `env=/platform/env
mkdir -p "$env"
for name in ` + gitArgs + `; do
  value=$(printenv "$name" || true)
  if [ -f "/meta/$name" ]; then value=$(cat "/meta/$name"); fi
  printf '%s' "$value" > "$env/$name"
done
for pair in "$@"; do printf '%s' "${pair#*=}" > "$env/${pair%%=*}"; done
version() { # name, value, where it came from
  if [ -n "$2" ] && [ ! -f "$env/$1" ]; then printf '%s' "$2" > "$env/$1"; echo "Using version $2, from $3"; fi
}
first() { head -n 1 "$1" | tr -d ' \t\r'; }
if [ -f .python-version ]; then
  v=$(first .python-version)
  case "$v" in *[!0-9.]* | '') v= ;; *.*.*) ;; *) v="$v.*" ;; esac
  version BP_CPYTHON_VERSION "$v" .python-version
fi
if [ -f .java-version ]; then
  v=$(first .java-version); case "$v" in *[!0-9.]*) v= ;; esac
  version BP_JVM_VERSION "$v" .java-version
elif [ -f pom.xml ]; then
  version BP_JVM_VERSION "$(sed -n 's:.*<java.version>\([0-9.]*\)</java.version>.*:\1:p' pom.xml | head -n 1)" pom.xml
fi
if [ -d /packages ]; then
  umask 077
  mkdir -p /platform/aduana
  if [ -d /packages/binding ]; then
    for dir in /packages/binding/*/; do
      name=$(basename "$dir")
      mkdir -p "/platform/bindings/$name"
      for file in $(ls -A "$dir"); do cat "$dir$file" > "/platform/bindings/$name/$file"; done
    done
  fi
  if [ -d /packages/env ]; then
    for file in $(ls -A /packages/env); do cat "/packages/env/$file" > "$env/$file"; done
  fi
  if [ -f /packages/netrc ]; then
    cat /packages/netrc > /platform/aduana/netrc
    printf '%s' /platform/aduana/netrc > "$env/NETRC"
  fi
  if [ -f /packages/ca.pem ]; then
    # Cargo reads one file and nothing else, so it gets the public certificates too.
    cat /etc/ssl/certs/ca-certificates.crt /packages/ca.pem > /platform/aduana/ca-bundle.pem
    printf '%s' /platform/aduana/ca-bundle.pem > "$env/CARGO_HTTP_CAINFO"
  fi
fi
`

// detectScript tries the add-ons first, then the builder's own buildpacks. What the add-ons
// said is shown only when one of them fits.
const detectScript = `app="/workspace/${CONTEXT:-.}"
if [ -s /extras/order.toml ] && /cnb/lifecycle/detector ` + analyzedFlag + ` -app "$app" -buildpacks /extras/cnb/buildpacks -order /extras/order.toml > /tmp/detect.log 2>&1; then
  cat /tmp/detect.log
  touch /extras/use
  exit 0
fi
set --
if [ -d ` + pnpmBuildpacks + ` ]; then set -- -buildpacks ` + pnpmBuildpacks + `; fi
exec /cnb/lifecycle/detector ` + analyzedFlag + ` -app "$app" "$@"
`

const buildpackScript = `set -- ` + analyzedFlag + ` -app "/workspace/${CONTEXT:-.}"
if [ -f /extras/use ]; then set -- "$@" -buildpacks /extras/cnb/buildpacks
elif [ -d ` + pnpmBuildpacks + ` ]; then set -- "$@" -buildpacks ` + pnpmBuildpacks + `; fi
exec /cnb/lifecycle/builder "$@"
`

// exportScript pushes the image, then says its digest, the base image it used and the runtimes
// buildpacks put in it, which the image's scan can't name. They leave each in a package list
// of its own, except for Java, whose own release file says. The build
// step ran the app's code, which can have replaced the source folder by a link since it was
// first checked. Nothing of it runs anymore, so what's checked here stays that way.
const exportScript = `set -e
` + insideScript + `app=$(inside "/workspace/${CONTEXT:-.}") || say "The source folder ${CONTEXT} isn't in the repo."
/cnb/lifecycle/exporter ` + analyzedFlag + ` -app "$app" "$@"
sed -n 's/^ *digest = "\(sha256:[0-9a-f]\{64\}\)".*/\1/p' /layers/report.toml | head -n 1 > /tmp/digest
base=$(sed -n '/^\[run-image\]/,/^\[/s/^ *reference = "\(.*\)"/\1/p' ` + analyzedFile + ` | head -n 1)
runtimes() {
  grep -rhoE --include=sbom.cdx.json 'pkg:generic/[a-z0-9-]+@v?[0-9][0-9A-Za-z.+_-]*' /layers/sbom/launch 2>/dev/null || true
  for layer in /layers/*/*.toml; do
    release="${layer%.toml}/release"
    if [ -f "$release" ] && grep -Eq '^ *launch *= *true' "$layer"; then
      sed -n 's#^JAVA_VERSION="\([0-9][0-9A-Za-z.+_-]*\)".*#pkg:generic/java@\1#p' "$release"
    fi
  done
}
# Kubernetes keeps 4 KB of what a step leaves.
{ cat /tmp/digest; echo "$base"; runtimes | cut -c1-100 | sed 's#^pkg:generic/##; s#@v#@#' | sort -u | head -n 20; } > /dev/termination-log
if [ -d /out ]; then cp /tmp/digest /out/digest; fi
`

// packageItems says how the sealed package registry logins are laid out under /packages.
// A Secret's keys can't hold slashes, so each value gets a plain key and a path.
func packageItems(secrets map[string][]byte) (map[string][]byte, []corev1.KeyToPath) {
	names := make([]string, 0, len(secrets))
	for k := range secrets {
		if strings.HasPrefix(k, packageBinding) || strings.HasPrefix(k, packageEnv) || k == packageNetrc || k == packageCA {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	data, items := map[string][]byte{}, []corev1.KeyToPath{}
	for i, name := range names {
		// A sealed value comes from the platform, but a path must still stay inside the volume.
		if clean := path.Clean(name); clean != name || strings.Contains(name, "..") {
			continue
		}
		key := fmt.Sprintf("package-%d", i)
		data[key] = secrets[name]
		items = append(items, corev1.KeyToPath{Key: key, Path: name})
	}
	return data, items
}

// envPairs are the build's variables as NAME=value arguments, sorted so the Job is the same
// for the same payload.
func envPairs(p *agentv1.BuildPayload) []string {
	all := map[string]string{}
	for k, v := range p.BuildEnv {
		all[k] = v
	}
	for k, v := range p.BuildArgs {
		all[k] = v
	}
	out := make([]string, 0, len(all))
	for k, v := range all {
		if argName.MatchString(k) && !strings.HasPrefix(k, "GIT_") {
			out = append(out, k+"="+v)
		}
	}
	sort.Strings(out)
	return out
}

// pullPolicy lets a node keep an image named by digest, and checks a tag for a newer one.
func pullPolicy(image string) corev1.PullPolicy {
	if strings.Contains(image, "@sha256:") {
		return corev1.PullIfNotPresent
	}
	return corev1.PullAlways
}

// emptyDockerConfig signs in nowhere.
var emptyDockerConfig = []byte(`{"auths":{}}`)

// pullSecret lets the cluster download the builder, and is nil when the platform sent no
// login for it. It is apart from the build's own Secret because Kubernetes wants its type.
func pullSecret(name string, secrets map[string][]byte) *corev1.Secret {
	config := secrets["pull_config"]
	if len(config) == 0 || !json.Valid(config) {
		return nil
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name + pullSuffix, Namespace: namespace},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: config},
	}
}

// buildpackJob is a build with buildpacks. clone is the same step a Dockerfile build has.
// packages lays out the package registry logins, and pull says whether there is a Secret to
// download the builder with.
func buildpackJob(name string, p *agentv1.BuildPayload, packages []corev1.KeyToPath, pull bool) *batchv1.Job {
	j := job(name, &agentv1.BuildPayload{
		BuildId: p.BuildId, CloneUrl: p.CloneUrl, Branch: p.Branch, Commit: p.Commit, GitUsername: p.GitUsername,
		GitAuth: p.GitAuth, SkipTlsVerify: p.SkipTlsVerify,
	}, false)
	spec := &j.Spec.Template.Spec
	clone := spec.InitContainers[0]

	dir := func(n string) corev1.Volume {
		return corev1.Volume{Name: n, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	}
	mount := func(n, at string) corev1.VolumeMount { return corev1.VolumeMount{Name: n, MountPath: at} }
	readOnly := func(n, at string) corev1.VolumeMount {
		return corev1.VolumeMount{Name: n, MountPath: at, ReadOnly: true}
	}
	spec.Volumes = append(spec.Volumes, dir("layers"), dir("platform"), dir("extras"), dir("analyzed"))
	hasCA := false
	if len(packages) > 0 {
		spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "packages", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name, Items: packages}}})
		for _, item := range packages {
			if item.Path == packageCA {
				hasCA = true
				spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
					Items: []corev1.KeyToPath{{Key: item.Key, Path: packageCA}}}}})
			}
		}
	}
	if pull {
		spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: name + pullSuffix}}
		spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "pull", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name + pullSuffix,
			Items: []corev1.KeyToPath{{Key: corev1.DockerConfigJsonKey, Path: "config.json"}}}}})
	}

	// The steps share files, so all but the scan run as the same user.
	user, yes, no := buildpackUser, true, false
	secure := func(c corev1.Container) corev1.Container {
		c.SecurityContext = &corev1.SecurityContext{
			RunAsUser: &user, RunAsGroup: &user, RunAsNonRoot: &yes, AllowPrivilegeEscalation: &no,
			Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}
		return c
	}
	source := corev1.EnvVar{Name: "CONTEXT", Value: buildContext(p.BuildContext)}
	step := func(n string, command, args []string, env []corev1.EnvVar, mounts ...corev1.VolumeMount) corev1.Container {
		return secure(corev1.Container{
			Name: n, Image: p.BuilderImage, ImagePullPolicy: pullPolicy(p.BuilderImage), Command: append(command, args...),
			Env:          append([]corev1.EnvVar{{Name: "CNB_PLATFORM_API", Value: platformAPI}, {Name: "CNB_NO_COLOR", Value: "true"}, source}, env...),
			VolumeMounts: mounts,
		})
	}
	// certificates lets a step that talks to a registry trust an internal authority as well
	// as the public ones.
	certificates := func(c corev1.Container) corev1.Container {
		if hasCA {
			c.Env = append(c.Env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/registry-ca:/etc/ssl/certs"})
			c.VolumeMounts = append(c.VolumeMounts, readOnly("ca", "/registry-ca"))
		}
		return c
	}
	registry := []corev1.EnvVar{{Name: "DOCKER_CONFIG", Value: "/docker"}}
	if p.InsecureRegistry {
		host, _, _ := strings.Cut(p.Image, "/")
		registry = append(registry, corev1.EnvVar{Name: "CNB_INSECURE_REGISTRIES", Value: host})
	}
	login := readOnly("docker", "/docker")
	workspace, layers, platform := mount("workspace", "/workspace"), mount("layers", "/layers"), mount("platform", "/platform")
	var cache []string
	if p.CacheImage != "" {
		cache = []string{"-cache-image", p.CacheImage}
	}
	analyzed := readOnly("analyzed", "/analyzed")
	analyze := append([]string{"-analyzed", analyzedFile}, cache...)
	if p.BaseImage != "" {
		analyze = append(analyze, "-run-image", p.BaseImage)
	}

	steps := []corev1.Container{secure(clone)}
	if len(p.AddonImages) > 0 {
		c := secure(corev1.Container{
			Name: "addons", Image: addonImage, Command: append([]string{"sh", "-c", addonScript, "addons"}, p.AddonImages...),
			Env: []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}}, VolumeMounts: []corev1.VolumeMount{mount("extras", "/extras")},
		})
		if pull {
			c.Env = append(c.Env, corev1.EnvVar{Name: "DOCKER_CONFIG", Value: "/pull"})
			c.VolumeMounts = append(c.VolumeMounts, readOnly("pull", "/pull"))
		}
		steps = append(steps, certificates(c))
	}
	prepare := step("prepare", []string{"sh", "-c", prepareScript, "prepare"}, envPairs(p), []corev1.EnvVar{
		{Name: "GIT_COMMIT_SHA", Value: p.Commit}, {Name: "GIT_BRANCH", Value: p.Branch},
		{Name: "GIT_REPO_OWNER", Value: p.RepoOwner}, {Name: "GIT_REPO_NAME", Value: p.RepoName},
	}, workspace, platform, mount("extras", "/extras"), readOnly("meta", "/meta"))
	if len(packages) > 0 {
		prepare.VolumeMounts = append(prepare.VolumeMounts, readOnly("packages", "/packages"))
	}
	steps = append(steps, prepare,
		certificates(step("analyze", []string{"/cnb/lifecycle/analyzer"}, append(analyze, p.Image), registry, layers, login, mount("analyzed", "/analyzed"))),
		step("detect", []string{"sh", "-c", detectScript, "detect"}, nil, nil, workspace, layers, platform, mount("extras", "/extras"), analyzed),
		certificates(step("restore", []string{"/cnb/lifecycle/restorer"}, append([]string{"-analyzed", analyzedFile}, cache...), registry, layers, login, mount("analyzed", "/analyzed"))),
		step("build", []string{"sh", "-c", buildpackScript, "build"}, nil, nil, workspace, layers, platform, readOnly("extras", "/extras"), analyzed),
	)
	export := certificates(step(exportStep, []string{"sh", "-c", exportScript, exportStep}, append(append([]string{}, cache...), p.Image), registry, workspace, layers, login, analyzed))
	spec.InitContainers, spec.Containers = steps, []corev1.Container{export}
	return j
}

// stepNames are the steps whose logs make up a build's log, in the order they run.
func stepNames(j *batchv1.Job) []string {
	var out []string
	for _, c := range append(append([]corev1.Container{}, j.Spec.Template.Spec.InitContainers...), j.Spec.Template.Spec.Containers...) {
		if c.Name != scanStep {
			out = append(out, c.Name)
		}
	}
	return out
}

// colors are the terminal color codes that build tools print even without a terminal.
var colors = regexp.MustCompile("\x1b\\[[0-9;]*m")

// failure says in plain words why a step stopped a build. said is what the step left as its
// own explanation.
func failure(step, said string) string {
	if said = strings.TrimSpace(said); said != "" && (step == "prepare" || step == "build" || step == exportStep) {
		return said
	}
	switch step {
	case "detect":
		return "We couldn't tell which language this app uses. Check the source folder, or add a Dockerfile."
	case "addons", "analyze", "restore":
		return "The build couldn't reach an image it needs. Check the build log, or ask your Platform team."
	case rebaseStep:
		return "The base image couldn't be updated. Check the log, or ask your Platform team."
	case exportStep:
		return "The built image couldn't be stored. Check the build log, or ask your Platform team."
	}
	return fmt.Sprintf("The %s step failed. Check the build log.", step)
}
