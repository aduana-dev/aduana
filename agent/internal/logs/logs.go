// Package logs follows an app's pods while someone is viewing them.
package logs

import (
	"bufio"
	"context"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const rescan = 5 * time.Second

// Follow streams logs until ctx ends, picking up new pods during a rollout. The selector
// only ever matches pods aduana manages.
func Follow(ctx context.Context, cs kubernetes.Interface, appID string, tail int64, send func(instance, time, text string)) {
	selector := "aduana.io/managed=true,aduana.io/app-id=" + appID
	var mu sync.Mutex
	seen := map[string]bool{}
	for ctx.Err() == nil {
		pods, err := cs.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err == nil {
			for _, p := range pods.Items {
				mu.Lock()
				known := seen[p.Name]
				if !known && p.Status.Phase != corev1.PodPending {
					seen[p.Name] = true
					go func() {
						follow(ctx, cs, p.Namespace, p.Name, tail, send)
						mu.Lock()
						delete(seen, p.Name)
						mu.Unlock()
					}()
				}
				mu.Unlock()
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(rescan):
		}
	}
}

func follow(ctx context.Context, cs kubernetes.Interface, namespace, pod string, tail int64, send func(instance, time, text string)) {
	opts := &corev1.PodLogOptions{Container: "app", Follow: true, TailLines: &tail, Timestamps: true}
	stream, err := cs.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
	if err != nil {
		return
	}
	defer stream.Close()
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		ts, text := splitTimestamp(scanner.Text())
		send(pod, ts, text+"\n")
	}
}

// splitTimestamp separates the RFC 3339 timestamp the kubelet puts before each line when
// asked for timestamps. A line without one is returned whole.
func splitTimestamp(line string) (ts, text string) {
	i := strings.IndexByte(line, ' ')
	if i <= 0 {
		return "", line
	}
	if _, err := time.Parse(time.RFC3339Nano, line[:i]); err != nil {
		return "", line
	}
	return line[:i], line[i+1:]
}
