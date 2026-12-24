package api

import (
	"net/http/httptest"
	"testing"

	"aduana/backend/internal/config"
)

func TestClientIP(t *testing.T) {
	for _, tc := range []struct {
		name  string
		trust bool
		count int
		xff   []string
		want  string
	}{
		{"headers not trusted", false, 2, []string{"203.0.113.7, 10.0.0.5"}, "192.0.2.1"},
		{"no header", true, 2, nil, "192.0.2.1"},
		{"one proxy", true, 1, []string{"203.0.113.7"}, "203.0.113.7"},
		{"one proxy, forged entry", true, 1, []string{"1.1.1.1, 203.0.113.7"}, "203.0.113.7"},
		{"behind an ingress", true, 2, []string{"203.0.113.7, 10.0.0.5"}, "203.0.113.7"},
		{"behind an ingress, forged entry", true, 2, []string{"1.1.1.1, 203.0.113.7, 10.0.0.5"}, "203.0.113.7"},
		{"behind an ingress, private client", true, 2, []string{"1.1.1.1, 10.8.0.3, 10.0.0.5"}, "10.8.0.3"},
		{"straight to the inner proxy", true, 2, []string{"10.0.0.9"}, "10.0.0.9"},
		{"forged header on a line of its own", true, 1, []string{"1.1.1.1", "203.0.113.7"}, "203.0.113.7"},
		{"text instead of an address", true, 2, []string{"anything, 10.0.0.9"}, "10.0.0.9"},
		{"only text", true, 1, []string{"anything"}, "192.0.2.1"},
		{"with a port", true, 1, []string{"203.0.113.7:4711"}, "203.0.113.7"},
		{"IPv6", true, 2, []string{"2001:db8::1, 10.0.0.5"}, "2001:db8::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{cfg: config.Config{TrustProxyHeaders: tc.trust, TrustedProxyCount: tc.count}}
			r := httptest.NewRequest("GET", "/", nil) // from 192.0.2.1
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := s.clientIP(r); got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}
