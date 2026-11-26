package capacity

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func req(cpu, mem string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{Requests: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem),
	}}
}

func TestRequests(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	p := &corev1.Pod{Spec: corev1.PodSpec{
		InitContainers: []corev1.Container{
			{Name: "migrate", Resources: req("2", "64Mi")},
			{Name: "proxy", RestartPolicy: &always, Resources: req("100m", "32Mi")},
		},
		Containers: []corev1.Container{{Name: "a", Resources: req("250m", "128Mi")}, {Name: "b", Resources: req("250m", "128Mi")}},
	}}
	cpu, mem := Requests(p)
	if cpu != 2000 { // The init container's 2 CPUs outweigh 600m
		t.Errorf("cpu = %d, want 2000", cpu)
	}
	if mem != 288<<20 {
		t.Errorf("mem = %d, want %d", mem, 288<<20)
	}
}

func TestCounts(t *testing.T) {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{
		Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
		Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
	}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "x"}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "a", Resources: req("500m", "1Gi")}},
	}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	u, err := counts(context.Background(), fake.NewClientset(node, pod))
	if err != nil {
		t.Fatal(err)
	}
	if u.Nodes != 1 || u.ReadyNodes != 1 || u.Pods != 1 || u.CpuAllocatableMillicores != 4000 || u.CpuRequestedMillicores != 500 || u.MemoryRequestedBytes != 1<<30 {
		t.Errorf("got %+v", u)
	}
}
