// Package gateway reports the shared Gateway's status, so people can see where to point
// DNS for the cluster's domains.
package gateway

import (
	"context"
	"log/slog"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	agentv1 "aduana/proto/agent/v1"
)

// The Gateway the platform renders for every cluster (render.ClusterBundle).
const (
	Name      = "aduana"
	Namespace = "aduana-gateway"
)

// every is how often a snapshot is sent.
const every = time.Minute

// Reader gets the Gateway, or nil when it doesn't exist.
type Reader func(ctx context.Context) (*unstructured.Unstructured, error)

// Run sends a snapshot every minute until ctx ends. send fails while disconnected; the
// next tick tries again.
func Run(ctx context.Context, read Reader, send func(*agentv1.GatewayStatus) error) {
	t := time.NewTicker(every)
	defer t.Stop()
	warned := false
	for {
		obj, err := read(ctx)
		if err != nil {
			if !warned && ctx.Err() == nil {
				slog.WarnContext(ctx, "gateway status unavailable", "err", err)
				warned = true
			}
		} else {
			_ = send(Status(obj))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Status reads the addresses and the Programmed condition from a Gateway. A nil Gateway
// reports as not found.
func Status(obj *unstructured.Unstructured) *agentv1.GatewayStatus {
	s := &agentv1.GatewayStatus{}
	if obj == nil {
		return s
	}
	s.Found = true
	addresses, _, _ := unstructured.NestedSlice(obj.Object, "status", "addresses")
	for _, a := range addresses {
		m, ok := a.(map[string]any)
		if !ok {
			continue
		}
		value, _ := m["value"].(string)
		if value == "" {
			continue
		}
		kind, _ := m["type"].(string)
		if kind == "" {
			kind = "IPAddress" // The Gateway API's default
		}
		s.Addresses = append(s.Addresses, &agentv1.GatewayAddress{Type: kind, Value: value})
	}
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conditions {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != "Programmed" {
			continue
		}
		s.Programmed = m["status"] == "True"
		s.Reason, _ = m["reason"].(string)
		s.Message, _ = m["message"].(string)
	}
	return s
}
