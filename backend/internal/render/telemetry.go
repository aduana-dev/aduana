package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	agentv1 "aduana/proto/agent/v1"
)

// The telemetry pod runs in its own namespace, which must allow privileged pods: loading
// eBPF programs needs them.
const (
	TelemetryNamespace = "aduana-telemetry"
	telemetryName      = "aduana-telemetry"
	// TelemetrySecret holds how to reach the cluster's ClickHouse: the collectors read the
	// write password from it, the agent the address, database and read login.
	TelemetrySecret = "aduana-telemetry-store"
	// TelemetryKeyPrefix marks a sealed value that comes from the cluster's store
	// settings. What follows is one of the TelemetryStore* names.
	TelemetryKeyPrefix = "telemetry-store:"
)

// The entries of TelemetrySecret, which are also the names of its sealed values.
const (
	TelemetryStoreAddress       = "address"
	TelemetryStoreDatabase      = "database"
	TelemetryStoreWriteUser     = "write-user"
	TelemetryStoreWritePassword = "write-password"
	TelemetryStoreReadUser      = "read-user"
	TelemetryStoreReadPassword  = "read-password"
)

// Telemetry is a cluster's observability switch and each signal's sampling.
type Telemetry struct {
	Enabled bool             `json:"enabled"`
	Store   TelemetryStore   `json:"store"`
	Traces  TelemetryTraces  `json:"traces"`
	Logs    TelemetryLogs    `json:"logs"`
	Metrics TelemetryMetrics `json:"metrics"`
}

// TelemetryStore is the ClickHouse a cluster writes its telemetry to. The cluster must
// reach it; the platform needn't. Passwords are kept apart, encrypted.
type TelemetryStore struct {
	Address   string `json:"address"`   // ClickHouse's HTTP interface, such as https://clickhouse.internal:8443
	Database  string `json:"database"`  // This cluster's own database
	WriteUser string `json:"writeUser"` // The collectors' login: creates tables and inserts
	ReadUser  string `json:"readUser"`  // The agent's login, for the platform's queries: selects only
	// LegacyRetentionDays is the single retention clusters had before each signal got its
	// own. ParseTelemetry moves it onto the signals; it is never written back.
	LegacyRetentionDays int `json:"retentionDays,omitempty"`
}

var storeName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func (st TelemetryStore) validate() error {
	u, err := url.Parse(st.Address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || strings.Trim(u.Path, "/") != "" {
		return errors.New("the ClickHouse address must look like https://clickhouse.example.com:8443")
	}
	if !storeName.MatchString(st.Database) {
		return errors.New("the database name may hold letters, digits and underscores")
	}
	if strings.EqualFold(st.Database, "default") || strings.EqualFold(st.Database, "system") {
		return errors.New("give the cluster a database of its own, not default or system")
	}
	if !storeName.MatchString(st.WriteUser) || !storeName.MatchString(st.ReadUser) {
		return errors.New("enter the write and read logins; their names may hold letters, digits and underscores")
	}
	return nil
}

type TelemetryTraces struct {
	On            bool `json:"on"`
	Percent       int  `json:"percent"`       // Share of requests traced, 1 to 100
	RetentionDays int  `json:"retentionDays"` // How long spans are kept, 1 to 365
}

// Every log line is kept, unless it is under the lowest level or matches an exclusion.
type TelemetryLogs struct {
	On            bool     `json:"on"`
	MinLevel      string   `json:"minLevel"`      // Lowest level kept; empty keeps every line
	Exclude       []string `json:"exclude"`       // Lines matching any of these regular expressions are dropped
	RetentionDays int      `json:"retentionDays"` // How long lines are kept, 1 to 365
}

// Metrics count every request, so they have no share to sample. They are sent every
// metricsIntervalSeconds, with each route counted on its own.
type TelemetryMetrics struct {
	On            bool `json:"on"`
	RetentionDays int  `json:"retentionDays"` // How long metrics are kept, 1 to 365
}

const (
	metricsIntervalSeconds = 60
	defaultRetentionDays   = 7
	maxRetentionDays       = 365
	maxLogExclusions       = 20
	maxLogExclusionLength  = 200
)

// DefaultTelemetry is what a cluster gets until someone changes it: off, and when turned
// on, 10% of traces, every log line and metrics, each kept for a week.
func DefaultTelemetry() Telemetry {
	return Telemetry{
		Traces:  TelemetryTraces{On: true, Percent: 10, RetentionDays: defaultRetentionDays},
		Logs:    TelemetryLogs{On: true, Exclude: []string{}, RetentionDays: defaultRetentionDays},
		Metrics: TelemetryMetrics{On: true, RetentionDays: defaultRetentionDays},
	}
}

// ParseTelemetry reads stored settings. An empty document is the default. Settings saved
// with one retention for every signal get it on each of them.
func ParseTelemetry(raw []byte) Telemetry {
	t := DefaultTelemetry()
	t.Traces.RetentionDays, t.Logs.RetentionDays, t.Metrics.RetentionDays = 0, 0, 0
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &t)
	}
	fallback := t.Store.LegacyRetentionDays
	if fallback < 1 {
		fallback = defaultRetentionDays
	}
	for _, d := range []*int{&t.Traces.RetentionDays, &t.Logs.RetentionDays, &t.Metrics.RetentionDays} {
		if *d == 0 {
			*d = fallback
		}
	}
	t.Store.LegacyRetentionDays = 0
	if t.Logs.Exclude == nil {
		t.Logs.Exclude = []string{}
	}
	return t
}

