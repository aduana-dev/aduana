package build

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	agentv1 "aduana/proto/agent/v1"
)

// slowScheduler is a cluster that gives a Job's pod its node only on the third look, as when
// the pod's volume still has to be created. Until then the pod's log is empty, not an error.
func slowScheduler(neverSchedules bool, log string) *fake.Clientset {
	cs := fake.NewClientset()
	var name atomic.Value
	var looks atomic.Int32
	scheduled := func() bool { return !neverSchedules && looks.Load() > 2 }
	cs.PrependReactor("create", "jobs", func(a clienttesting.Action) (bool, runtime.Object, error) {
		name.Store(a.(clienttesting.CreateAction).GetObject().(*batchv1.Job).Name)
		return false, nil, nil
	})
	cs.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		looks.Add(1)
		job, _ := name.Load().(string)
		pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: job + "-x", Namespace: namespace, Labels: map[string]string{"aduana.io/build": job}}, Status: corev1.PodStatus{Phase: corev1.PodPending}}
		if scheduled() {
			pod.Spec.NodeName, pod.Status.Phase = "node", corev1.PodSucceeded
		}
		return true, &corev1.PodList{Items: []corev1.Pod{pod}}, nil
	})
	cs.PrependReactor("get", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "log" {
			return false, nil, nil
		}
		if !scheduled() {
			return true, &runtime.Unknown{}, nil
		}
		return true, &runtime.Unknown{Raw: []byte(log)}, nil
	})
	return cs
}

func scanLog(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte("{}"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return sbomBegin + "\n" + base64.StdEncoding.EncodeToString(b.Bytes()) + "\n" + sbomEnd + "\n"
}

func TestScanWaitsForItsPodToGetANode(t *testing.T) {
	cs := slowScheduler(false, scanLog(t))
	r := RunScan(context.Background(), cs, &agentv1.ScanPayload{ScanId: "0d609a9b-fe9f-4975-902b-dd90faa768af", Image: "a@sha256:b"}, nil)
	if r.Phase != "succeeded" {
		t.Fatalf("phase %s: %s", r.Phase, r.Message)
	}
	jobs, err := cs.BatchV1().Jobs(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(jobs.Items) != 1 {
		t.Fatalf("a finished scan's Job is kept for its TTL: %d jobs, %v", len(jobs.Items), err)
	}
}

func TestAScanThatNeverStartsLeavesNoJob(t *testing.T) {
	cs := slowScheduler(true, "")
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if r := RunScan(ctx, cs, &agentv1.ScanPayload{ScanId: "0d609a9b-fe9f-4975-902b-dd90faa768af", Image: "a@sha256:b"}, nil); r.Phase != "failed" {
		t.Fatalf("phase %s", r.Phase)
	}
	jobs, err := cs.BatchV1().Jobs(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(jobs.Items) != 0 {
		t.Fatalf("the Job would wait for credentials that are gone: %d jobs, %v", len(jobs.Items), err)
	}
	secrets, err := cs.CoreV1().Secrets(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(secrets.Items) != 0 {
		t.Fatalf("credentials left behind: %d, %v", len(secrets.Items), err)
	}
}

func TestABuildKeepsItsLogWhenThePodWaitsForANode(t *testing.T) {
	cs := slowScheduler(false, "cloning\n")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	logs := ""
	Run(ctx, cs, &agentv1.BuildPayload{BuildId: "0d609a9b-fe9f-4975-902b-dd90faa768af", Image: "reg/a:b"}, nil,
		func(u *agentv1.BuildUpdate) { logs += u.Log }, func(*agentv1.ScanResult) {})
	if logs != "cloning\ncloning\n" { // One per step: clone and build
		t.Fatalf("log: %q", logs)
	}
}
