// Package status watches aduana workloads and reports what changed.
package status

import (
	"context"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	agentv1 "aduana/proto/agent/v1"
)

const (
	labelManaged = "aduana.io/managed"
	labelAppID   = "aduana.io/app-id"
	flushEvery   = 2 * time.Second
)

// Watcher batches changes, so that a rollout sends a few updates rather than one per pod.
type Watcher struct {
	deployments cache.Indexer
	pods        cache.Indexer

	mu   sync.Mutex
	sent map[string]*agentv1.WorkloadStatus
}

// Run watches until ctx ends. send delivers a batch; it fails while disconnected.
func Run(ctx context.Context, cs kubernetes.Interface, w *Watcher, send func([]*agentv1.WorkloadStatus) error) {
	factory := informers.NewSharedInformerFactoryWithOptions(cs, 0, informers.WithTweakListOptions(func(o *metav1.ListOptions) {
		o.LabelSelector = labelManaged + "=true"
	}))
	deployments := factory.Apps().V1().Deployments().Informer()
	pods := factory.Core().V1().Pods().Informer()
	w.deployments, w.pods = deployments.GetIndexer(), pods.GetIndexer()
	factory.Start(ctx.Done())
	factory.WaitForCacheSync(ctx.Done())

	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if batch := w.changes(); len(batch) > 0 {
				if err := send(batch); err == nil {
					w.markSent(batch)
				}
			}
		}
	}
}

func NewWatcher() *Watcher { return &Watcher{sent: map[string]*agentv1.WorkloadStatus{}} }

// Reset makes the next batch a full report, for a fresh connection.
func (w *Watcher) Reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = map[string]*agentv1.WorkloadStatus{}
}

func (w *Watcher) markSent(batch []*agentv1.WorkloadStatus) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range batch {
		w.sent[s.AppId] = s
	}
}

func (w *Watcher) changes() []*agentv1.WorkloadStatus {
	byApp := map[string][]*corev1.Pod{}
	for _, item := range w.pods.List() {
		p := item.(*corev1.Pod)
		id := p.Labels[labelAppID]
		byApp[id] = append(byApp[id], p)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*agentv1.WorkloadStatus
	for _, item := range w.deployments.List() {
		d := item.(*appsv1.Deployment)
		id := d.Labels[labelAppID]
		if id == "" {
			continue
		}
		s := Summarize(d, byApp[id])
		if last, ok := w.sent[id]; !ok || !proto.Equal(last, s) {
			out = append(out, s)
		}
	}
	return out
}

var degraded = map[string]bool{
	"ImagePullBackOff": true, "ErrImagePull": true, "InvalidImageName": true, "CrashLoopBackOff": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "OOMKilled": true,
	"FailedCreate": true, "Unschedulable": true,
}

// Summarize reduces a Deployment and its pods to one status.
func Summarize(d *appsv1.Deployment, pods []*corev1.Pod) *agentv1.WorkloadStatus {
	s := &agentv1.WorkloadStatus{
		AppId: d.Labels[labelAppID], Ready: d.Status.ReadyReplicas, Updated: d.Status.UpdatedReplicas, Desired: 1,
	}
	if d.Spec.Replicas != nil {
		s.Desired = *d.Spec.Replicas
	}
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue {
			s.Reason, s.Message = "FailedCreate", c.Message
		}
	}
	for _, p := range pods {
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" {
				s.Reason, s.Message = "Unschedulable", c.Message
			}
		}
		for _, c := range p.Status.ContainerStatuses {
			s.Restarts += c.RestartCount
			if c.State.Waiting != nil && degraded[c.State.Waiting.Reason] {
				s.Reason, s.Message = c.State.Waiting.Reason, c.State.Waiting.Message
			}
			if t := c.LastTerminationState.Terminated; t != nil && t.Reason == "OOMKilled" && s.Reason == "CrashLoopBackOff" {
				s.Reason, s.Message = t.Reason, t.Message
			}
		}
	}
	switch {
	case d.Generation == d.Status.ObservedGeneration && s.Ready >= s.Desired && s.Updated >= s.Desired && d.Status.UnavailableReplicas == 0:
		s.Phase, s.Reason, s.Message = "healthy", "", ""
	case degraded[s.Reason]:
		s.Phase = "degraded"
	default:
		s.Phase = "progressing"
	}
	return s
}