func (t Telemetry) Validate() error {
	if t.Traces.Percent < 1 || t.Traces.Percent > 100 {
		return errors.New("trace sampling must be from 1% to 100%")
	}
	for _, r := range []struct {
		signal string
		days   int
	}{{"traces", t.Traces.RetentionDays}, {"logs", t.Logs.RetentionDays}, {"metrics", t.Metrics.RetentionDays}} {
		if r.days < 1 || r.days > maxRetentionDays {
			return fmt.Errorf("%s must be kept from 1 to %d days", r.signal, maxRetentionDays)
		}
	}
	if len(t.Logs.Exclude) > maxLogExclusions {
		return fmt.Errorf("at most %d log exclusions", maxLogExclusions)
	}
	for _, p := range t.Logs.Exclude {
		if strings.TrimSpace(p) == "" || len(p) > maxLogExclusionLength || strings.ContainsAny(p, "\r\n") {
			return fmt.Errorf("each log exclusion must be one line of at most %d characters", maxLogExclusionLength)
		}
		if _, err := regexp.Compile(p); err != nil {
			return fmt.Errorf("the log exclusion %q is not a valid regular expression", p)
		}
	}
	switch t.Logs.MinLevel {
	case "", "debug", "info", "warn", "error":
	default:
		return errors.New("the lowest log level must be debug, info, warn or error")
	}
	if t.Enabled && !t.Traces.On && !t.Logs.On && !t.Metrics.On {
		return errors.New("turn on at least one of traces, logs and metrics")
	}
	// The store may be left empty while observability is off.
	if t.Enabled || t.Store.Address != "" || t.Store.Database != "" {
		return t.Store.validate()
	}
	return nil
}

// TelemetryTarget is what the telemetry pod needs beyond the cluster's settings.
type TelemetryTarget struct {
	Settings       Telemetry
	OBIImage       string
	CollectorImage string
	// SecretsVersion changes when a password does, so the pods restart and read the new one.
	SecretsVersion string
}

// managedPods selects the pods aduana deployed, the only ones observed.
var managedPods = obj{"k8s_pod_labels": obj{labelManaged: "true"}}

