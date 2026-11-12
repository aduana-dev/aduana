package render

import (
	"encoding/json"
	"testing"
)

func TestHealthProbes(t *testing.T) {
	for typ, key := range map[string]string{"http": "httpGet", "tcp": "tcpSocket", "exec": "exec"} {
		h := HealthSpec{Type: typ, Path: "/healthz", Command: []string{"true"}}
		h.normalize()
		if err := h.validate(); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if _, ok := h.readinessProbe()[key]; !ok {
			t.Errorf("%s: probe has no %s", typ, key)
		}
	}
	if (HealthSpec{}).readinessProbe() != nil {
		t.Error("no type should mean no probe")
	}
}

func TestLegacyHealthCheck(t *testing.T) {
	var s AppSpec
	if err := json.Unmarshal([]byte(`{"image":"nginx","healthCheck":"/up"}`), &s); err != nil {
		t.Fatal(err)
	}
	if s.Health.Type != HealthHTTP || s.Health.Path != "/up" {
		t.Errorf("got %+v", s.Health)
	}
}
