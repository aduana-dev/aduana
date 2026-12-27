package build

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

// A rebase puts a newer base image under an image that buildpacks made, without the app's
// source and without running any of its code. The lifecycle's own rebaser does it in the
// registry: it writes a new manifest that names the new base image's layers and the app's.

const (
	rebaseStep     = "rebase"
	rebaseDeadline = int64(600)
	// terminationLog is where Kubernetes reads what a container leaves. The rebaser's image
	// has no shell, so it writes its report there itself.
	terminationLog = "/dev/termination-log"
)

// Rebase creates the Job, streams its log through report, and cleans up its credentials.
func Rebase(ctx context.Context, cs kubernetes.Interface, p *agentv1.RebasePayload, secrets map[string][]byte, report func(*agentv1.BuildUpdate)) {
	name := jobName(p.BuildId)
	config := secrets["registry_config"]
	if len(config) == 0 {
		config = emptyDockerConfig
	}
	data := map[string][]byte{"config.json": config}
	if ca := secrets[packageCA]; len(ca) > 0 {
		data[packageCA] = ca
	}
	creds := []*corev1.Secret{{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: data}}
	pull := pullSecret(name, secrets)
	if pull != nil {
		creds = append(creds, pull)
	}
	j := rebaseJob(name, p, len(secrets[packageCA]) > 0, pull != nil)
	run(ctx, cs, p.BuildId, j, creds, func(said string, u *agentv1.BuildUpdate) {
		u.Digest, u.BaseImage = rebasedDigest(said), p.BaseImage
	}, report, func(string) {})
}

var reportDigest = regexp.MustCompile(`(?m)^\s*digest = "(sha256:[0-9a-f]{64})"`)

// rebasedDigest reads the new image's digest from the rebaser's report.
func rebasedDigest(report string) string {
	if m := reportDigest.FindStringSubmatch(report); m != nil {
		return m[1]
	}
	return ""
}

func rebaseJob(name string, p *agentv1.RebasePayload, ca, pull bool) *batchv1.Job {
	user, yes, no := buildpackUser, true, false
	noBackoff, deadlineSeconds, ttl := int32(0), rebaseDeadline, cleanup
	id := strconv.FormatInt(user, 10)
	args := []string{"/cnb/lifecycle/rebaser", "-report", terminationLog, "-previous-image", p.FromImage, "-run-image", p.BaseImage}
	if p.BaseChecked {
		args = append(args, "-force")
	}
	secret := func(volume, key string) corev1.Volume {
		return corev1.Volume{Name: volume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name, Items: []corev1.KeyToPath{{Key: key, Path: key}}}}}
	}
	c := corev1.Container{
		Name: rebaseStep, Image: p.ToolImage, ImagePullPolicy: pullPolicy(p.ToolImage), Command: append(args, p.Image),
		Env: []corev1.EnvVar{{Name: "CNB_PLATFORM_API", Value: platformAPI}, {Name: "CNB_NO_COLOR", Value: "true"}, {Name: "DOCKER_CONFIG", Value: "/docker"},
			// The image doesn't say which user it is for, and the rebaser won't run as root.
			{Name: "CNB_USER_ID", Value: id}, {Name: "CNB_GROUP_ID", Value: id}},
		TerminationMessagePath: terminationLog,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
		},
		SecurityContext: &corev1.SecurityContext{
			RunAsUser: &user, RunAsGroup: &user, RunAsNonRoot: &yes, AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
			Capabilities:   &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		VolumeMounts: []corev1.VolumeMount{{Name: "docker", MountPath: "/docker", ReadOnly: true}, {Name: "tmp", MountPath: "/tmp"}},
	}
	volumes := []corev1.Volume{secret("docker", "config.json"), {Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	if p.InsecureRegistry {
		host, _, _ := strings.Cut(p.Image, "/")
		c.Env = append(c.Env, corev1.EnvVar{Name: "CNB_INSECURE_REGISTRIES", Value: host})
	}
	if ca {
		volumes = append(volumes, secret("ca", packageCA))
		c.Env = append(c.Env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: "/registry-ca:/etc/ssl/certs"})
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "ca", MountPath: "/registry-ca", ReadOnly: true})
	}
	spec := corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, AutomountServiceAccountToken: &no, Volumes: volumes, Containers: []corev1.Container{c},
		SecurityContext: &corev1.PodSecurityContext{FSGroup: &user}}
	if pull {
		spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: name + pullSuffix}}
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: batchv1.JobSpec{BackoffLimit: &noBackoff, ActiveDeadlineSeconds: &deadlineSeconds, TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"aduana.io/build": name}}, Spec: spec}},
	}
}