// obiConfig is the eBPF engine's configuration. It sends to the collector in the same pod.
func obiConfig(t Telemetry) obj {
	const collector = "http://127.0.0.1:4318"
	c := obj{
		"discovery": obj{"instrument": []obj{managedPods}},
		"attributes": obj{"kubernetes": obj{
			"enable": true,
			// The app's ID becomes the service name, so every metric and span says whose it is.
			"resource_labels": obj{"service.name": []string{labelAppID}},
		}},
		"ebpf": obj{"context_propagation": "all"},
	}
	if t.Metrics.On {
		c["metrics"] = obj{"features": []string{"application"}}
		c["otel_metrics_export"] = obj{
			"endpoint": collector, "protocol": "http/protobuf",
			"interval": strconv.Itoa(metricsIntervalSeconds) + "s",
		}
		// Paths are grouped into routes (/users/{id}), or every URL would be its own series.
		c["routes"] = obj{"unmatched": "heuristic"}
	}
	if t.Traces.On {
		c["otel_traces_export"] = obj{
			"endpoint": collector, "protocol": "http/protobuf",
			"sampler": obj{"name": "parentbased_traceidratio", "arg": strconv.FormatFloat(float64(t.Traces.Percent)/100, 'f', 2, 64)},
		}
		if t.Logs.On {
			// Stamps each log line with the trace it belongs to, so the two can be linked.
			c["ebpf"].(obj)["log_enricher"] = obj{"services": []obj{{"service": []obj{managedPods}}}}
		}
	}
	return c
}

// levelWords are the spellings of each level, most severe first.
var levelWords = []struct{ level, words string }{
	{"fatal", "fatal|critical|crit|panic|emerg"},
	{"error", "error|err"},
	{"warn", "warning|warn"},
	{"info", "information|info|notice"},
	{"debug", "debug"},
	{"trace", "trace"},
}

// ottlString writes s as an OTTL string literal.
func ottlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// logStatements are what the collector works out for every log line: whose it is, its
// level, and the trace OBI stamped onto it. They run in order.
func logStatements() []string {
	out := []string{
		// The app's ID is the service name of everything stored, as it is for metrics and traces.
		`set(resource.attributes["service.name"], resource.attributes["aduana.app_id"])`,
	}
	level := func(l, pattern string) string {
		return `set(log.severity_text, "` + l + `") where log.severity_text == "" and IsMatch(log.body, ` + ottlString(pattern) + `)`
	}
	// A level the line states as a field wins over a level word that merely appears in it.
	for _, lw := range levelWords {
		out = append(out, level(lw.level, `(?i)(?:"(?:level|severity|lvl)"\s*:\s*"(?:`+lw.words+`)"|\b(?:level|lvl|severity)="?(?:`+lw.words+`)\b)`))
	}
	for _, lw := range levelWords {
		out = append(out, level(lw.level, `\b(?:`+strings.ToUpper(lw.words)+`)\b`))
	}
	const trace, span = `trace_id"?\s*[=:]\s*"?(?P<id>[0-9a-f]{32})`, `span_id"?\s*[=:]\s*"?(?P<id>[0-9a-f]{16})`
	return append(out,
		`set(log.trace_id.string, ExtractPatterns(log.body, `+ottlString(trace)+`)["id"]) where IsMatch(log.body, `+ottlString(trace)+`)`,
		`set(log.span_id.string, ExtractPatterns(log.body, `+ottlString(span)+`)["id"]) where IsMatch(log.body, `+ottlString(span)+`)`,
	)
}

// belowLevel is an OTTL condition matching lines under the lowest level kept. A line
// whose level couldn't be told matches nothing, so it is always kept.
func belowLevel(min string) string {
	var under []string
	for i := len(levelWords) - 1; i >= 0 && levelWords[i].level != min; i-- {
		under = append(under, `log.severity_text == "`+levelWords[i].level+`"`)
	}
	return strings.Join(under, " or ")
}

// The container metrics the collector keeps, as kubeletstats names them, and how often it
// reads them. CPU is in cores; memory is the working set, in bytes, which is what the
// kernel counts against the memory limit.
const (
	ContainerCPU          = "container.cpu.usage"
	ContainerMemory       = "container.memory.working_set"
	containerUsageSeconds = 60
)

