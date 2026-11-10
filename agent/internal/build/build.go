// Package build runs image builds as native Kubernetes Jobs in the aduana-builds namespace.
package build

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

const (
	namespace  = "aduana-builds"
	gitImage   = "alpine/git:v2.47.2"
	buildImage = "moby/buildkit:v0.21.1-rootless"
	deadline   = int64(1800)
	cleanup    = int32(600)
)

// cloneScript reads the token from a mounted file, so it never sits in the Job spec.
// http.sslVerify=false is added only when the connection is set to skip certificate checks.
const cloneScript = `set -e
git config --global --add safe.directory /workspace
set --
if [ "$SKIP_TLS_VERIFY" = "true" ]; then set -- -c http.sslVerify=false; fi
TOKEN=$(cat /creds/git_token)
if [ "$GIT_AUTH" = "bearer" ]; then
  git -c "http.extraHeader=Authorization: Bearer $TOKEN" "$@" clone -q --no-checkout --depth 50 --branch "$BRANCH" "$CLONE_URL" /workspace
else
  git -c credential.helper='!f() { echo "username=$GIT_USERNAME"; echo "password=$(cat /creds/git_token)"; }; f' "$@" \
    clone -q --no-checkout --depth 50 --branch "$BRANCH" "$CLONE_URL" /workspace
fi
cd /workspace
git checkout -q "$COMMIT"
echo "Checked out $COMMIT"
`

const buildScript = `set -e
buildctl-daemonless.sh build --frontend dockerfile.v0 \
  --local context=/workspace --local dockerfile="/workspace/$(dirname "$DOCKERFILE")" --opt filename="$(basename "$DOCKERFILE")" \
  --output "type=image,name=$IMAGE,push=true,registry.insecure=$INSECURE" --metadata-file /tmp/meta.json
grep -o '"containerimage.digest": *"sha256:[0-9a-f]\{64\}"' /tmp/meta.json | grep -o 'sha256:[0-9a-f]\{64\}' > /dev/termination-log
`

// Run creates the Job, streams its logs through report, and cleans up its credentials.
func Run(ctx context.Context, cs kubernetes.Interface, p *agentv1.BuildPayload, secrets map[string][]byte, report func(*agentv1.BuildUpdate)) {
	name := "build-" + p.BuildId[:18]
	fail := func(msg string) { report(&agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "failed", Message: msg}) }

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Data:       map[string][]byte{"git_token": secrets["git_token"], "config.json": secrets["registry_config"]},
	}
	if _, err := cs.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		fail("The build couldn't start: " + err.Error())
		return
	}
	defer func() {
		err := cs.CoreV1().Secrets(namespace).Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			report(&agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "running", Log: "warning: build credentials were not removed\n"})
		}
	}()
	if _, err := cs.BatchV1().Jobs(namespace).Create(ctx, job(name, p), metav1.CreateOptions{}); err != nil {
		fail("The build couldn't start: " + err.Error())
		return
	}

	pod, err := waitForPod(ctx, cs, name)
	if err != nil {
		fail(err.Error())
		return
	}
	for _, c := range []string{"clone", "build"} {
		streamLogs(ctx, cs, pod, c, p.BuildId, report)
	}
	finish(ctx, cs, pod, p.BuildId, report)
}

func job(name string, p *agentv1.BuildPayload) *batchv1.Job {
	user, group := int64(1000), int64(1000)
	noBackoff, deadlineSeconds, ttl := int32(0), deadline, cleanup
	noToken := false
	workspace := corev1.VolumeMount{Name: "workspace", MountPath: "/workspace"}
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
						{Name: "creds", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
							Items: []corev1.KeyToPath{{Key: "git_token", Path: "git_token"}}}}},
						{Name: "docker", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
							Items: []corev1.KeyToPath{{Key: "config.json", Path: "config.json"}}}}},
					},
					InitContainers: []corev1.Container{{
						Name: "clone", Image: gitImage, Command: []string{"sh", "-c", cloneScript},
						Env: []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}, {Name: "CLONE_URL", Value: p.CloneUrl}, {Name: "BRANCH", Value: p.Branch},
							{Name: "COMMIT", Value: p.Commit}, {Name: "GIT_USERNAME", Value: p.GitUsername}, {Name: "GIT_AUTH", Value: p.GitAuth}, {Name: "SKIP_TLS_VERIFY", Value: skipTLS(p)}},
						VolumeMounts: []corev1.VolumeMount{workspace, {Name: "creds", MountPath: "/creds", ReadOnly: true}},
					}},
					Containers: []corev1.Container{{
						Name: "build", Image: buildImage, Command: []string{"sh", "-c", buildScript},
						Env: []corev1.EnvVar{{Name: "IMAGE", Value: p.Image}, {Name: "DOCKERFILE", Value: p.Dockerfile}, {Name: "INSECURE", Value: insecure},
							{Name: "DOCKER_CONFIG", Value: "/docker"}, {Name: "BUILDKITD_FLAGS", Value: "--oci-worker-no-process-sandbox"}},
						SecurityContext: &corev1.SecurityContext{
							SeccompProfile:  &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
							AppArmorProfile: &corev1.AppArmorProfile{Type: corev1.AppArmorProfileTypeUnconfined},
						},
						Resources:    corev1.ResourceRequirements{},
						VolumeMounts: []corev1.VolumeMount{workspace, {Name: "docker", MountPath: "/docker", ReadOnly: true}},
					}},
				},
			},
		},
	}
}

func waitForPod(ctx context.Context, cs kubernetes.Interface, name string) (string, error) {
	for range 120 {
		pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "aduana.io/build=" + name})
		if err == nil && len(pods.Items) > 0 {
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
			chunk.WriteString(scanner.Text() + "\n")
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

func finish(ctx context.Context, cs kubernetes.Interface, pod, id string, report func(*agentv1.BuildUpdate)) {
	for range 60 {
		p, err := cs.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		if err == nil {
			for _, c := range append(p.Status.InitContainerStatuses, p.Status.ContainerStatuses...) {
				t := c.State.Terminated
				if t == nil {
					continue
				}
				if t.ExitCode != 0 {
					report(&agentv1.BuildUpdate{BuildId: id, Phase: "failed", Message: fmt.Sprintf("The %s step failed. Check the build log.", c.Name)})
					return
				}
				if c.Name == "build" {
					report(&agentv1.BuildUpdate{BuildId: id, Phase: "succeeded", Digest: strings.TrimSpace(t.Message)})
					return
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	report(&agentv1.BuildUpdate{BuildId: id, Phase: "failed", Message: "The build's result couldn't be read."})
}

// skipTLS is "true" only when the connection chose to skip certificate checks.
func skipTLS(p *agentv1.BuildPayload) string {
	if p.SkipTlsVerify {
		return "true"
	}
	return "false"
}
