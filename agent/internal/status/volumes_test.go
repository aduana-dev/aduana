package status

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestVolumeUsageFromTheKubeletSummary(t *testing.T) {
	raw := []byte(`{"node":{"nodeName":"n1"},"pods":[
	  {"podRef":{"name":"db-0","namespace":"shop"},"volume":[
	    {"name":"kube-api-access","usedBytes":12288,"capacityBytes":100},
	    {"name":"data-aaaaaa","usedBytes":3435973837,"capacityBytes":107374182400,"pvcRef":{"name":"data-aaaaaa-db-0","namespace":"shop"}}]},
	  {"podRef":{"name":"db-1","namespace":"shop"},"volume":[
	    {"name":"data-aaaaaa","pvcRef":{"name":"data-aaaaaa-db-1","namespace":"shop"}}]}]}`)
	claims, err := parseSummary(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 1 || claims["shop/data-aaaaaa-db-0"].used != 3435973837 {
		t.Fatalf("claims: %+v", claims)
	}
	// The claim's own capacity wins over the disk the kubelet saw.
	claims["shop/data-aaaaaa-db-0"] = claimUsage{used: claims["shop/data-aaaaaa-db-0"].used, capacity: 10 << 30}

	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop"}, Spec: corev1.PodSpec{Volumes: []corev1.Volume{
			{Name: "data-aaaaaa", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data-aaaaaa-" + name}}},
		}}}
	}
	got := volumesOf([]*corev1.Pod{pod("db-1"), pod("db-0")}, claims)
	if len(got) != 1 || got[0].Instance != "db-0" || got[0].CapacityBytes != 10<<30 || got[0].UsedBytes != 3277<<20 {
		t.Fatalf("volumes: %+v", got)
	}
}