// collectorConfig is the OpenTelemetry Collector's configuration: it receives from OBI,
// tails the container log files, and writes everything to the cluster's ClickHouse.
func collectorConfig(t Telemetry) obj {
	// One exporter a signal, each making its own tables with that signal's lifetime.
	exporter := func(days int) obj {
		return obj{
			"endpoint": t.Store.Address,
			"database": t.Store.Database,
			"username": t.Store.WriteUser,
			"password": "${env:ADUANA_STORE_PASSWORD}",
			// The exporter makes its tables on its first start, with this as their lifetime.
			"create_schema":    true,
			"ttl":              strconv.Itoa(days*24) + "h",
			"timeout":          "15s",
			"sending_queue":    obj{"queue_size": 200},
			"retry_on_failure": obj{"max_elapsed_time": "300s"},
		}
	}
	exporterConfigs := obj{}
	pipelines := obj{}
	receivers := obj{}
	processors := obj{
		"memory_limiter": obj{"check_interval": "1s", "limit_percentage": 80, "spike_limit_percentage": 20},
		"batch":          obj{"send_batch_size": 5000, "send_batch_max_size": 10000, "timeout": "5s"},
	}
	if t.Traces.On || t.Metrics.On {
		receivers["otlp"] = obj{"protocols": obj{"http": obj{"endpoint": "127.0.0.1:4318"}}}
	}
	if t.Logs.On || t.Metrics.On {
		// Says which app a log line or a container's usage belongs to, from its pod's labels.
		processors["k8s_attributes"] = obj{
			"auth_type": "serviceAccount",
			"filter":    obj{"node_from_env_var": "K8S_NODE_NAME"},
			"extract": obj{
				"metadata": []string{"k8s.pod.name"},
				"labels":   []obj{{"tag_name": "aduana.app_id", "key": labelAppID, "from": "pod"}},
			},
			"pod_association": []obj{{"sources": []obj{{"from": "resource_attribute", "name": "k8s.pod.uid"}}}},
		}
	}
	if t.Traces.On {
		exporterConfigs["clickhouse/traces"] = exporter(t.Traces.RetentionDays)
		pipelines["traces"] = obj{"receivers": []string{"otlp"}, "processors": []string{"memory_limiter", "batch"}, "exporters": []string{"clickhouse/traces"}}
	}
	if t.Metrics.On {
		// Only how long requests took is kept, as deltas: they can be summed over any
		// window, whichever node or restart they came from.
		processors["filter/requests"] = obj{
			"error_mode": "ignore",
			"metrics":    obj{"metric": []string{`not IsMatch(metric.name, "^(http|rpc|db)\\..*\\.duration$")`}},
		}
		processors["cumulative_to_delta"] = obj{}
		exporterConfigs["clickhouse/metrics"] = exporter(t.Metrics.RetentionDays)
		exporters := []string{"clickhouse/metrics"}
		pipelines["metrics"] = obj{"receivers": []string{"otlp"}, "processors": []string{"memory_limiter", "filter/requests", "cumulative_to_delta", "batch"}, "exporters": exporters}

		// How much CPU and memory each app container uses, read from the node's kubelet,
		// which needs get on nodes/stats. Gauges, so they go apart from the request metrics.
		receivers["kubeletstats"] = obj{
			"auth_type":            "serviceAccount",
			"endpoint":             "https://${env:K8S_NODE_IP}:10250",
			"insecure_skip_verify": true, // Kubelets usually serve a self-signed certificate
			"collection_interval":  strconv.Itoa(containerUsageSeconds) + "s",
			"metric_groups":        []string{"container"},
		}
		processors["filter/containers"] = obj{
			"error_mode": "ignore",
			"metrics": obj{"metric": []string{
				`metric.name != "` + ContainerCPU + `" and metric.name != "` + ContainerMemory + `"`,
				// Every app container is named "app"; anything else isn't an app's.
				`resource.attributes["aduana.app_id"] == nil or resource.attributes["k8s.container.name"] != "app"`,
			}},
		}
		processors["transform/containers"] = obj{
			"error_mode":        "ignore",
			"metric_statements": []obj{{"context": "resource", "statements": []string{`set(attributes["service.name"], attributes["aduana.app_id"])`}}},
		}
		pipelines["metrics/containers"] = obj{
			"receivers":  []string{"kubeletstats"},
			"processors": []string{"memory_limiter", "k8s_attributes", "filter/containers", "transform/containers", "batch"},
			"exporters":  exporters,
		}
	}
	if t.Logs.On {
		// Every app container is named "app", so this reads apps' logs and nothing else's.
		receivers["file_log"] = obj{
			"include":           []string{"/var/log/pods/*/app/*.log"},
			"include_file_path": true,
			"start_at":          "end",
			"operators":         []obj{{"type": "container"}},
		}
		// Left out: a container named "app" that aduana didn't deploy, which has no app ID,
		// and lines with nothing to read. OBI leaves NUL bytes where it rewrote a line.
		drop := []string{`resource.attributes["aduana.app_id"] == nil`, `IsMatch(log.body, "^[\\x00\\s]*$")`}
		processors["filter/lines"] = obj{"error_mode": "ignore", "logs": obj{"log_record": drop}}
		processors["transform/lines"] = obj{
			"error_mode":     "ignore",
			"log_statements": []obj{{"context": "log", "statements": logStatements()}},
		}
		chain := []string{"memory_limiter", "k8s_attributes", "filter/lines", "transform/lines"}
		if under := belowLevel(t.Logs.MinLevel); t.Logs.MinLevel != "" && under != "" {
			processors["filter/level"] = obj{"error_mode": "ignore", "logs": obj{"log_record": []string{under}}}
			chain = append(chain, "filter/level")
		}
		if len(t.Logs.Exclude) > 0 {
			var match []string
			for _, p := range t.Logs.Exclude {
				match = append(match, `IsMatch(log.body, `+ottlString(p)+`)`)
			}
			processors["filter/exclude"] = obj{"error_mode": "ignore", "logs": obj{"log_record": match}}
			chain = append(chain, "filter/exclude")
		}
		exporterConfigs["clickhouse/logs"] = exporter(t.Logs.RetentionDays)
		pipelines["logs"] = obj{"receivers": []string{"file_log"}, "processors": append(chain, "batch"), "exporters": []string{"clickhouse/logs"}}
	}
	return obj{
		"receivers":  receivers,
		"processors": processors,
		"exporters":  exporterConfigs,
		"service": obj{
			"pipelines": pipelines,
			"telemetry": obj{"metrics": obj{"level": "none"}},
		},
	}
}

