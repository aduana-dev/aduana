// Package telemetrystatus reports the state of the telemetry DaemonSet the cluster bundle
// deploys when observability is on, so operators can see whether it's running.
package telemetrystatus

import (
	"context"
	"log/slog"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

// The DaemonSet the platform renders (render.addTelemetry in the backend).
const (
	Name      = "aduana-telemetry"
	Namespace = "aduana-telemetry"
	selector  = "app=aduana-telemetry"
)

const (
	every      = time.Minute
	maxPods    = 20
	maxMessage = 300
)

// Run sends a snapshot every minute until ctx ends. send fails while disconnected; the
// next tick tries again.
func Run(ctx context.Context, cs kubernetes.Interface, send func(*agentv1.TelemetryStatus) error) {
	t := time.NewTicker(every)
	defer t.Stop()
	warned := false
	for {
		s, err := Read(ctx, cs)
		if err != nil {
			if !warned && ctx.Err() == nil {
				slog.WarnContext(ctx, "telemetry status unavailable", "err", err)
				warned = true
			}
		} else {
			_ = send(s)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Read gets the DaemonSet and its pods. A missing DaemonSet reports as not found.
func Read(ctx context.Context, cs kubernetes.Interface) (*agentv1.TelemetryStatus, error) {
	ds, err := cs.AppsV1().DaemonSets(Namespace).Get(ctx, Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &agentv1.TelemetryStatus{}, nil
	}
	if err != nil {
		return nil, err
	}
	pods, err := cs.CoreV1().Pods(Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	return Status(ds, pods.Items), nil
}

// Status sums up the DaemonSet and its pods.
func Status(ds *appsv1.DaemonSet, pods []corev1.Pod) *agentv1.TelemetryStatus {
	s := &agentv1.TelemetryStatus{
		Found: true, Desired: ds.Status.DesiredNumberScheduled, Ready: ds.Status.NumberReady,
		Updated: ds.Status.UpdatedNumberScheduled, Available: ds.Status.NumberAvailable,
	}
	for _, p := range pods {
		s.Pods = append(s.Pods, pod(p))
	}
	// The ones that need attention first, then by name.
	slices.SortFunc(s.Pods, func(a, b *agentv1.TelemetryPod) int {
		if a.Ready != b.Ready {
			if a.Ready {
				return 1
			}
			return -1
		}
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	if len(s.Pods) > maxPods {
		s.Pods = s.Pods[:maxPods]
	}
	return s
}

func pod(p corev1.Pod) *agentv1.TelemetryPod {
	out := &agentv1.TelemetryPod{Name: p.Name, Node: p.Spec.NodeName}
	out.Ready = p.Status.Phase == corev1.PodRunning
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			out.Ready = c.Status == corev1.ConditionTrue
		}
	}
	for _, c := range p.Status.ContainerStatuses {
		out.Restarts += c.RestartCount
		if out.Reason != "" {
			continue
		}
		switch {
		case c.State.Waiting != nil:
			out.Reason, out.Message = c.State.Waiting.Reason, c.State.Waiting.Message
		case !c.Ready && c.LastTerminationState.Terminated != nil:
			out.Reason, out.Message = c.LastTerminationState.Terminated.Reason, c.LastTerminationState.Terminated.Message
		}
	}
	if out.Reason == "" && !out.Ready && p.Status.Phase == corev1.PodPending {
		out.Reason, out.Message = "Pending", p.Status.Message
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue {
				out.Reason, out.Message = c.Reason, c.Message
			}
		}
	}
	if len(out.Message) > maxMessage {
		out.Message = out.Message[:maxMessage]
	}
	return out
}
