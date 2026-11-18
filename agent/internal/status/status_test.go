package status

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func pod(name, hash string, ready bool, mutate func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: hash}}}
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func TestInstances(t *testing.T) {
	now := metav1.Now()
	pods := []*corev1.Pod{
		pod("web-new-b", "new", false, nil),
		pod("web-new-a", "new", true, nil),
		pod("web-old-a", "old", true, nil),
		pod("web-old-b", "old", true, func(p *corev1.Pod) { p.DeletionTimestamp = &now }),
		pod("web-new-c", "new", false, func(p *corev1.Pod) {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{RestartCount: 3,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off"}}}}
		}),
	}
	got := Instances(pods, "new")
	want := []struct {
		name, state string
		outdated    bool
		restarts    int32
	}{
		{"web-new-a", "ready", false, 0},
		{"web-new-b", "starting", false, 0},
		{"web-new-c", "failed", false, 3},
		{"web-old-a", "ready", true, 0},
		{"web-old-b", "terminating", true, 0},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d instances, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.name || g.State != w.state || g.Outdated != w.outdated || g.Restarts != w.restarts {
			t.Errorf("instance %d = %s/%s outdated=%v restarts=%d, want %+v", i, g.Name, g.State, g.Outdated, g.Restarts, w)
		}
	}
	if got[2].Reason != "CrashLoopBackOff" {
		t.Errorf("failing pod reason = %q", got[2].Reason)
	}

	// Without the current ReplicaSet's hash, nothing is marked outdated.
	for _, in := range Instances(pods, "") {
		if in.Outdated {
			t.Errorf("%s marked outdated with no hash", in.Name)
		}
	}
}

func TestSlotsReportApart(t *testing.T) {
	index := func(objs ...any) cache.Indexer {
		i := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
		for _, o := range objs {
			if err := i.Add(o); err != nil {
				t.Fatal(err)
			}
		}
		return i
	}
	replicas := int32(1)
	deploy := func(name, slot string) *appsv1.Deployment {
		labels := map[string]string{labelAppID: "app-1"}
		if slot != "" {
			labels[labelSlot] = slot
		}
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: labels},
			Spec: appsv1.DeploymentSpec{Replicas: &replicas}}
	}
	slotPod := func(name, slot string) *corev1.Pod {
		return pod(name, "h", true, func(p *corev1.Pod) {
			p.Namespace = "ns"
			p.Labels[labelAppID] = "app-1"
			if slot != "" {
				p.Labels[labelSlot] = slot
			}
		})
	}
	w := NewWatcher()
	w.deployments = index(deploy("web", ""), deploy("web-blue", "blue"), deploy("web-green", "green"))
	w.replicaSets = index()
	w.pods = index(slotPod("web-1", ""), slotPod("web-blue-1", "blue"), slotPod("web-blue-2", "blue"))
	got := map[string]int{}
	for _, s := range w.changes() {
		if s.AppId != "app-1" {
			t.Errorf("app id = %q", s.AppId)
		}
		got[s.Slot] = len(s.Instances)
	}
	if len(got) != 3 || got[""] != 1 || got["blue"] != 2 || got["green"] != 0 {
		t.Fatalf("instances by slot = %v", got)
	}
	w.markSent(w.changes())
	if again := w.changes(); len(again) != 0 {
		t.Fatalf("unchanged slots reported again: %d", len(again))
	}
}

func TestSummarizeIgnoresOutdatedPods(t *testing.T) {
	crashing := func(p *corev1.Pod) {
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{RestartCount: 4,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off"}}}}
	}
	one := int32(1)
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Generation: 2}, Spec: appsv1.DeploymentSpec{Replicas: &one}}
	d.Status.ObservedGeneration = 2
	pods := []*corev1.Pod{pod("web-old", "old", false, crashing), pod("web-new", "new", false, nil)}

	s := Summarize(d, pods, "new")
	if s.Phase != "progressing" || s.Reason != "" {
		t.Errorf("old pod's crash leaked: phase=%s reason=%s", s.Phase, s.Reason)
	}
	if s.Restarts != 4 {
		t.Errorf("restarts = %d, want 4", s.Restarts)
	}

	// The new pods crash too: that's the problem to show.
	crashing(pods[1])
	if s := Summarize(d, pods, "new"); s.Phase != "degraded" || s.Reason != "CrashLoopBackOff" {
		t.Errorf("new pod's crash hidden: phase=%s reason=%s", s.Phase, s.Reason)
	}

	// A spec the controller hasn't seen yet: the "current" pods are still the old ones.
	d.Generation = 3
	if s := Summarize(d, pods, "new"); s.Reason != "" {
		t.Errorf("unobserved spec reported reason %s", s.Reason)
	}
}