// addTelemetry puts the telemetry pod into the cluster bundle. Its ServiceAccount's
// read-only ClusterRole comes from the install manifest: the agent writes no RBAC.
func (b *builder) addTelemetry(t TelemetryTarget) {
	s := t.Settings
	labels := map[string]string{labelManaged: "true", labelScope: ClusterScope}
	nsLabels := map[string]string{labelManaged: "true", labelScope: ClusterScope, "pod-security.kubernetes.io/enforce": "privileged"}
	b.add(obj{"apiVersion": "v1", "kind": "Namespace", "metadata": meta(TelemetryNamespace, "", nsLabels)})
	b.add(obj{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(telemetryName, TelemetryNamespace, labels)})
	entries := map[string]string{}
	for _, name := range []string{TelemetryStoreAddress, TelemetryStoreDatabase, TelemetryStoreWriteUser, TelemetryStoreWritePassword, TelemetryStoreReadUser, TelemetryStoreReadPassword} {
		entries[name] = TelemetryKeyPrefix + name
	}
	b.payload.SecretRefs = append(b.payload.SecretRefs, &agentv1.SecretRef{Namespace: TelemetryNamespace, Name: TelemetrySecret, Labels: labels, Entries: entries})

	// JSON is YAML, so both programs read these as they are.
	obi, err := json.MarshalIndent(obiConfig(s), "", "  ")
	if err != nil {
		b.fail(err)
		return
	}
	collector, err := json.MarshalIndent(collectorConfig(s), "", "  ")
	if err != nil {
		b.fail(err)
		return
	}
	b.add(obj{
		"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(telemetryName, TelemetryNamespace, labels),
		"data": obj{"obi.yaml": string(obi), "collector.yaml": string(collector)},
	})
	// Neither program reloads its file, so a changed configuration restarts the pods.
	sum := sha256.Sum256(append(append(obi, collector...), t.SecretsVersion...))

	selector := map[string]string{"app": telemetryName}
	hostPath := func(name, path string) obj { return obj{"name": name, "hostPath": obj{"path": path}} }
	volumes := []obj{{"name": "config", "configMap": obj{"name": telemetryName}}}
	containers := []obj{}
	if s.Traces.On || s.Metrics.On {
		volumes = append(volumes, hostPath("tracefs", "/sys/kernel/tracing"), hostPath("bpffs", "/sys/fs/bpf"),
			obj{"name": "obi-run", "emptyDir": obj{}})
		containers = append(containers, obj{
			"name": "obi", "image": t.OBIImage, "imagePullPolicy": "IfNotPresent",
			"env": []obj{{"name": "OTEL_EBPF_CONFIG_PATH", "value": "/config/obi.yaml"}},
			// eBPF programs are loaded into the node's kernel, which needs a privileged
			// container that sees the node's processes.
			"securityContext": obj{"privileged": true, "runAsUser": 0, "readOnlyRootFilesystem": true},
			"volumeMounts": []obj{
				{"name": "config", "mountPath": "/config", "readOnly": true},
				{"name": "tracefs", "mountPath": "/sys/kernel/tracing"},
				{"name": "bpffs", "mountPath": "/sys/fs/bpf"},
				{"name": "obi-run", "mountPath": "/var/run/obi"},
			},
			"resources": obj{"requests": obj{"cpu": "100m", "memory": "256Mi"}, "limits": obj{"memory": "1Gi"}},
		})
	}
	volumes = append(volumes, hostPath("pod-logs", "/var/log/pods"))
	containers = append(containers, obj{
		"name": "collector", "image": t.CollectorImage, "imagePullPolicy": "IfNotPresent",
		"args": []string{"--config=/config/collector.yaml"},
		"env": []obj{
			{"name": "K8S_NODE_NAME", "valueFrom": obj{"fieldRef": obj{"fieldPath": "spec.nodeName"}}},
			{"name": "K8S_NODE_IP", "valueFrom": obj{"fieldRef": obj{"fieldPath": "status.hostIP"}}},
			{"name": "ADUANA_STORE_PASSWORD", "valueFrom": obj{"secretKeyRef": obj{"name": TelemetrySecret, "key": TelemetryStoreWritePassword}}},
		},
		// Container log files belong to root. It needs nothing else of root's.
		"securityContext": obj{
			"runAsUser": 0, "allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true,
			"capabilities": obj{"drop": []string{"ALL"}},
		},
		"volumeMounts": []obj{
			{"name": "config", "mountPath": "/config", "readOnly": true},
			{"name": "pod-logs", "mountPath": "/var/log/pods", "readOnly": true},
		},
		"resources": obj{"requests": obj{"cpu": "50m", "memory": "128Mi"}, "limits": obj{"memory": "512Mi"}},
	})
	podMeta := obj{"labels": selector, "annotations": map[string]string{"aduana.io/config-hash": hex.EncodeToString(sum[:])[:16]}}
	b.add(obj{
		"apiVersion": "apps/v1", "kind": "DaemonSet", "metadata": meta(telemetryName, TelemetryNamespace, labels),
		"spec": obj{
			"selector":       obj{"matchLabels": selector},
			"updateStrategy": obj{"type": "RollingUpdate", "rollingUpdate": obj{"maxUnavailable": "25%"}},
			"template": obj{
				"metadata": podMeta,
				"spec": obj{
					"serviceAccountName": telemetryName,
					"hostPID":            true,
					// Every node runs apps, so every node is observed, tainted or not.
					"tolerations": []obj{{"operator": "Exists"}},
					"containers":  containers,
					"volumes":     volumes,
				},
			},
		},
	})
}

// Description is a short account of the settings, for the audit log.
func (t Telemetry) Description() string {
	if !t.Enabled {
		return "off"
	}
	return fmt.Sprintf("store %s/%s, traces %v %d%% kept %dd, logs %v from %q excluding %d kept %dd, metrics %v kept %dd",
		t.Store.Address, t.Store.Database, t.Traces.On, t.Traces.Percent, t.Traces.RetentionDays,
		t.Logs.On, t.Logs.MinLevel, len(t.Logs.Exclude), t.Logs.RetentionDays, t.Metrics.On, t.Metrics.RetentionDays)
}
