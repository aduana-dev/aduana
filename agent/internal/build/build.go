// Package build runs image builds as native Kubernetes Jobs in the aduana-builds namespace.
package build

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

const (
	namespace  = "aduana-builds"
	gitImage   = "alpine/git:v2.47.2"
	buildImage = "moby/buildkit:v0.35.1-rootless"
	deadline   = int64(1800)
	cleanup    = int32(600)
)

// cloneScript reads the token from a mounted file, so it never sits in the Job spec.
// http.sslVerify=false is added only when the connection is set to skip certificate checks.
// GIT_AUTH=none clones a public repo without credentials, for connections with no token.
const cloneScript = `set -e
git config --global --add safe.directory /workspace
set --
if [ "$SKIP_TLS_VERIFY" = "true" ]; then set -- -c http.sslVerify=false; fi
if [ "$GIT_AUTH" = "none" ]; then
  git "$@" clone -q --no-checkout --depth 50 --branch "$BRANCH" "$CLONE_URL" /workspace
elif [ "$GIT_AUTH" = "bearer" ]; then
  TOKEN=$(cat /creds/git_token)
  git -c "http.extraHeader=Authorization: Bearer $TOKEN" "$@" clone -q --no-checkout --depth 50 --branch "$BRANCH" "$CLONE_URL" /workspace
else
  git -c credential.helper='!f() { echo "username=$GIT_USERNAME"; echo "password=$(cat /creds/git_token)"; }; f' "$@" \
    clone -q --no-checkout --depth 50 --branch "$BRANCH" "$CLONE_URL" /workspace
fi
cd /workspace
# A commit that has run for a while can be older than what was cloned.
if ! git cat-file -e "$COMMIT^{commit}" 2>/dev/null; then
  if [ "$GIT_AUTH" = "bearer" ]; then set -- "$@" -c "http.extraHeader=Authorization: Bearer $TOKEN"
  elif [ "$GIT_AUTH" != "none" ]; then set -- "$@" -c credential.helper='!f() { echo "username=$GIT_USERNAME"; echo "password=$(cat /creds/git_token)"; }; f'; fi
  git "$@" fetch -q --depth 1 origin "$COMMIT" 2>/dev/null || git "$@" fetch -q --unshallow origin "$BRANCH"
fi
git checkout -q "$COMMIT"
echo "Checked out $COMMIT"
# What only the commit knows goes to the build step, outside the build context.
if [ -d /meta ]; then
  git rev-parse HEAD > /meta/GIT_COMMIT_SHA
  git log -1 --format=%an > /meta/GIT_AUTHOR
  git log -1 --format=%B > /meta/GIT_COMMIT_MESSAGE
fi
`

// insideScript gives the scripts that hold the registry login a way to check a folder the repo
// names. A repo can hold links: followed out of the clone, one would lead to the login itself,
// and the image would carry it. inside prints where a folder really is, and fails when that
// isn't in the clone.
const insideScript = `say() { echo "$1"; printf '%s' "$1" > /dev/termination-log; exit 1; }
inside() {
  dir=$(cd -P -- "$1" 2>/dev/null && pwd -P) || return 1
  case "$dir/" in /workspace/*) printf '%s' "$dir" ;; *) return 1 ;; esac
}
`

// buildScript passes the payload's build args, given as its arguments, and the GIT_*
// variables as build args, so a Dockerfile reads them with ARG. The clone step's files win
// over the variables, which only know the payload. CONTEXT is a folder of the repo, and the
// Dockerfile path stays relative to the repo root. TARGET, when set, picks the stage.
const buildScript = `set -e
` + insideScript + `context=$(inside "/workspace/${CONTEXT:-.}") || say "The build context ${CONTEXT} isn't a folder in the repo."
folder=$(inside "$(dirname "/workspace/$DOCKERFILE")") || say "The folder of $DOCKERFILE isn't in the repo."
if [ -n "${TARGET:-}" ]; then set -- "$@" --opt "target=$TARGET"; fi
# The arguments are the --opt build-arg pairs the payload names; the GIT_* ones follow.
for name in ` + gitArgs + `; do
  value=$(printenv "$name" || true)
  if [ -f "/meta/$name" ]; then value=$(cat "/meta/$name"); fi
  set -- "$@" --opt "build-arg:$name=$value"
done
buildctl-daemonless.sh build --frontend dockerfile.v0 \
  --local context="$context" --local dockerfile="$folder" --opt filename="$(basename "$DOCKERFILE")" \
  --output "type=image,name=$IMAGE,push=true,registry.insecure=$INSECURE" --metadata-file /tmp/meta.json "$@"
grep -o '"containerimage.digest": *"sha256:[0-9a-f]\{64\}"' /tmp/meta.json | grep -o 'sha256:[0-9a-f]\{64\}' > /tmp/digest
cat /tmp/digest > /dev/termination-log
if [ -d /out ]; then cp /tmp/digest /out/digest; fi
`

