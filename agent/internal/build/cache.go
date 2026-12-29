package build

import (
	"context"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Trivy needs its Java index (about 1 GB) to name the libraries inside jars. Downloading it
// in every scan pod can take longer than a scan may run, so scans share one copy in a
// volume claim of the build namespace, and only the first scan downloads it.
const (
	scanCacheClaim = "trivy-cache"
	scanCacheMount = "/cache"
	scanCacheSize  = "10Gi"
)

// scanCache makes sure the shared cache's claim exists and says whether scans can use it.
// It needs the cluster's default StorageClass: without one, or without the permission to
// create the claim (an agent installed before this), each scan downloads its own copy.
func scanCache(ctx context.Context, cs kubernetes.Interface) bool {
	claims := cs.CoreV1().PersistentVolumeClaims(namespace)
	pvc, err := claims.Get(ctx, scanCacheClaim, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		pvc, err = claims.Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: scanCacheClaim, Namespace: namespace},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(scanCacheSize)}},
			},
		}, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			pvc, err = claims.Get(ctx, scanCacheClaim, metav1.GetOptions{})
		}
	}
	if err != nil {
		slog.InfoContext(ctx, "scans download Trivy's Java index each time: no shared cache", "error", err)
		return false
	}
	// The cluster fills in its default StorageClass. Without one the claim would never bind.
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" {
		if pvc.Spec.VolumeName == "" {
			slog.InfoContext(ctx, "scans download Trivy's Java index each time: the cluster has no default StorageClass")
			if err := claims.Delete(ctx, scanCacheClaim, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				slog.WarnContext(ctx, "removing the unusable scan cache claim", "error", err)
			}
			return false
		}
	}
	return true
}

// useScanCache mounts the shared cache into a pod's scan step.
func useScanCache(spec *corev1.PodSpec, step *corev1.Container) {
	spec.Volumes = append(spec.Volumes, corev1.Volume{Name: "trivy-cache",
		VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: scanCacheClaim}}})
	step.VolumeMounts = append(step.VolumeMounts, corev1.VolumeMount{Name: "trivy-cache", MountPath: scanCacheMount})
}
