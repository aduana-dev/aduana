// Package netpol reports the cluster's NetworkPolicies that let traffic cross namespaces,
// so the platform can show paths that other teams open to or from its apps.
package netpol

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	agentv1 "aduana/proto/agent/v1"
)

const flushEvery = 15 * time.Second

// Reporter sends a snapshot whenever it changes, and again after each reconnect.
type Reporter struct {
	mu   sync.Mutex
	sent [32]byte
}

func NewReporter() *Reporter { return &Reporter{} }

// Reset makes the next check send a snapshot even if nothing changed.
func (r *Reporter) Reset() {
	r.mu.Lock()
	r.sent = [32]byte{}
	r.mu.Unlock()
}

// Run watches until ctx ends. send fails while disconnected; the snapshot is retried.
func Run(ctx context.Context, cs kubernetes.Interface, r *Reporter, send func(*agentv1.NetworkPolicyReport) error) {
	factory := informers.NewSharedInformerFactory(cs, 0)
	policies := factory.Networking().V1().NetworkPolicies().Informer()
	namespaces := factory.Core().V1().Namespaces().Informer()
	pods := factory.Core().V1().Pods().Informer()
	// Only pod labels are needed, so keep nothing else in memory.
	_ = pods.SetTransform(func(obj any) (any, error) {
		if p, ok := obj.(*corev1.Pod); ok {
			return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace, Labels: p.Labels, ResourceVersion: p.ResourceVersion}}, nil
		}
		return obj, nil
	})
	factory.Start(ctx.Done())
	factory.WaitForCacheSync(ctx.Done())

	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		report := Snapshot(policies.GetIndexer(), namespaces.GetIndexer())
		report.Namespaces, report.PodLabels = Labels(namespaces.GetIndexer(), pods.GetIndexer())
		raw, _ := json.Marshal(report)
		sum := sha256.Sum256(raw)
		r.mu.Lock()
		changed := sum != r.sent
		r.mu.Unlock()
		if changed && send(report) == nil {
			r.mu.Lock()
			r.sent = sum
			r.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Snapshot lists the policies that name another namespace or an IP block. Policies that
// only talk about their own namespace can't affect anyone else.
func Snapshot(policies, namespaces cache.Store) *agentv1.NetworkPolicyReport {
	labels := map[string]map[string]string{}
	for _, item := range namespaces.List() {
		if ns, ok := item.(*corev1.Namespace); ok {
			labels[ns.Name] = ns.Labels
		}
	}
	out := &agentv1.NetworkPolicyReport{}
	for _, item := range policies.List() {
		p, ok := item.(*networkingv1.NetworkPolicy)
		if !ok || !crossesNamespaces(p.Spec) {
			continue
		}
		spec, err := json.Marshal(p.Spec)
		if err != nil {
			continue
		}
		out.Policies = append(out.Policies, &agentv1.ObservedNetworkPolicy{
			Namespace: p.Namespace, Name: p.Name, NamespaceLabels: labels[p.Namespace], SpecJson: string(spec),
		})
	}
	sort.Slice(out.Policies, func(i, j int) bool {
		a, b := out.Policies[i], out.Policies[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	return out
}

const (
	maxKeys   = 300
	maxValues = 100
)

// Labels lists every namespace's labels, and each pod label key with the values in use,
// so selectors can be written from real labels.
func Labels(namespaces, pods cache.Store) ([]*agentv1.NamespaceLabels, []*agentv1.LabelValues) {
	nsOut := []*agentv1.NamespaceLabels{}
	for _, item := range namespaces.List() {
		if ns, ok := item.(*corev1.Namespace); ok {
			nsOut = append(nsOut, &agentv1.NamespaceLabels{Name: ns.Name, Labels: ns.Labels})
		}
	}
	sort.Slice(nsOut, func(i, j int) bool { return nsOut[i].Name < nsOut[j].Name })

	values := map[string]map[string]bool{}
	for _, item := range pods.List() {
		p, ok := item.(*corev1.Pod)
		if !ok {
			continue
		}
		for k, v := range p.Labels {
			if noisyLabel(k) {
				continue
			}
			if values[k] == nil {
				if len(values) >= maxKeys {
					continue
				}
				values[k] = map[string]bool{}
			}
			if len(values[k]) < maxValues {
				values[k][v] = true
			}
		}
	}
	podOut := make([]*agentv1.LabelValues, 0, len(values))
	for k, vs := range values {
		list := make([]string, 0, len(vs))
		for v := range vs {
			list = append(list, v)
		}
		sort.Strings(list)
		podOut = append(podOut, &agentv1.LabelValues{Key: k, Values: list})
	}
	sort.Slice(podOut, func(i, j int) bool { return podOut[i].Key < podOut[j].Key })
	return nsOut, podOut
}

// noisyLabel is a label that changes with every rollout, so it's useless in a selector.
func noisyLabel(k string) bool {
	switch k {
	case "pod-template-hash", "controller-revision-hash", "pod-template-generation", "statefulset.kubernetes.io/pod-name",
		"batch.kubernetes.io/controller-uid", "controller-uid", "batch.kubernetes.io/job-name", "job-name":
		return true
	}
	return false
}

func crossesNamespaces(s networkingv1.NetworkPolicySpec) bool {
	peers := []networkingv1.NetworkPolicyPeer{}
	for _, r := range s.Ingress {
		peers = append(peers, r.From...)
	}
	for _, r := range s.Egress {
		peers = append(peers, r.To...)
	}
	for _, p := range peers {
		if p.NamespaceSelector != nil || p.IPBlock != nil {
			return true
		}
	}
	return false
}