// gitArgs are the build args every build gets, about the commit it builds.
const gitArgs = "GIT_COMMIT_SHA GIT_AUTHOR GIT_BRANCH GIT_REPO_NAME GIT_REPO_OWNER GIT_COMMIT_MESSAGE"

// scanScript lists the pushed image's packages as a CycloneDX SBOM and prints it, gzipped
// and base64-encoded, between markers. With SCAN_SECRETS=true it then looks for secrets
// left in the image's files and prints one line per finding: rule, category, severity,
// file, line and title, never the secret itself. It always exits 0: what it found is
// reported, and whether that matters is the platform's call.
//
// With the shared cache mounted at /cache, it refreshes Trivy's Java index there first, one
// pod at a time, and scans with that copy. Scans hold the lock shared, so the index isn't
// replaced under them.
const scanScript = `set -u
REF="${IMAGE_REF:-$IMAGE_REPO@$(cat /out/digest 2>/dev/null)}"
TRIVY="trivy"
JAVA_DB=""
if [ -d ` + scanCacheMount + ` ] && [ -w ` + scanCacheMount + ` ]; then
  echo "Updating the shared Java index"
  if flock ` + scanCacheMount + `/.lock trivy image --quiet --cache-dir ` + scanCacheMount + ` --download-java-db-only 2>/tmp/javadb.err; then
    mkdir -p /tmp/trivy && ln -sfn ` + scanCacheMount + `/java-db /tmp/trivy/java-db
    TRIVY="flock -s ` + scanCacheMount + `/.lock trivy"
    JAVA_DB="--skip-java-db-update"
  else
    echo "The shared Java index couldn't be updated: $(tail -c 300 /tmp/javadb.err | tr '\n' ' ')"
  fi
fi
set -- --quiet --cache-dir /tmp/trivy --image-src remote --format cyclonedx --output /tmp/sbom.json $JAVA_DB
if [ "$INSECURE" = "true" ]; then set -- "$@" --insecure; fi
echo "Scanning $REF"
if $TRIVY image "$@" "$REF" 2>/tmp/scan.err; then
  echo "` + sbomBegin + `"
  gzip -c /tmp/sbom.json | base64 | fold -w 76
  echo "` + sbomEnd + `"
else
  echo "` + scanFailed + `$(tail -c 600 /tmp/scan.err | tr '\n' ' ')"
  exit 0
fi
if [ "${SCAN_SECRETS:-false}" = "true" ]; then
  cat > /tmp/secrets.tpl <<'TEMPLATE'
` + secretsTemplate + `
TEMPLATE
  set -- --quiet --cache-dir /tmp/trivy --image-src remote --scanners secret --format template --template @/tmp/secrets.tpl --output /tmp/secrets.txt $JAVA_DB
  if [ "$INSECURE" = "true" ]; then set -- "$@" --insecure; fi
  echo "Looking for secrets in $REF"
  if $TRIVY image "$@" "$REF" 2>/tmp/secrets.err; then
    echo "` + secretsBegin + `"
    head -n ` + maxSecretsStr + ` /tmp/secrets.txt
    echo "` + secretsEnd + `"
  else
    echo "` + secretsFailed + `$(tail -c 600 /tmp/secrets.err | tr '\n' ' ')"
  fi
fi
`

