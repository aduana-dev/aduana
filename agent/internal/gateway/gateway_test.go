package gateway

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func gw(status map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "gateway.networking.k8s.io/v1", "kind": "Gateway", "status": status}}
}

func TestStatus(t *testing.T) {
	if s := Status(nil); s.Found || len(s.Addresses) != 0 {
		t.Fatalf("missing Gateway: %v", s)
	}

	s := Status(gw(map[string]any{
		"addresses": []any{
			map[string]any{"type": "IPAddress", "value": "203.0.113.10"},
			map[string]any{"value": "2001:db8::1"},
			map[string]any{"type": "Hostname", "value": "abc.elb.amazonaws.com"},
			map[string]any{"type": "Hostname", "value": ""},
		},
		"conditions": []any{
			map[string]any{"type": "Accepted", "status": "True"},
			map[string]any{"type": "Programmed", "status": "True", "reason": "Programmed", "message": "ok"},
		},
	}))
	if !s.Found || !s.Programmed || s.Reason != "Programmed" || s.Message != "ok" {
		t.Fatalf("programmed Gateway: %v", s)
	}
	want := [][2]string{{"IPAddress", "203.0.113.10"}, {"IPAddress", "2001:db8::1"}, {"Hostname", "abc.elb.amazonaws.com"}}
	if len(s.Addresses) != len(want) {
		t.Fatalf("addresses = %v", s.Addresses)
	}
	for i, w := range want {
		if s.Addresses[i].Type != w[0] || s.Addresses[i].Value != w[1] {
			t.Errorf("address %d = %v, want %v", i, s.Addresses[i], w)
		}
	}

	s = Status(gw(map[string]any{
		"conditions": []any{map[string]any{"type": "Programmed", "status": "False", "reason": "AddressNotAssigned", "message": "No addresses have been assigned"}},
	}))
	if !s.Found || s.Programmed || s.Reason != "AddressNotAssigned" || len(s.Addresses) != 0 {
		t.Fatalf("pending Gateway: %v", s)
	}

	if s := Status(gw(nil)); !s.Found || s.Programmed {
		t.Fatalf("Gateway without status: %v", s)
	}
}
