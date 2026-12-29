package build

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	agentv1 "aduana/proto/agent/v1"
)

const resumedScan = "0d609a9b-fe9f-4975-902b-dd90faa768af"

// finishedScan is a cluster where the scan's pod ran and printed its result.
func finishedScan(t *testing.T, objects ...runtime.Object) *fake.Clientset {
	t.Helper()
	cs := fake.NewClientset(objects...)
	job := "scan-" + resumedScan[:18]
	pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job + "-x", Namespace: namespace, Labels: map[string]string{"aduana.io/build": job}},
		Spec: corev1.PodSpec{NodeName: "node"}, Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}
	cs.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &corev1.PodList{Items: []corev1.Pod{pod}}, nil
	})
	log := scanLog(t)
	cs.PrependReactor("get", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "log" {
			return true, &pod, nil
		}
		return true, &runtime.Unknown{Raw: []byte(log)}, nil
	})
	return cs
}

func count(t *testing.T, cs *fake.Clientset) (jobs, secrets int) {
	t.Helper()
	j, err := cs.BatchV1().Jobs(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := cs.CoreV1().Secrets(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(j.Items), len(s.Items)
}

// The agent that started a scan stopped before it could report. The platform sends the
// scan again, and the agent that leads now reads the result of the Job that is there.
func TestAScanAlreadyStartedIsFollowed(t *testing.T) {
	name := "scan-" + resumedScan[:18]
	cs := finishedScan(t,
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID("the-first-job")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
	r := RunScan(context.Background(), cs, &agentv1.ScanPayload{ScanId: resumedScan, Image: "a@sha256:b"}, nil)
	if r.Phase != "succeeded" || r.ScanId != resumedScan || len(r.Report) == 0 {
		t.Fatalf("phase %s: %s", r.Phase, r.Message)
	}
	job, err := cs.BatchV1().Jobs(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil || job.UID != "the-first-job" {
		t.Fatalf("the Job that was running was replaced: %v, %v", job, err)
	}
	if jobs, secrets := count(t, cs); jobs != 1 || secrets != 0 {
		t.Fatalf("%d jobs and %d secrets left; the credentials the first agent left should be gone", jobs, secrets)
	}
}

// Should the agent stop before it deletes a scan's credentials, the cluster deletes them
// with the Job, which removes itself after its TTL.
func TestAScansCredentialsBelongToItsJob(t *testing.T) {
	cs := finishedScan(t)
	cs.PrependReactor("create", "jobs", func(a clienttesting.Action) (bool, runtime.Object, error) {
		a.(clienttesting.CreateAction).GetObject().(*batchv1.Job).UID = types.UID("job-uid")
		return false, nil, nil
	})
	var owners []metav1.OwnerReference
	cs.PrependReactor("create", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
		owners = a.(clienttesting.CreateAction).GetObject().(*corev1.Secret).OwnerReferences
		return false, nil, nil
	})
	if r := RunScan(context.Background(), cs, &agentv1.ScanPayload{ScanId: resumedScan, Image: "a@sha256:b"}, nil); r.Phase != "succeeded" {
		t.Fatalf("phase %s: %s", r.Phase, r.Message)
	}
	want := metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: "scan-" + resumedScan[:18], UID: types.UID("job-uid")}
	if len(owners) != 1 || owners[0] != want {
		t.Fatalf("the credentials' owner: %+v", owners)
	}
}

// An agent that is stopping must not take a scan down with it: the Job runs on, with its
// credentials, for the agent that leads next.
func TestAStoppingAgentLeavesItsScanRunning(t *testing.T) {
	cs := slowScheduler(true, "")
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if r := RunScan(ctx, cs, &agentv1.ScanPayload{ScanId: resumedScan, Image: "a@sha256:b"}, nil); r.Phase != "failed" {
		t.Fatalf("phase %s", r.Phase)
	}
	if jobs, secrets := count(t, cs); jobs != 1 || secrets != 1 {
		t.Fatalf("%d jobs and %d secrets left; the next agent needs both", jobs, secrets)
	}
}