// secretsTemplate prints one tab-separated line per secret Trivy found. Trivy's own JSON
// would carry the matched line, masked; the template keeps it out of logs altogether.
// Trivy runs a template against the report's list of results, not the report, so it
// ranges over "." rather than ".Results".
const secretsTemplate = `{{- range . }}{{- $file := .Target }}{{- range .Secrets }}` +
	`{{ printf "S\t%s\t%s\t%s\t%s\t%d\t%s\n" .RuleID .Category .Severity $file .StartLine .Title }}` +
	`{{- end }}{{- end }}`

const (
	sbomBegin     = "::aduana-sbom::"
	sbomEnd       = "::aduana-sbom-end::"
	scanFailed    = "::aduana-scan-failed::"
	secretsBegin  = "::aduana-secrets::"
	secretsEnd    = "::aduana-secrets-end::"
	secretsFailed = "::aduana-secrets-failed::"
	scanStep      = "scan-image"
	// maxSecrets bounds how many secret findings one scan reports.
	maxSecrets    = 500
	maxSecretsStr = "500"
	// maxReport keeps a report under the platform's message size limit.
	maxReport = 30 << 20
)

// Run creates the Job, streams its logs through report, and cleans up its credentials.
// When the payload names a scanner, the built image is scanned after the build succeeds,
// and the result goes to reportScan.
func Run(ctx context.Context, cs kubernetes.Interface, p *agentv1.BuildPayload, secrets map[string][]byte, report func(*agentv1.BuildUpdate), reportScan func(*agentv1.ScanResult)) {
	name := jobName(p.BuildId)
	creds := []*corev1.Secret{{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Data:       map[string][]byte{"git_token": secrets["git_token"], "config.json": secrets["registry_config"]},
	}}
	var j *batchv1.Job
	if p.Builder == builderBuildpacks {
		data, items := packageItems(secrets)
		maps.Copy(creds[0].Data, data)
		pull := pullSecret(name, secrets)
		if pull != nil {
			creds = append(creds, pull)
		}
		j = buildpackJob(name, p, items, pull != nil)
	} else {
		j = dockerfileJob(name, p)
	}
	addScan(j, p, p.TrivyImage != "" && scanCache(ctx, cs))

	// The build says which image it made, and the scan of that image what it sets.
	digest := ""
	built := func(u *agentv1.BuildUpdate) {
		if u.Digest != "" {
			digest = u.Digest
		}
		report(u)
	}
	run(ctx, cs, p.BuildId, j, creds, readExport, built, func(pod string) {
		if p.TrivyImage != "" {
			reportScan(addEnv(ctx, scan(ctx, cs, pod, p.BuildId), repository(p.Image)+"@"+digest, secrets["registry_config"], p.InsecureRegistry))
		}
	})
}

// run creates a build's Job and the Secrets it reads, streams its log through report and
// says how it ended. read fills in the result from what the step that pushes the image left,
// starting with the image's digest. Once the image is pushed, then follows what the pod still
// does, such as its scan. The clean-up comes last: it would take the Job from under a scan
// that hasn't started.
func run(ctx context.Context, cs kubernetes.Interface, id string, j *batchv1.Job, creds []*corev1.Secret, read func(said string, u *agentv1.BuildUpdate),
	report func(*agentv1.BuildUpdate), then func(pod string)) {
	fail := func(msg string) { report(&agentv1.BuildUpdate{BuildId: id, Phase: "failed", Message: msg}) }
	// Only what this build created is removed: a Secret that was already there belongs to a
	// build under way.
	var created []*corev1.Secret
	defer func() {
		for _, c := range created {
			err := cs.CoreV1().Secrets(namespace).Delete(context.WithoutCancel(ctx), c.Name, metav1.DeleteOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				report(&agentv1.BuildUpdate{BuildId: id, Phase: "running", Log: "warning: build credentials were not removed\n"})
			}
		}
		if len(created) == len(creds) {
			dropUnstarted(context.WithoutCancel(ctx), cs, j.Name)
		}
	}()
	for _, c := range creds {
		if _, err := cs.CoreV1().Secrets(namespace).Create(ctx, c, metav1.CreateOptions{}); err != nil {
			fail("The build couldn't start: " + err.Error())
			return
		}
		created = append(created, c)
	}
	if _, err := cs.BatchV1().Jobs(namespace).Create(ctx, j, metav1.CreateOptions{}); err != nil {
		fail("The build couldn't start: " + err.Error())
		return
	}
	pod, err := waitForPod(ctx, cs, j.Name)
	if err != nil {
		fail(err.Error())
		return
	}
	steps := stepNames(j)
	for _, c := range steps {
		streamLogs(ctx, cs, pod, c, id, report)
	}
	if finish(ctx, cs, pod, id, steps[len(steps)-1], read, report) {
		then(pod)
	}
}

