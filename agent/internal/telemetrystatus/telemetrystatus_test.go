package telemetrystatus

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestNoDaemonSetIsNotFound(t *testing.T) {
	s, err := Read(context.Background(), fake.NewClientset())
	if err != nil || s.Found {
		t.Fatalf("got %+v %v", s, err)
	}
}

func TestStatusPutsPodsThatNeedAttentionFirst(t *testing.T) {
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: Name, Namespace: Namespace},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, NumberReady: 1, UpdatedNumberScheduled: 2, NumberAvailable: 1},
	}
	labels := map[string]string{"app": "aduana-telemetry"}
	ready := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "a-ok", Namespace: Namespace, Labels: labels},
		Spec:       corev1.PodSpec{NodeName: "n1"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Ready: true, RestartCount: 1}}},
	}
	crashing := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "b-crash", Namespace: Namespace, Labels: labels},
		Spec:       corev1.PodSpec{NodeName: "n2"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}},
			ContainerStatuses: []corev1.ContainerStatus{
				{Name: "obi", Ready: true},
				{Name: "collector", RestartCount: 7, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off 5m0s"}}},
			}},
	}
	unscheduled := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "c-pending", Namespace: Namespace, Labels: labels},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available"}}},
	}
	cs := fake.NewClientset(ds, &ready, &crashing, &unscheduled)
	s, err := Read(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Found || s.Desired != 3 || s.Ready != 1 || s.Updated != 2 || len(s.Pods) != 3 {
		t.Fatalf("got %+v", s)
	}
	if p := s.Pods[0]; p.Name != "b-crash" || p.Ready || p.Restarts != 7 || p.Reason != "CrashLoopBackOff" || p.Node != "n2" {
		t.Errorf("first: %+v", p)
	}
	if p := s.Pods[1]; p.Name != "c-pending" || p.Reason != "Unschedulable" || p.Message != "0/3 nodes are available" {
		t.Errorf("second: %+v", p)
	}
	if p := s.Pods[2]; p.Name != "a-ok" || !p.Ready || p.Reason != "" || p.Restarts != 1 {
		t.Errorf("last: %+v", p)
	}
}
