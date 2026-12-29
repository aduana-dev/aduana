package build

import (
	"strconv"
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

// scanDeadline bounds a scan Job. Trivy downloads the image's layers and, on a cluster's
// first scan, its Java index of about 1 GB, which can take a while on a slow link.
const scanDeadline = int64(2700)

// RunScan scans one image with a Job of its own and returns what it found. It uses the
// build namespace, which already keeps work that pulls images apart from apps.
//
// The platform sends a scan again when it has no answer and an agent connects. The Job is
// named after the scan, so one that is already there is this scan, started by an agent
// that stopped before it could report: RunScan follows it rather than start another.
//
// The Job owns the Secret with the image's pull credentials. RunScan deletes the Secret
// as soon as the scan ends, and should the agent stop first, the cluster deletes it with
// the Job. An agent that is stopping touches neither: the Job runs on for the agent that
// leads next.
func RunScan(ctx context.Context, cs kubernetes.Interface, p *agentv1.ScanPayload, secrets map[string][]byte) *agentv1.ScanResult {
	name := "scan-" + p.ScanId[:min(18, len(p.ScanId))]
	failed := func(msg string) *agentv1.ScanResult {
		return &agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "failed", Message: msg}
	}
	jobs := cs.BatchV1().Jobs(namespace)
	job, err := jobs.Create(ctx, scanJob(name, p, scanCache(ctx, cs)), metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		slog.InfoContext(ctx, "following a scan that was already started", "scan", p.ScanId)
		job, err = jobs.Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		return failed("The scan couldn't start: " + err.Error())
	}
	defer func() {
		if ctx.Err() != nil {
			return
		}
		if err := cs.CoreV1().Secrets(namespace).Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			slog.WarnContext(ctx, "scan credentials were not removed", "scan", p.ScanId, "error", err)
		}
		dropUnstarted(context.WithoutCancel(ctx), cs, name)
	}()
	config := secrets["registry_config"]
	if len(config) == 0 {
		config = []byte(`{"auths":{}}`)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID}}},
		Data: map[string][]byte{"config.json": config},
	}
	// The pod waits for the Secret, so it may come after the Job. One that is already there
	// was left by the agent that started the scan.
	if _, err := cs.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return failed("The scan couldn't start: " + err.Error())
	}
	pod, err := waitForPod(ctx, cs, name)
	if err != nil {
		return failed("The scan never started. The cluster may be out of capacity.")
	}
	return addEnv(ctx, scan(ctx, cs, pod, p.ScanId), p.Image, config, p.InsecureRegistry)
}

func scanJob(name string, p *agentv1.ScanPayload, cached bool) *batchv1.Job {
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
	j := &batchv1.Job{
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
							{Name: "DOCKER_CONFIG", Value: "/docker"}, {Name: "HOME", Value: "/tmp"}, {Name: "SCAN_SECRETS", Value: strconv.FormatBool(p.ScanSecrets)}},
						SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &noEscalation},
						Resources:       res,
						VolumeMounts:    []corev1.VolumeMount{{Name: "docker", MountPath: "/docker", ReadOnly: true}},
					}},
				},
			},
		},
	}
	if cached {
		spec := &j.Spec.Template.Spec
		useScanCache(spec, &spec.Containers[0])
	}
	return j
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
		r, err := parseScan(stream)
		if err != nil {
			return failed(err.Error())
		}
		return &agentv1.ScanResult{ScanId: id, Kind: "image", Phase: "succeeded", Report: r.sbom,
			SecretsScanned: r.secretsScanned, Secrets: r.secrets, SecretsMessage: r.secretsMessage}
	}
	return failed("The scan never started. The cluster may be out of capacity, or the scanner image can't be pulled.")
}

// scanReport is what a scan step printed.
type scanReport struct {
	sbom           []byte // Gzipped CycloneDX SBOM
	secretsScanned bool
	secrets        []*agentv1.SecretFinding
	secretsMessage string // Why the secrets couldn't be looked for
}

// parseScan reads a scan step's log: the gzipped SBOM printed between markers, and, when
// the step looked for secrets, one line per secret it found.
func parseScan(r io.Reader) (scanReport, error) {
	var out scanReport
	var encoded bytes.Buffer
	inside, done, inSecrets := false, false, false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		raw := scanner.Text()
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, scanFailed):
			reason := strings.TrimSpace(strings.TrimPrefix(line, scanFailed))
			if reason == "" {
				reason = "no reason given"
			}
			return out, errors.New("The scanner couldn't read the image: " + reason)
		case line == sbomBegin:
			inside = true
		case line == sbomEnd && inside:
			inside, done = false, true
		case inside:
			if encoded.Len()+len(line) > maxReport*4/3 {
				return out, errors.New("The image's package list is too large to report.")
			}
			encoded.WriteString(line)
		case strings.HasPrefix(line, secretsFailed):
			out.secretsMessage = "The secret scan failed: " + orDefault(strings.TrimSpace(strings.TrimPrefix(line, secretsFailed)), "no reason given")
		case line == secretsBegin:
			inSecrets = true
		case line == secretsEnd && inSecrets:
			inSecrets, out.secretsScanned = false, true
		case inSecrets:
			if f := parseSecret(raw); f != nil && len(out.secrets) < maxSecrets {
				out.secrets = append(out.secrets, f)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return out, errors.New("The scan's output couldn't be read: " + err.Error())
	}
	if !done {
		return out, errors.New("The scan ended without a result.")
	}
	if inSecrets {
		// The step stopped part way through its list, so the list can't be trusted.
		out.secrets, out.secretsMessage = nil, "The secret scan ended without a result."
	}
	report, err := base64.StdEncoding.DecodeString(encoded.String())
	if err != nil {
		return out, errors.New("The scan's result was damaged: " + err.Error())
	}
	out.sbom = report
	return out, nil
}

// parseSecret reads one line of secretsTemplate's output.
func parseSecret(line string) *agentv1.SecretFinding {
	f := strings.SplitN(strings.TrimRight(line, "\r"), "\t", 7)
	if len(f) != 7 || f[0] != "S" || f[1] == "" {
		return nil
	}
	n, _ := strconv.Atoi(f[5])
	return &agentv1.SecretFinding{RuleId: clip(f[1], 200), Category: clip(f[2], 200), Severity: severity(f[3]),
		File: clip(f[4], 1000), Line: int32(n), Title: clip(f[6], 500)}
}

func severity(s string) string {
	switch s = strings.ToLower(strings.TrimSpace(s)); s {
	case "critical", "high", "medium", "low":
		return s
	}
	return "unknown"
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