// readExport reads what a build's last step leaves: the digest and, for buildpacks, the base
// image on a second line and a runtime on each one after it.
func readExport(said string, u *agentv1.BuildUpdate) {
	lines := strings.Split(strings.TrimSpace(said), "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		switch {
		case i == 0:
			u.Digest = line
		case i == 1:
			u.BaseImage = line
		case line != "":
			u.Runtimes = append(u.Runtimes, line)
		}
	}
}

// buildID is the form of a build's id. Anything else names no build Job.
var buildID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func jobName(id string) string { return "build-" + id[:min(18, len(id))] }

// Stop deletes a build's Job, and with it the build's pod. A Job that is already gone,
// or was never created, is fine.
func Stop(ctx context.Context, cs kubernetes.Interface, id string) error {
	if !buildID.MatchString(id) {
		return fmt.Errorf("invalid build id %q", id)
	}
	background := metav1.DeletePropagationBackground
	err := cs.BatchV1().Jobs(namespace).Delete(ctx, jobName(id), metav1.DeleteOptions{PropagationPolicy: &background})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// job is a Dockerfile build, with its scan when the payload names a scanner.
func job(name string, p *agentv1.BuildPayload, cached bool) *batchv1.Job {
	j := dockerfileJob(name, p)
	addScan(j, p, cached)
	return j
}

func dockerfileJob(name string, p *agentv1.BuildPayload) *batchv1.Job {
	user, group := int64(1000), int64(1000)
	noBackoff, deadlineSeconds, ttl := int32(0), deadline, cleanup
	noToken := false
	workspace := corev1.VolumeMount{Name: "workspace", MountPath: "/workspace"}
	meta := corev1.VolumeMount{Name: "meta", MountPath: "/meta"}
	insecure := "false"
	if p.InsecureRegistry {
		insecure = "true"
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: batchv1.JobSpec{
			BackoffLimit: &noBackoff, ActiveDeadlineSeconds: &deadlineSeconds, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"aduana.io/build": name}},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: &noToken,
					SecurityContext: &corev1.PodSecurityContext{RunAsUser: &user, RunAsGroup: &group, FSGroup: &group},
					Volumes: []corev1.Volume{
						{Name: "workspace", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						{Name: "meta", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
							Items: []corev1.KeyToPath{{Key: "git_token", Path: "git_token"}}}}},
						{Name: "docker", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
							Items: []corev1.KeyToPath{{Key: "config.json", Path: "config.json"}}}}},
					},
					InitContainers: []corev1.Container{{
						Name: "clone", Image: gitImage, Command: []string{"sh", "-c", cloneScript},
						Env: []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}, {Name: "CLONE_URL", Value: p.CloneUrl}, {Name: "BRANCH", Value: p.Branch},
							{Name: "COMMIT", Value: p.Commit}, {Name: "GIT_USERNAME", Value: p.GitUsername}, {Name: "GIT_AUTH", Value: p.GitAuth}, {Name: "SKIP_TLS_VERIFY", Value: skipTLS(p)}},
						VolumeMounts: []corev1.VolumeMount{workspace, meta, {Name: "creds", MountPath: "/creds", ReadOnly: true}},
					}},
					Containers: []corev1.Container{{
						Name: "build", Image: buildImage, Command: append([]string{"sh", "-c", buildScript, "build"}, buildArgs(p)...),
						Env: []corev1.EnvVar{{Name: "IMAGE", Value: p.Image}, {Name: "DOCKERFILE", Value: p.Dockerfile}, {Name: "INSECURE", Value: insecure},
							{Name: "CONTEXT", Value: buildContext(p.BuildContext)}, {Name: "TARGET", Value: target(p.Target)},
							{Name: "DOCKER_CONFIG", Value: "/docker"}, {Name: "BUILDKITD_FLAGS", Value: "--oci-worker-no-process-sandbox"},
							{Name: "GIT_COMMIT_SHA", Value: p.Commit}, {Name: "GIT_BRANCH", Value: p.Branch},
							{Name: "GIT_REPO_OWNER", Value: p.RepoOwner}, {Name: "GIT_REPO_NAME", Value: p.RepoName}},
						SecurityContext: &corev1.SecurityContext{
							SeccompProfile:  &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
							AppArmorProfile: &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
						},
						Resources:    corev1.ResourceRequirements{},
						VolumeMounts: []corev1.VolumeMount{workspace, {Name: "meta", MountPath: "/meta", ReadOnly: true}, {Name: "docker", MountPath: "/docker", ReadOnly: true}},
					}},
				},
			},
		},
	}
}

