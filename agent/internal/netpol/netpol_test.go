package netpol

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestSnapshotKeepsOnlyCrossNamespacePolicies(t *testing.T) {
	policies := cache.NewStore(cache.MetaNamespaceKeyFunc)
	namespaces := cache.NewStore(cache.MetaNamespaceKeyFunc)
	_ = namespaces.Add(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "monitoring", Labels: map[string]string{"team": "ops"}}})
	_ = policies.Add(&networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "scrape"},
		Spec: networkingv1.NetworkPolicySpec{Egress: []networkingv1.NetworkPolicyEgressRule{{
			To: []networkingv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{}}},
		}}},
	})
	_ = policies.Add(&networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "local"},
		Spec: networkingv1.NetworkPolicySpec{Ingress: []networkingv1.NetworkPolicyIngressRule{{
			From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}},
		}}},
	})
	r := Snapshot(policies, namespaces)
	if len(r.Policies) != 1 || r.Policies[0].Name != "scrape" || r.Policies[0].NamespaceLabels["team"] != "ops" || r.Policies[0].SpecJson == "" {
		t.Fatalf("snapshot: %+v", r.Policies)
	}
}

func TestLabelsSkipNoiseAndListValues(t *testing.T) {
	namespaces := cache.NewStore(cache.MetaNamespaceKeyFunc)
	pods := cache.NewStore(cache.MetaNamespaceKeyFunc)
	_ = namespaces.Add(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "b", Labels: map[string]string{"team": "ops"}}})
	_ = namespaces.Add(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a"}})
	_ = pods.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "1", Labels: map[string]string{"tier": "web", "pod-template-hash": "x"}}})
	_ = pods.Add(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "2", Labels: map[string]string{"tier": "db"}}})
	ns, pl := Labels(namespaces, pods)
	if len(ns) != 2 || ns[0].Name != "a" || ns[1].Labels["team"] != "ops" {
		t.Fatalf("namespaces: %+v", ns)
	}
	if len(pl) != 1 || pl[0].Key != "tier" || len(pl[0].Values) != 2 || pl[0].Values[0] != "db" {
		t.Fatalf("pod labels: %+v", pl)
	}
}
