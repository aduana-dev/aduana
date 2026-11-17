package build

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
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

// scanDeadline bounds a scan Job; Trivy only downloads the image's layers.
const scanDeadline = int64(900)

// RunScan scans one image with a Job of its own and returns what it found. It uses the
// build namespace, which already keeps work that pulls images apart from apps.
func RunScan(ctx context.Context, cs kubernetes.Interface, p *agentv1.ScanPayload, secrets map[string][]byte) *agentv1.ScanResult {
	name := "scan-" + p.ScanId[:min(18, len(p.ScanId))]
	failed := func(msg string) *agentv1.ScanResult {
		return &agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "failed", Message: msg}
	}
	config := secrets["registry_config"]
	if len(config) == 0 {
		config = []byte(`{"auths":{}}`)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Data:       map[string][]byte{"config.json": config},
	}
	if _, err := cs.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		return failed("The scan couldn't start: " + err.Error())
	}
	defer func() {
		if err := cs.CoreV1().Secrets(namespace).Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			slog.Warn("scan credentials were not removed", "scan", p.ScanId, "error", err)
		}
	}()
	if _, err := cs.BatchV1().Jobs(namespace).Create(ctx, scanJob(name, p), metav1.CreateOptions{}); err != nil {
		return failed("The scan couldn't start: " + err.Error())
	}
	pod, err := waitForPod(ctx, cs, name)
	if err != nil {
		return failed("The scan never started. The cluster may be out of capacity.")
	}
	return scan(ctx, cs, pod, p.ScanId)
}

func scanJob(name string, p *agentv1.ScanPayload) *batchv1.Job {
	user, group := int64(1000), int64(1000)
	noBackoff, deadlineSeconds, ttl := int32(0), scanDeadline, cleanup
	noToken, noEscalation := false, false
	insecure := "false"
	if p.InsecureRegistry {
		insecure = "true"
	}
	var res corev1.ResourceRequirements
	if q, err := resource.ParseQuantity(p.StorageRequest); err == nil {
		res.Requests = corev1.ResourceList{corev1.ResourceEphemeralStorage: q}
	}
	if q, err := resource.ParseQuantity(p.StorageLimit); err == nil {
		res.Limits = corev1.ResourceList{corev1.ResourceEphemeralStorage: q}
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
					Volumes: []corev1.Volume{{Name: "docker", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name,
						Items: []corev1.KeyToPath{{Key: "config.json", Path: "config.json"}}}}}},
					Containers: []corev1.Container{{
						Name: scanStep, Image: p.TrivyImage, Command: []string{"sh", "-c", scanScript},
						Env: []corev1.EnvVar{{Name: "IMAGE_REF", Value: p.Image}, {Name: "INSECURE", Value: insecure},
							{Name: "DOCKER_CONFIG", Value: "/docker"}, {Name: "HOME", Value: "/tmp"}},
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &noEscalation},
						Resources:       res,
						VolumeMounts:    []corev1.VolumeMount{{Name: "docker", MountPath: "/docker", ReadOnly: true}},
					}},
				},
			},
		},
	}
}

// scan waits for the scan-image step and reads its report from the step's log.
func scan(ctx context.Context, cs kubernetes.Interface, pod, id string) *agentv1.ScanResult {
	failed := func(msg string) *agentv1.ScanResult {
		return &agentv1.ScanResult{ScanId: id, Kind: "image", Phase: "failed", Message: msg}
	}
	for range 300 {
		stream, err := cs.CoreV1().Pods(namespace).GetLogs(pod, &corev1.PodLogOptions{Container: scanStep, Follow: true}).Stream(ctx)
		if err != nil {
			if p, e := cs.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{}); e == nil && p.Status.Phase == corev1.PodFailed {
				return failed("The scan didn't run. The build may have hit its time limit.")
			}
			select {
			case <-ctx.Done():
				return failed("The agent stopped before the scan finished.")
			case <-time.After(time.Second):
			}
			continue
		}
		defer stream.Close()
		report, err := parseScan(stream)
		if err != nil {
			return failed(err.Error())
		}
		return &agentv1.ScanResult{ScanId: id, Kind: "image", Phase: "succeeded", Report: report}
	}
	return failed("The scan never started. The cluster may be out of capacity, or the scanner image can't be pulled.")
}

// parseScan reads a scan step's log and returns the gzipped SBOM printed between markers.
func parseScan(r io.Reader) ([]byte, error) {
	var encoded bytes.Buffer
	inside, done := false, false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, scanFailed):
			reason := strings.TrimSpace(strings.TrimPrefix(line, scanFailed))
			if reason == "" {
				reason = "no reason given"
			}
			return nil, errors.New("The scanner couldn't read the image: " + reason)
		case line == sbomBegin:
			inside = true
		case line == sbomEnd && inside:
			inside, done = false, true
		case inside:
			if encoded.Len()+len(line) > maxReport*4/3 {
				return nil, errors.New("The image's package list is too large to report.")
			}
			encoded.WriteString(line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, errors.New("The scan's output couldn't be read: " + err.Error())
	}
	if !done {
		return nil, errors.New("The scan ended without a result.")
	}
	report, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil {
		return nil, errors.New("The scan's result was damaged: " + err.Error())
	}
	return report, nil
}