// addScan adds the scan of the pushed image when the payload names a scanner. The step that
// pushes the image becomes the last init container and passes the digest on through /out,
// and the scan is the Job's only container.
func addScan(j *batchv1.Job, p *agentv1.BuildPayload, cached bool) {
	if p.TrivyImage == "" {
		return
	}
	insecure := strconv.FormatBool(p.InsecureRegistry)
	spec := &j.Spec.Template.Spec
	out := corev1.VolumeMount{Name: "out", MountPath: "/out"}
	spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "out", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	b := spec.Containers[0]
	b.VolumeMounts = append(b.VolumeMounts, out)
	spec.InitContainers = append(spec.InitContainers, b)
	out.ReadOnly = true
	spec.Containers = []corev1.Container{{
		Name: scanStep, Image: p.TrivyImage, Command: []string{"sh", "-c", scanScript},
		Env: []corev1.EnvVar{{Name: "IMAGE_REPO", Value: repository(p.Image)}, {Name: "INSECURE", Value: insecure},
			{Name: "DOCKER_CONFIG", Value: "/docker"}, {Name: "HOME", Value: "/tmp"}, {Name: "SCAN_SECRETS", Value: strconv.FormatBool(p.ScanSecrets)}},
		Resources:    scanResources(p),
		VolumeMounts: []corev1.VolumeMount{out, {Name: "docker", MountPath: "/docker", ReadOnly: true}},
	}}
	if cached {
		useScanCache(spec, &spec.Containers[0])
	}
}

