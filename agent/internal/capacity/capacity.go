// Package capacity reports how much of the whole cluster is allocatable, requested and
// used, so people can tell at a glance whether a cluster has room.
package capacity

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

// every is how often a snapshot is sent. Lists are served from the API server's cache.
const every = time.Minute

// Run sends a snapshot every minute until ctx ends. send fails while disconnected; the
// next tick tries again.
func Run(ctx context.Context, cs kubernetes.Interface, send func(*agentv1.ClusterUsage) error) {
	t := time.NewTicker(every)
	defer t.Stop()
	warned := false
	for {
		u, err := Read(ctx, cs)
		if err != nil {
			if !warned && ctx.Err() == nil {
				slog.WarnContext(ctx, "cluster capacity unavailable; apply the agent's install manifest again", "err", err)
				warned = true
			}
		} else {
			_ = send(u)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Read takes one snapshot. Node usage is left unset when metrics-server doesn't answer.
func Read(ctx context.Context, cs kubernetes.Interface) (*agentv1.ClusterUsage, error) {
	u, err := counts(ctx, cs)
	if err != nil {
		return nil, err
	}
	if cpu, mem, err := nodeUsage(ctx, cs); err == nil {
		u.CpuUsedMillicores, u.MemoryUsedBytes = &cpu, &mem
	}
	return u, nil
}

// counts is everything but usage: nodes, pods, allocatable and requested.
func counts(ctx context.Context, cs kubernetes.Interface) (*agentv1.ClusterUsage, error) {
	u := &agentv1.ClusterUsage{}
	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return nil, err
	}
	for _, n := range nodes.Items {
		u.Nodes++
		if ready(n) {
			u.ReadyNodes++
		}
		u.CpuAllocatableMillicores += n.Status.Allocatable.Cpu().MilliValue()
		u.MemoryAllocatableBytes += n.Status.Allocatable.Memory().Value()
	}
	opts := metav1.ListOptions{ResourceVersion: "0", FieldSelector: "status.phase!=Succeeded,status.phase!=Failed"}
	pods, err := cs.CoreV1().Pods("").List(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range pods.Items {
		u.Pods++
		cpu, mem := Requests(&pods.Items[i])
		u.CpuRequestedMillicores += cpu
		u.MemoryRequestedBytes += mem
	}
	return u, nil
}

func ready(n corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// Requests is what the scheduler reserves for a pod: the larger of its containers' sum
// and its largest init container, plus its overhead. Sidecars (restartable init
// containers) run alongside, so they add to both.
func Requests(p *corev1.Pod) (cpuMilli, memBytes int64) {
	var sideCPU, sideMem, initCPU, initMem int64
	for _, c := range p.Spec.InitContainers {
		cpu, mem := c.Resources.Requests.Cpu().MilliValue(), c.Resources.Requests.Memory().Value()
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			sideCPU += cpu
			sideMem += mem
			continue
		}
		initCPU = max(initCPU, sideCPU+cpu)
		initMem = max(initMem, sideMem+mem)
	}
	for _, c := range p.Spec.Containers {
		cpuMilli += c.Resources.Requests.Cpu().MilliValue()
		memBytes += c.Resources.Requests.Memory().Value()
	}
	cpuMilli, memBytes = max(cpuMilli+sideCPU, initCPU), max(memBytes+sideMem, initMem)
	cpuMilli += p.Spec.Overhead.Cpu().MilliValue()
	memBytes += p.Spec.Overhead.Memory().Value()
	return cpuMilli, memBytes
}

func nodeUsage(ctx context.Context, cs kubernetes.Interface) (cpuMilli, memBytes int64, err error) {
	raw, err := cs.CoreV1().RESTClient().Get().AbsPath("/apis/metrics.k8s.io/v1beta1/nodes").DoRaw(ctx)
	if err != nil {
		return 0, 0, err
	}
	var list struct {
		Items []struct {
			Usage map[corev1.ResourceName]resource.Quantity
		}
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return 0, 0, err
	}
	for _, item := range list.Items {
		if q, ok := item.Usage[corev1.ResourceCPU]; ok {
			cpuMilli += q.MilliValue()
		}
		if q, ok := item.Usage[corev1.ResourceMemory]; ok {
			memBytes += q.Value()
		}
	}
	return cpuMilli, memBytes, nil
}
