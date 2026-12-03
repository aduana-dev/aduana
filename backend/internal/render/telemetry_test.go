package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func telemetryBundle(t *testing.T, s Telemetry) (kinds map[string]int, text string) {
	t.Helper()
	p, err := ClusterBundle("c1", "gc", "issuer", []string{"a.test"},
		&TelemetryTarget{Settings: s, OBIImage: "obi:1", CollectorImage: "col:1", SecretsVersion: "3"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	kinds = map[string]int{}
	for _, m := range p.Manifests {
		var o struct{ Kind string }
		_ = json.Unmarshal(m, &o)
		kinds[o.Kind]++
		text += string(m)
	}
	return kinds, text
}

func TestTelemetryPodFollowsTheClustersSettings(t *testing.T) {
	s := DefaultTelemetry()
	s.Store = TelemetryStore{Address: "https://ch.test:8443", Database: "obs_dev", WriteUser: "obs_writer", ReadUser: "obs_reader", RetentionDays: 7}
	if kinds, _ := telemetryBundle(t, s); kinds["DaemonSet"] != 0 || kinds["Namespace"] != 1 {
		t.Fatalf("off by default, but: %v", kinds)
	}
	s.Enabled = true
	kinds, all := telemetryBundle(t, s)
	if kinds["DaemonSet"] != 1 || kinds["ServiceAccount"] != 1 || kinds["Namespace"] != 2 {
		t.Fatalf("kinds: %v", kinds)
	}
	for _, want := range []string{`"hostPID":true`, `"privileged":true`, "obi:1", "col:1", "file_log", "log_enricher", "cumulative_to_delta", `\"interval\": \"60s\"`,
		`\"endpoint\": \"https://ch.test:8443\"`, `\"database\": \"obs_dev\"`, `\"username\": \"obs_writer\"`, `\"ttl\": \"168h\"`, "ADUANA_STORE_PASSWORD",
		"kubeletstats", "metrics/containers", ContainerCPU, ContainerMemory, "K8S_NODE_IP", "status.hostIP"} {
		if !strings.Contains(all, want) {
			t.Errorf("lacks %s", want)
		}
	}
	if strings.Contains(all, "probabilistic_sampler") {
		t.Error("log sampling at 100% needs no sampler")
	}

	// Logs only: no eBPF, so no privileged container.
	logsOnly := s
	logsOnly.Traces.On, logsOnly.Metrics.On = false, false
	logsOnly.Logs.Percent = 20
	_, text := telemetryBundle(t, logsOnly)
	if strings.Contains(text, `"privileged":true`) || strings.Contains(text, "obi:1") || !strings.Contains(text, `\"sampling_percentage\": 20`) {
		t.Errorf("logs only: %s", text)
	}
	// Container usage is read with the metrics, and app logs still need the pods' labels.
	if strings.Contains(text, "kubeletstats") || !strings.Contains(text, "k8s_attributes") {
		t.Errorf("logs only: container usage or app labels wrong: %s", text)
	}

	// No logs: nothing reads the node's log files.
	noLogs := s
	noLogs.Logs.On = false
	_, text = telemetryBundle(t, noLogs)
	if strings.Contains(text, "file_log") || strings.Contains(text, "log_enricher") {
		t.Error("logs are off, but something still reads them")
	}
	if text == all {
		t.Error("a settings change must change the pod, so it restarts")
	}
}

func TestTelemetrySettingsAreValidated(t *testing.T) {
	ok := DefaultTelemetry()
	if err := ok.Validate(); err != nil {
		t.Fatalf("off, with no store yet: %v", err)
	}
	ok.Enabled = true
	if ok.Validate() == nil {
		t.Fatal("turned on without a store")
	}
	store := TelemetryStore{Address: "https://ch.test:8443", Database: "obs_dev", WriteUser: "w", ReadUser: "r", RetentionDays: 7}
	ok.Store = store
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*TelemetryStore){
		"native protocol":      func(s *TelemetryStore) { s.Address = "tcp://ch.test:9000" },
		"login in the address": func(s *TelemetryStore) { s.Address = "https://u:p@ch.test:8443" },
		"shared database":      func(s *TelemetryStore) { s.Database = "default" },
		"odd database":         func(s *TelemetryStore) { s.Database = "obs; DROP" },
		"no read login":        func(s *TelemetryStore) { s.ReadUser = "" },
		"no retention":         func(s *TelemetryStore) { s.RetentionDays = 0 },
	} {
		bad := ok
		bad.Store = store
		change(&bad.Store)
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, change := range map[string]func(*Telemetry){
		"trace share": func(t *Telemetry) { t.Traces.Percent = 101 },
		"log share":   func(t *Telemetry) { t.Logs.Percent = 0 },
		"level":       func(t *Telemetry) { t.Logs.MinLevel = "loud" },
		"interval":    func(t *Telemetry) { t.Metrics.IntervalSeconds = 5 },
		"nothing on":  func(t *Telemetry) { t.Enabled, t.Traces.On, t.Logs.On, t.Metrics.On = true, false, false, false },
	} {
		s := DefaultTelemetry()
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
