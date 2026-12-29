package status

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	agentv1 "aduana/proto/agent/v1"
)

const (
	// volumesEvery is how often volume usage is read. Disks fill slowly; this is plenty.
	volumesEvery = time.Minute
	kubeletPort  = 10250
	tokenFile    = "/var/run/secrets/kubernetes.io/serviceaccount/token"
)

// claimUsage is how full one claim is. Used comes from the kubelet; capacity from the
// claim, since some storage reports its whole disk as the volume's capacity.
type claimUsage struct {
	used, capacity int64
}

// pollVolumes reads how full each claim is from the kubelets of the nodes running aduana
// pods. It calls each kubelet directly, which needs only get on nodes/stats; going through
// the API server's node proxy would need nodes/proxy, which can run commands.
func (w *Watcher) pollVolumes(ctx context.Context, cs kubernetes.Interface) {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		// Kubelets usually serve a self-signed certificate. The request carries the
		// agent's own token, which only reads stats.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
	}}
	t := time.NewTicker(volumesEvery)
	defer t.Stop()
	warned := false
	for {
		got, err := w.readVolumes(ctx, cs, client)
		if err != nil && !warned && ctx.Err() == nil {
			slog.WarnContext(ctx, "volume usage unavailable", "err", err)
			warned = true
		}
		if got != nil {
			w.mu.Lock()
			w.claims = got
			w.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (w *Watcher) readVolumes(ctx context.Context, cs kubernetes.Interface, client *http.Client) (map[string]claimUsage, error) {
	nodes := map[string]bool{}
	for _, item := range w.pods.List() {
		p := item.(*corev1.Pod)
		if p.Status.HostIP != "" && hasClaims(p) {
			nodes[p.Status.HostIP] = true
		}
	}
	if len(nodes) == 0 {
		return map[string]claimUsage{}, nil
	}
	capacity := map[string]int64{}
	claims, err := cs.CoreV1().PersistentVolumeClaims("").List(ctx, metav1.ListOptions{LabelSelector: labelManaged + "=true"})
	if err != nil {
		return nil, fmt.Errorf("listing claims: %w", err)
	}
	for _, c := range claims.Items {
		if q, ok := c.Status.Capacity[corev1.ResourceStorage]; ok {
			capacity[c.Namespace+"/"+c.Name] = q.Value()
		}
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, err
	}
	out := map[string]claimUsage{}
	var firstErr error
	for ip := range nodes {
		used, err := kubeletVolumes(ctx, client, ip, strings.TrimSpace(string(token)))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for key, u := range used {
			if c, ok := capacity[key]; ok && c > 0 {
				u.capacity = c
			}
			out[key] = u
		}
	}
	return out, firstErr
}

func hasClaims(p *corev1.Pod) bool {
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			return true
		}
	}
	return false
}

// kubeletVolumes reads one kubelet's summary: what each claim on that node uses.
func kubeletVolumes(ctx context.Context, client *http.Client, ip, token string) (map[string]claimUsage, error) {
	url := "https://" + net.JoinHostPort(ip, strconv.Itoa(kubeletPort)) + "/stats/summary"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("kubelet %s: %s", ip, resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	return parseSummary(raw)
}

// parseSummary reads the claims out of a kubelet stats summary.
func parseSummary(raw []byte) (map[string]claimUsage, error) {
	var summary struct {
		Pods []struct {
			Volume []struct {
				UsedBytes     *int64 `json:"usedBytes"`
				CapacityBytes *int64 `json:"capacityBytes"`
				PVCRef        *struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"pvcRef"`
			} `json:"volume"`
		} `json:"pods"`
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		return nil, err
	}
	out := map[string]claimUsage{}
	for _, p := range summary.Pods {
		for _, v := range p.Volume {
			if v.PVCRef == nil || v.UsedBytes == nil {
				continue
			}
			u := claimUsage{used: *v.UsedBytes}
			if v.CapacityBytes != nil {
				u.capacity = *v.CapacityBytes
			}
			out[v.PVCRef.Namespace+"/"+v.PVCRef.Name] = u
		}
	}
	return out, nil
}

// volumesOf is how full each pod's claims are. Used is rounded to MiB, so a disk that
// barely changed doesn't send an update.
func volumesOf(pods []*corev1.Pod, claims map[string]claimUsage) []*agentv1.VolumeUsage {
	var out []*agentv1.VolumeUsage
	const mib = 1 << 20
	for _, p := range pods {
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim == nil {
				continue
			}
			name := v.PersistentVolumeClaim.ClaimName
			u, ok := claims[p.Namespace+"/"+name]
			if !ok {
				continue
			}
			out = append(out, &agentv1.VolumeUsage{Instance: p.Name, Claim: name,
				UsedBytes: (u.used + mib/2) / mib * mib, CapacityBytes: u.capacity})
		}
	}
	slices.SortFunc(out, func(a, b *agentv1.VolumeUsage) int {
		return strings.Compare(a.Instance+"/"+a.Claim, b.Instance+"/"+b.Claim)
	})
	return out
}
