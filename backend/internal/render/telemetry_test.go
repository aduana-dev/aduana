package render

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"aduana/backend/internal/logmask"
)

// The collector fills in ${...} anywhere in its configuration from the environment and
// fails on names that can't be variables, such as a replacement's ${0}. Only the
// configuration's own ${env:...} may reach it unescaped; every other $ is written $$.
func TestCollectorConfigEscapesDollars(t *testing.T) {
	s := destinationsCluster()
	s.Logs.Exclude = []string{`GET /healthz$`, `x${HOME}`}
	raw, err := json.Marshal(collectorConfig(s, logmask.OTTL([]logmask.Rule{{Name: "pin", Pattern: `pin=(?P<secret>\d+)$`}})))
	if err != nil {
		t.Fatal(err)
	}
	unescaped := regexp.MustCompile(`(^|[^$])(\$\$)*\$\{`)
	for _, m := range unescaped.FindAllStringIndex(string(raw), -1) {
		if !strings.HasPrefix(string(raw[m[1]:]), "env:") {
			t.Errorf("an unescaped ${ the collector would fill in: …%s…", raw[max(0, m[0]-40):min(len(raw), m[1]+20)])
		}
	}
	for _, want := range []string{`$${0}`, `$${secret}`, `healthz$$`, `x$${HOME}`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("config lacks %s", want)
		}
	}
}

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
	s.Store = TelemetryStore{Address: "https://ch.test:8443", Database: "obs_dev", WriteUser: "obs_writer", ReadUser: "obs_reader"}
	if kinds, _ := telemetryBundle(t, s); kinds["DaemonSet"] != 0 || kinds["Namespace"] != 1 {
		t.Fatalf("off by default, but: %v", kinds)
	}
	s.Enabled = true
	s.Metrics.RetentionDays = 30
	kinds, all := telemetryBundle(t, s)
	if kinds["DaemonSet"] != 1 || kinds["ServiceAccount"] != 1 || kinds["Namespace"] != 2 {
		t.Fatalf("kinds: %v", kinds)
	}
	for _, want := range []string{`"hostPID":true`, `"privileged":true`, "obi:1", "col:1", "file_log", "log_enricher", "cumulative_to_delta", `\"interval\": \"60s\"`,
		`\"endpoint\": \"https://ch.test:8443\"`, `\"database\": \"obs_dev\"`, `\"username\": \"obs_writer\"`, `\"ttl\": \"168h\"`, `\"ttl\": \"720h\"`, "clickhouse/traces", "clickhouse/logs", "clickhouse/metrics", "ADUANA_STORE_PASSWORD",
		"kubeletstats", "metrics/containers", ContainerCPU, ContainerMemory, PodNetwork, "K8S_NODE_IP", "status.hostIP"} {
		if !strings.Contains(all, want) {
			t.Errorf("lacks %s", want)
		}
	}
	if strings.Contains(all, "probabilistic_sampler") || strings.Contains(all, "filter/exclude") {
		t.Error("every log line is kept unless excluded")
	}
	// Both programs write their own lines as JSON, like every other aduana component.
	for _, want := range []string{`\"log_format\": \"json\"`, `\"encoding\": \"json\"`} {
		if !strings.Contains(all, want) {
			t.Errorf("lacks %s", want)
		}
	}

	// Logs only: no eBPF, so no privileged container.
	logsOnly := s
	logsOnly.Traces.On, logsOnly.Metrics.On = false, false
	logsOnly.Logs.Exclude = []string{`GET /healthz`, `"quoted"`}
	_, text := telemetryBundle(t, logsOnly)
	if strings.Contains(text, `"privileged":true`) || strings.Contains(text, "obi:1") || !strings.Contains(text, "filter/exclude") ||
		!strings.Contains(text, `IsMatch(log.body, \\\"GET /healthz\\\")`) || strings.Contains(text, "clickhouse/traces") {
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
	store := TelemetryStore{Address: "https://ch.test:8443", Database: "obs_dev", WriteUser: "w", ReadUser: "r"}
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
	} {
		bad := ok
		bad.Store = store
		change(&bad.Store)
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, change := range map[string]func(*Telemetry){
		"trace share":          func(t *Telemetry) { t.Traces.Percent = 101 },
		"level":                func(t *Telemetry) { t.Logs.MinLevel = "loud" },
		"no traces retention":  func(t *Telemetry) { t.Traces.RetentionDays = 0 },
		"long logs retention":  func(t *Telemetry) { t.Logs.RetentionDays = 366 },
		"no metrics retention": func(t *Telemetry) { t.Metrics.RetentionDays = 0 },
		"bad exclusion":        func(t *Telemetry) { t.Logs.Exclude = []string{"(unclosed"} },
		"blank exclusion":      func(t *Telemetry) { t.Logs.Exclude = []string{"  "} },
		"two-line exclusion":   func(t *Telemetry) { t.Logs.Exclude = []string{"a\nb"} },
		"nothing on":           func(t *Telemetry) { t.Enabled, t.Traces.On, t.Logs.On, t.Metrics.On = true, false, false, false },
	} {
		s := DefaultTelemetry()
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTelemetryKeepsTheRetentionSavedBeforeItWasPerSignal(t *testing.T) {
	old := ParseTelemetry([]byte(`{"enabled":true,"store":{"retentionDays":14},"logs":{"on":true,"percent":50},"metrics":{"on":true,"intervalSeconds":15,"routes":false}}`))
	if old.Traces.RetentionDays != 14 || old.Logs.RetentionDays != 14 || old.Metrics.RetentionDays != 14 || old.Store.LegacyRetentionDays != 0 {
		t.Fatalf("legacy retention: %+v", old)
	}
	if empty := ParseTelemetry(nil); empty.Logs.RetentionDays != 7 || empty.Logs.Exclude == nil {
		t.Fatalf("default: %+v", empty)
	}
	mixed := ParseTelemetry([]byte(`{"traces":{"on":true,"percent":5,"retentionDays":3},"logs":{"on":true,"retentionDays":30},"metrics":{"on":true,"retentionDays":90}}`))
	if mixed.Traces.RetentionDays != 3 || mixed.Logs.RetentionDays != 30 || mixed.Metrics.RetentionDays != 90 {
		t.Fatalf("per signal: %+v", mixed)
	}
}

func destinationsCluster() Telemetry {
	s := DefaultTelemetry()
	s.Enabled = true
	s.Store = TelemetryStore{Address: "https://ch.test:8443", Database: "obs_dev", WriteUser: "obs_writer", ReadUser: "obs_reader"}
	s.Logs.Exclude = []string{`GET /healthz`}
	s.Logs.MinLevel = "info"
	s.Destinations = []TelemetryDestination{
		{ID: "0a1b2c3d", Name: "Vendor", Endpoint: "https://otlp.vendor.test/otlp", Protocol: DestinationHTTP, Headers: []string{"Authorization", "X-Team"},
			Traces: true, Logs: &DestinationLogs{MinLevel: "error"}},
		{ID: "ffee0011", Name: "Mimir", Endpoint: "http://mimir.test", Protocol: DestinationGRPC, Headers: []string{},
			Metrics: &DestinationMetrics{Drop: []string{`^process\.`}, Delta: true}},
	}
	return s
}

func TestTelemetryDestinationsGetTheirOwnPipelines(t *testing.T) {
	s := destinationsCluster()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	c := collectorConfig(s, nil)
	plain := s
	plain.Destinations = nil
	base := collectorConfig(plain, nil)

	pipelines := c["service"].(obj)["pipelines"].(obj)
	basePipelines := base["service"].(obj)["pipelines"].(obj)
	// ClickHouse's pipelines and exporters are what they are without destinations.
	for name, p := range basePipelines {
		a, _ := json.Marshal(p)
		b, _ := json.Marshal(pipelines[name])
		if string(a) != string(b) {
			t.Errorf("pipeline %s changed: %s vs %s", name, a, b)
		}
	}
	for name, e := range base["exporters"].(obj) {
		a, _ := json.Marshal(e)
		b, _ := json.Marshal(c["exporters"].(obj)[name])
		if string(a) != string(b) {
			t.Errorf("exporter %s changed", name)
		}
	}
	for _, name := range []string{"k8s_attributes", "filter/exclude", "filter/level", "filter/requests"} {
		a, _ := json.Marshal(base["processors"].(obj)[name])
		b, _ := json.Marshal(c["processors"].(obj)[name])
		if string(a) != string(b) {
			t.Errorf("processor %s changed", name)
		}
	}

	procs := func(name string) string {
		p, ok := pipelines[name].(obj)
		if !ok {
			t.Fatalf("no pipeline %s in %v", name, pipelines)
		}
		return strings.Join(p["processors"].([]string), ",")
	}
	if got := procs("traces/0a1b2c3d"); got != "memory_limiter,k8s_attributes/names,transform/names,batch" {
		t.Errorf("traces: %s", got)
	}
	// The cluster's exclusions apply; ClickHouse's level doesn't, the destination's does.
	if got := procs("logs/0a1b2c3d"); got != "memory_limiter,k8s_attributes/names,filter/lines,transform/lines,filter/exclude,filter/level-0a1b2c3d,transform/names,batch" {
		t.Errorf("logs: %s", got)
	}
	if got := procs("metrics/ffee0011"); got != "memory_limiter,k8s_attributes/names,transform/names,filter/drop-ffee0011,cumulative_to_delta,batch" {
		t.Errorf("metrics: %s", got)
	}
	if got := procs("metrics/ffee0011-containers"); got != "memory_limiter,k8s_attributes/names,filter/app-containers,transform/names,filter/drop-ffee0011,cumulative_to_delta,batch" {
		t.Errorf("containers: %s", got)
	}
	for _, missing := range []string{"logs/ffee0011", "metrics/0a1b2c3d", "traces/ffee0011"} {
		if _, ok := pipelines[missing]; ok {
			t.Errorf("%s wasn't asked for", missing)
		}
	}
	if p := pipelines["traces/0a1b2c3d"].(obj); p["exporters"].([]string)[0] != "otlp_http/0a1b2c3d" {
		t.Errorf("traces go to %v", p["exporters"])
	}

	ex := c["exporters"].(obj)
	vendor := ex["otlp_http/0a1b2c3d"].(obj)
	if vendor["endpoint"] != "https://otlp.vendor.test/otlp" || vendor["headers"].(obj)["Authorization"] != "${env:ADUANA_DEST_0A1B2C3D_0}" || vendor["headers"].(obj)["X-Team"] != "${env:ADUANA_DEST_0A1B2C3D_1}" {
		t.Errorf("vendor exporter: %v", vendor)
	}
	mimir := ex["otlp_grpc/ffee0011"].(obj)
	if mimir["endpoint"] != "mimir.test:80" || mimir["tls"].(obj)["insecure"] != true {
		t.Errorf("grpc exporter: %v", mimir)
	}
	if !strings.Contains(fmt.Sprint(c["processors"].(obj)["filter/level-0a1b2c3d"]), `log.severity_text == "warn"`) ||
		strings.Contains(fmt.Sprint(c["processors"].(obj)["filter/level-0a1b2c3d"]), `"error"`) {
		t.Errorf("destination level: %v", c["processors"].(obj)["filter/level-0a1b2c3d"])
	}

	// The header values travel sealed and reach the collector as environment variables.
	p, err := ClusterBundle("c1", "gc", "issuer", nil, &TelemetryTarget{Settings: s, OBIImage: "obi:1", CollectorImage: "col:1", SecretsVersion: "3"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	var ref map[string]string
	for _, r := range p.SecretRefs {
		if r.Name == TelemetrySecret {
			ref = r.Entries
		}
	}
	if ref["dest-0a1b2c3d-0"] != TelemetryKeyPrefix+"dest:0a1b2c3d:Authorization" || ref["dest-0a1b2c3d-1"] != TelemetryKeyPrefix+"dest:0a1b2c3d:X-Team" {
		t.Errorf("secret entries: %v", ref)
	}
	if id, h, ok := ParseDestinationSealedName("dest:0a1b2c3d:Authorization"); !ok || id != "0a1b2c3d" || h != "Authorization" {
		t.Errorf("parse: %s %s %v", id, h, ok)
	}
	var all string
	for _, m := range p.Manifests {
		all += string(m)
	}
	if !strings.Contains(all, `"name":"ADUANA_DEST_0A1B2C3D_1","valueFrom":{"secretKeyRef":{"key":"dest-0a1b2c3d-1"`) {
		t.Error("the collector doesn't get the header values")
	}
}

func TestTelemetryDestinationsAreValidated(t *testing.T) {
	for name, change := range map[string]func(*Telemetry){
		"too many": func(t *Telemetry) {
			for i := 0; i < 5; i++ {
				d := t.Destinations[1]
				d.ID, d.Name = fmt.Sprintf("0000000%d", i), fmt.Sprint("n", i)
				t.Destinations = append(t.Destinations, d)
			}
		},
		"same name":         func(t *Telemetry) { t.Destinations[1].Name = "vendor" },
		"same id":           func(t *Telemetry) { t.Destinations[1].ID = t.Destinations[0].ID },
		"no name":           func(t *Telemetry) { t.Destinations[0].Name = "" },
		"bad id":            func(t *Telemetry) { t.Destinations[0].ID = "x" },
		"bad endpoint":      func(t *Telemetry) { t.Destinations[0].Endpoint = "otlp.vendor.test" },
		"login in endpoint": func(t *Telemetry) { t.Destinations[0].Endpoint = "https://u:p@otlp.vendor.test" },
		"grpc path":         func(t *Telemetry) { t.Destinations[1].Endpoint = "http://mimir.test/otlp" },
		"protocol":          func(t *Telemetry) { t.Destinations[0].Protocol = "zipkin" },
		"bad header":        func(t *Telemetry) { t.Destinations[0].Headers = []string{"Bad Header"} },
		"twice header":      func(t *Telemetry) { t.Destinations[0].Headers = []string{"A", "a"} },
		"content type":      func(t *Telemetry) { t.Destinations[0].Headers = []string{"Content-Type"} },
		"nothing sent":      func(t *Telemetry) { t.Destinations[0].Traces, t.Destinations[0].Logs = false, nil },
		"signal off":        func(t *Telemetry) { t.Logs.On = false },
		"bad level":         func(t *Telemetry) { t.Destinations[0].Logs.MinLevel = "loud" },
		"bad drop":          func(t *Telemetry) { t.Destinations[1].Metrics.Drop = []string{"(x"} },
	} {
		s := destinationsCluster()
		change(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if d := ParseTelemetry([]byte(`{"destinations":[{"id":"0a1b2c3d","metrics":{}}]}`)).Destinations; d[0].Headers == nil || d[0].Metrics.Drop == nil {
		t.Errorf("lists stay lists: %+v", d)
	}
}

// Masking runs in transform/lines, after the level and trace are read, and every logs
// pipeline runs it: ClickHouse's and each destination's.
func TestTelemetryMasksLogLinesInEveryPipeline(t *testing.T) {
	s := destinationsCluster()
	masking := []string{`replace_pattern(log.body, "a", "b")`, `replace_pattern(log.body, "c", "d")`}
	c := collectorConfig(s, masking)
	statements := c["processors"].(obj)["transform/lines"].(obj)["log_statements"].([]obj)[0]["statements"].([]string)
	if got := statements[len(statements)-2:]; got[0] != masking[0] || got[1] != masking[1] {
		t.Errorf("masking isn't last: %v", got)
	}
	if !reflect.DeepEqual(statements[:len(statements)-2], logStatements()) {
		t.Error("masking changed the other statements")
	}
	for name, p := range c["service"].(obj)["pipelines"].(obj) {
		if strings.HasPrefix(name, "logs") && !slices.Contains(p.(obj)["processors"].([]string), "transform/lines") {
			t.Errorf("pipeline %s doesn't mask", name)
		}
	}
}