// repository drops the tag from an image reference, keeping a registry port.
var argName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildArgs turns the payload's build args into buildctl options, sorted so the Job is
// the same for the same payload. They are arguments, never shell text.
func buildArgs(p *agentv1.BuildPayload) []string {
	names := make([]string, 0, len(p.BuildArgs))
	for k := range p.BuildArgs {
		if argName.MatchString(k) && !strings.HasPrefix(k, "GIT_") {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	out := make([]string, 0, 2*len(names))
	for _, k := range names {
		out = append(out, "--opt", "build-arg:"+k+"="+p.BuildArgs[k])
	}
	return out
}

// buildContext keeps the context inside the clone; anything else builds from its root.
func buildContext(dir string) string {
	clean := path.Clean("/" + strings.TrimSpace(dir))
	if clean == "/" {
		return "."
	}
	return strings.TrimPrefix(clean, "/")
}

var stageName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// target passes a valid stage name and drops anything else.
func target(name string) string {
	if stageName.MatchString(name) {
		return name
	}
	return ""
}

func repository(image string) string {
	slash := strings.LastIndex(image, "/")
	if i := strings.LastIndex(image, ":"); i > slash {
		return image[:i]
	}
	return image
}

func scanResources(p *agentv1.BuildPayload) corev1.ResourceRequirements {
	var r corev1.ResourceRequirements
	if q, err := resource.ParseQuantity(p.ScanStorageRequest); err == nil {
		r.Requests = corev1.ResourceList{corev1.ResourceEphemeralStorage: q}
	}
	if q, err := resource.ParseQuantity(p.ScanStorageLimit); err == nil {
		r.Limits = corev1.ResourceList{corev1.ResourceEphemeralStorage: q}
	}
	return r
}

// startWait is how many seconds a Job's pod may take to get a node. Tests shorten it.
var startWait = 300

func waitForPod(ctx context.Context, cs kubernetes.Interface, name string) (string, error) {
	for range startWait {
		pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "aduana.io/build=" + name})
		// Before a pod has a node, Kubernetes answers a request for its logs with an empty
		// log rather than an error, which reads as a step that ended without printing
		// anything. A pod can wait a while for one, such as while its volume is created.
		if err == nil && len(pods.Items) > 0 && pods.Items[0].Spec.NodeName != "" {
			return pods.Items[0].Name, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return "", fmt.Errorf("the build never started; the cluster may be out of capacity")
}

// dropUnstarted deletes a Job whose pod hasn't started. Its credentials are gone by now, so
// the pod would wait for them until the Job's deadline. A Job that ran is left for its TTL.
func dropUnstarted(ctx context.Context, cs kubernetes.Interface, name string) {
	pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "aduana.io/build=" + name})
	if err == nil && len(pods.Items) > 0 && pods.Items[0].Status.Phase != corev1.PodPending {
		return
	}
	background := metav1.DeletePropagationBackground
	err = cs.BatchV1().Jobs(namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &background})
	if err != nil && !apierrors.IsNotFound(err) {
		slog.WarnContext(ctx, "a job that never started was not removed", "job", name, "error", err)
	}
}

// streamLogs follows one container, retrying while it is still starting.
func streamLogs(ctx context.Context, cs kubernetes.Interface, pod, container, id string, report func(*agentv1.BuildUpdate)) {
	for range 300 {
		stream, err := cs.CoreV1().Pods(namespace).GetLogs(pod, &corev1.PodLogOptions{Container: container, Follow: true}).Stream(ctx)
		if err != nil {
			if p, e := cs.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{}); e == nil && p.Status.Phase == corev1.PodFailed {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		defer stream.Close()
		var chunk strings.Builder
		last := time.Now()
		scanner := bufio.NewScanner(stream)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			chunk.WriteString(colors.ReplaceAllString(scanner.Text(), "") + "\n")
			if time.Since(last) > time.Second || chunk.Len() > 16*1024 {
				report(&agentv1.BuildUpdate{BuildId: id, Phase: "running", Log: chunk.String()})
				chunk.Reset()
				last = time.Now()
			}
		}
		if chunk.Len() > 0 {
			report(&agentv1.BuildUpdate{BuildId: id, Phase: "running", Log: chunk.String()})
		}
		return
	}
}

// finish reports how the build ended, and says whether it succeeded. last is the step that
// pushes the image, and read fills in the result from what it left.
func finish(ctx context.Context, cs kubernetes.Interface, pod, id, last string, read func(said string, u *agentv1.BuildUpdate), report func(*agentv1.BuildUpdate)) bool {
	for range 60 {
		p, err := cs.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		if err == nil {
			for _, c := range append(p.Status.InitContainerStatuses, p.Status.ContainerStatuses...) {
				t := c.State.Terminated
				if t == nil {
					continue
				}
				if t.ExitCode != 0 {
					report(&agentv1.BuildUpdate{BuildId: id, Phase: "failed", Message: failure(c.Name, t.Message)})
					return false
				}
				if c.Name == last {
					u := &agentv1.BuildUpdate{BuildId: id, Phase: "succeeded"}
					read(t.Message, u)
					report(u)
					return true
				}
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
	report(&agentv1.BuildUpdate{BuildId: id, Phase: "failed", Message: "The build's result couldn't be read."})
	return false
}

// skipTLS is "true" only when the connection chose to skip certificate checks.
func skipTLS(p *agentv1.BuildPayload) string {
	if p.SkipTlsVerify {
		return "true"
	}
	return "false"
}
