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
	// Destinations get the cluster's telemetry as well as its ClickHouse, which aduana
	// reads and always keeps.
	Destinations []TelemetryDestination `json:"destinations"`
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

// TelemetryDestination is a backend outside aduana that also gets some of a cluster's
// telemetry, over OTLP. Header values, which usually hold an API key, are kept apart,
// encrypted, like the store's passwords.
type TelemetryDestination struct {
	ID       string `json:"id"`       // Assigned by the platform, never changed; keys the header values
	Name     string `json:"name"`     // Shown on the Clusters page and in the audit log
	Endpoint string `json:"endpoint"` // For HTTP, the base the signal's path (/v1/traces) is added to
	Protocol string `json:"protocol"` // DestinationHTTP or DestinationGRPC
	// Headers are the names of the headers sent with every request. Their values are secret.
	Headers []string            `json:"headers"`
	Traces  bool                `json:"traces"`  // The same traces ClickHouse gets
	Logs    *DestinationLogs    `json:"logs"`    // Nil when it gets no logs
	Metrics *DestinationMetrics `json:"metrics"` // Nil when it gets no metrics
}

// DestinationLogs is what a destination keeps of the log lines. The cluster's exclusions
// apply to it as they do to ClickHouse; only the lowest level is its own.
type DestinationLogs struct {
	MinLevel string `json:"minLevel"` // Lowest level sent; empty sends every line
}

// DestinationMetrics: a destination gets every metric the pod gathers, not only the ones
// aduana keeps, less those its drop rules match.
type DestinationMetrics struct {
	Drop  []string `json:"drop"`  // Regular expressions matched against the metric's name
	Delta bool     `json:"delta"` // Send as deltas rather than running totals
}

const (
	DestinationHTTP = "http"
	DestinationGRPC = "grpc"

	maxDestinations     = 5
	maxDestinationName  = 60
	maxDestinationHeads = 10
	maxDropRules        = 20
)

var (
	destinationID = regexp.MustCompile(`^[0-9a-f]{8}$`)
	// headerName is an HTTP token, which gRPC metadata keys also are.
	headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,100}$")
)

func (d TelemetryDestination) validate(t Telemetry) error {
	name := strings.TrimSpace(d.Name)
	if name == "" || len(name) > maxDestinationName || name != d.Name {
		return fmt.Errorf("give each destination a name of at most %d characters", maxDestinationName)
	}
	if !destinationID.MatchString(d.ID) {
		return fmt.Errorf("the destination %q isn't one of this cluster's", d.Name)
	}
	u, err := url.Parse(d.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("the endpoint of %q must look like https://otlp.example.com", d.Name)
	}
	if d.Protocol != DestinationHTTP && d.Protocol != DestinationGRPC {
		return fmt.Errorf("the protocol of %q must be HTTP or gRPC", d.Name)
	}
	if d.Protocol == DestinationGRPC && strings.Trim(u.Path, "/") != "" {
		return fmt.Errorf("a gRPC endpoint has no path: give %q only its address and port", d.Name)
	}
	if len(d.Headers) > maxDestinationHeads {
		return fmt.Errorf("%q may send at most %d headers", d.Name, maxDestinationHeads)
	}
	seen := map[string]bool{}
	for _, h := range d.Headers {
		lower := strings.ToLower(h)
		if !headerName.MatchString(h) {
			return fmt.Errorf("the header %q of %q isn't a valid header name", h, d.Name)
		}
		if lower == "content-type" || lower == "content-encoding" || lower == "content-length" || lower == "host" {
			return fmt.Errorf("%q can't set the header %s", d.Name, h)
		}
		if seen[lower] {
			return fmt.Errorf("%q sends the header %s twice", d.Name, h)
		}
		seen[lower] = true
	}
	if !d.Traces && d.Logs == nil && d.Metrics == nil {
		return fmt.Errorf("choose what %q gets: traces, logs or metrics", d.Name)
	}
	for _, s := range []struct {
		signal     string
		wanted, on bool
	}{{"traces", d.Traces, t.Traces.On}, {"logs", d.Logs != nil, t.Logs.On}, {"metrics", d.Metrics != nil, t.Metrics.On}} {
		if s.wanted && !s.on {
			return fmt.Errorf("turn on %s for this cluster before sending them to %q", s.signal, d.Name)
		}
	}
	if d.Logs != nil && !validLevel(d.Logs.MinLevel) {
		return fmt.Errorf("the lowest log level of %q must be debug, info, warn or error", d.Name)
	}
	if d.Metrics != nil {
		if len(d.Metrics.Drop) > maxDropRules {
			return fmt.Errorf("%q may have at most %d drop rules", d.Name, maxDropRules)
		}
		for _, p := range d.Metrics.Drop {
			if err := validPattern(p); err != nil {
				return fmt.Errorf("the drop rule %q of %q %s", p, d.Name, err)
			}
		}
	}
	return nil
}

func validLevel(l string) bool {
	switch l {
	case "", "debug", "info", "warn", "error":
		return true
	}
	return false
}

// validPattern checks a regular expression an operator wrote, for an exclusion or a drop
// rule. The error completes a sentence that names the pattern.
func validPattern(p string) error {
	if strings.TrimSpace(p) == "" || len(p) > maxLogExclusionLength || strings.ContainsAny(p, "\r\n") {
		return fmt.Errorf("must be one line of at most %d characters", maxLogExclusionLength)
	}
	if _, err := regexp.Compile(p); err != nil {
		return errors.New("is not a valid regular expression")
	}
	return nil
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
		Traces:       TelemetryTraces{On: true, Percent: 10, RetentionDays: defaultRetentionDays},
		Logs:         TelemetryLogs{On: true, Exclude: []string{}, RetentionDays: defaultRetentionDays},
		Metrics:      TelemetryMetrics{On: true, RetentionDays: defaultRetentionDays},
		Destinations: []TelemetryDestination{},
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
	t.Destinations = NormalizeDestinations(t.Destinations)
	return t
}

// NormalizeDestinations gives empty lists rather than nil ones, as the UI expects.
func NormalizeDestinations(ds []TelemetryDestination) []TelemetryDestination {
	if ds == nil {
		return []TelemetryDestination{}
	}
	for i := range ds {
		if ds[i].Headers == nil {
			ds[i].Headers = []string{}
		}
		if ds[i].Metrics != nil && ds[i].Metrics.Drop == nil {
			ds[i].Metrics.Drop = []string{}
		}
	}
	return ds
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
		if err := validPattern(p); err != nil {
			return fmt.Errorf("the log exclusion %q %s", p, err)
		}
	}
	if !validLevel(t.Logs.MinLevel) {
		return errors.New("the lowest log level must be debug, info, warn or error")
	}
	if t.Enabled && !t.Traces.On && !t.Logs.On && !t.Metrics.On {
		return errors.New("turn on at least one of traces, logs and metrics")
	}
	if len(t.Destinations) > maxDestinations {
		return fmt.Errorf("a cluster can send to at most %d destinations", maxDestinations)
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, d := range t.Destinations {
		if err := d.validate(t); err != nil {
			return err
		}
		if names[strings.ToLower(d.Name)] {
			return fmt.Errorf("two destinations are called %q", d.Name)
		}
		if ids[d.ID] {
			return fmt.Errorf("the destination %q is listed twice", d.Name)
		}
		names[strings.ToLower(d.Name)], ids[d.ID] = true, true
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
	// LogMasking are the OTTL statements that mask secrets in log lines, run on every line
	// before it is stored or sent on (see logmask.OTTL).
	LogMasking []string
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
		// Its own lines are JSON, like those of every other aduana component.
		"log_format": "json",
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

// ottlString writes s as an OTTL string literal, ready for the collector's configuration.
func ottlString(s string) string {
	return configText(`"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`)
}

// configText escapes text for the collector's configuration, which reads ${...} anywhere
// in it as a variable to fill in: $$ stands for a lone $. A regular expression's $ anchor
// and a replacement's ${1} reach OTTL as written.
func configText(s string) string {
	return strings.ReplaceAll(s, "$", "$$")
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

// The usage metrics the collector keeps, as kubeletstats names them, and how often it reads
// them. CPU is in cores; memory is the working set, in bytes, which is what the kernel
// counts against the memory limit. Network is the bytes a pod's containers received and
// sent, which they share an interface for, so it is only known per pod.
const (
	ContainerCPU          = "container.cpu.usage"
	ContainerMemory       = "container.memory.working_set"
	PodNetwork            = "k8s.pod.network.io"
	containerUsageSeconds = 60
)

// maskingStatements are the masking's OTTL statements, escaped for the collector's
// configuration.
func maskingStatements(masking []string) []string {
	out := make([]string, len(masking))
	for i, s := range masking {
		out[i] = configText(s)
	}
	return out
}

// collectorConfig is the OpenTelemetry Collector's configuration: it receives from OBI,
// tails the container log files, and writes everything to the cluster's ClickHouse.
// masking runs on every log line after aduana has read its level and trace, so the
// secrets it hides reach neither ClickHouse nor any destination.
func collectorConfig(t Telemetry, masking []string) obj {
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

		// How much CPU and memory each app container uses and the traffic of its pod, read
		// from the node's kubelet, which needs get on nodes/stats.
		receivers["kubeletstats"] = obj{
			"auth_type":            "serviceAccount",
			"endpoint":             "https://${env:K8S_NODE_IP}:10250",
			"insecure_skip_verify": true, // Kubelets usually serve a self-signed certificate
			"collection_interval":  strconv.Itoa(containerUsageSeconds) + "s",
			"metric_groups":        []string{"container", "pod"},
		}
		processors["filter/containers"] = obj{
			"error_mode": "ignore",
			"metrics": obj{"metric": []string{
				`metric.name != "` + ContainerCPU + `" and metric.name != "` + ContainerMemory + `" and metric.name != "` + PodNetwork + `"`,
				// Every app container is named "app"; anything else isn't an app's. A pod's
				// traffic has no container.
				`resource.attributes["aduana.app_id"] == nil or (metric.name != "` + PodNetwork + `" and resource.attributes["k8s.container.name"] != "app")`,
			}},
		}
		processors["transform/containers"] = obj{
			"error_mode":        "ignore",
			"metric_statements": []obj{{"context": "resource", "statements": []string{`set(attributes["service.name"], attributes["aduana.app_id"])`}}},
		}
		pipelines["metrics/containers"] = obj{
			"receivers": []string{"kubeletstats"},
			// The kubelet's traffic counters run from the pod's start. CPU and memory are gauges,
			// which cumulative_to_delta leaves alone.
			"processors": []string{"memory_limiter", "k8s_attributes", "filter/containers", "transform/containers", "cumulative_to_delta", "batch"},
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
			"log_statements": []obj{{"context": "log", "statements": append(logStatements(), maskingStatements(masking)...)}},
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
	addDestinations(t, receivers, processors, exporterConfigs, pipelines)
	return obj{
		"receivers":  receivers,
		"processors": processors,
		"exporters":  exporterConfigs,
		"service": obj{
			"pipelines": pipelines,
			// The collector's own lines are JSON, like those of every other aduana component.
			"telemetry": obj{"metrics": obj{"level": "none"}, "logs": obj{"encoding": "json"}},
		},
	}
}

// DestinationHeaderEnv is the collector's environment variable holding the value of a
// destination's header, the nth it lists.
func DestinationHeaderEnv(id string, n int) string {
	return "ADUANA_DEST_" + strings.ToUpper(id) + "_" + strconv.Itoa(n)
}

// destinationSecretKey is the entry of TelemetrySecret holding that value.
func destinationSecretKey(id string, n int) string {
	return "dest-" + id + "-" + strconv.Itoa(n)
}

// DestinationSealedName is the name, after TelemetryKeyPrefix, of the sealed value of a
// destination's header. ParseDestinationSealedName reads it back.
func DestinationSealedName(id, header string) string {
	return "dest:" + id + ":" + header
}

func ParseDestinationSealedName(name string) (id, header string, ok bool) {
	rest, ok := strings.CutPrefix(name, "dest:")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, ":")
}

// destinationExporter sends to one destination over OTLP. Each exporter has its own
// queue, so a destination that is down or slow loses its own data and never holds up
// ClickHouse, which aduana reads.
func destinationExporter(d TelemetryDestination) (string, obj) {
	headers := obj{}
	for i, h := range d.Headers {
		headers[h] = "${env:" + DestinationHeaderEnv(d.ID, i) + "}"
	}
	c := obj{
		"headers":          headers,
		"compression":      "gzip",
		"timeout":          "15s",
		"sending_queue":    obj{"queue_size": 200},
		"retry_on_failure": obj{"max_elapsed_time": "300s"},
	}
	if d.Protocol == DestinationGRPC {
		// gRPC takes host:port, and says itself whether to use TLS.
		u, _ := url.Parse(d.Endpoint)
		host := u.Host
		if u.Port() == "" {
			if u.Scheme == "https" {
				host += ":443"
			} else {
				host += ":80"
			}
		}
		c["endpoint"] = host
		c["tls"] = obj{"insecure": u.Scheme == "http"}
		return "otlp_grpc/" + d.ID, c
	}
	c["endpoint"] = d.Endpoint
	return "otlp_http/" + d.ID, c
}

// addDestinations adds, for each destination, an exporter and pipelines of its own that
// read from the receivers ClickHouse's pipelines already use: the collector hands every
// pipeline its own copy. ClickHouse's pipelines are left as they are.
func addDestinations(t Telemetry, receivers, processors, exporters, pipelines obj) {
	if len(t.Destinations) == 0 {
		return
	}
	// Outside aduana an app's ID means nothing, so destinations get names: the app's, its
	// project's and its environment's, from its pod's labels. The ID stays as aduana.app_id.
	processors["k8s_attributes/names"] = obj{
		"auth_type": "serviceAccount",
		"filter":    obj{"node_from_env_var": "K8S_NODE_NAME"},
		"extract": obj{
			"metadata": []string{"k8s.pod.name", "k8s.namespace.name"},
			"labels": []obj{
				{"tag_name": "aduana.app_id", "key": labelAppID, "from": "pod"},
				{"tag_name": "aduana.app", "key": labelApp, "from": "pod"},
				{"tag_name": "aduana.project", "key": labelProject, "from": "pod"},
				{"tag_name": "aduana.environment", "key": labelEnv, "from": "pod"},
			},
		},
		"pod_association": []obj{
			{"sources": []obj{{"from": "resource_attribute", "name": "k8s.pod.uid"}}},
			{"sources": []obj{{"from": "resource_attribute", "name": "k8s.pod.name"}, {"from": "resource_attribute", "name": "k8s.namespace.name"}}},
		},
	}
	names := []obj{{"context": "resource", "statements": []string{
		`set(attributes["service.name"], attributes["aduana.app"]) where attributes["aduana.app"] != nil`,
		`set(attributes["service.namespace"], attributes["aduana.project"]) where attributes["aduana.project"] != nil`,
		`set(attributes["deployment.environment.name"], attributes["aduana.environment"]) where attributes["aduana.environment"] != nil`,
		`delete_key(attributes, "aduana.app")`,
		`delete_key(attributes, "aduana.project")`,
		`delete_key(attributes, "aduana.environment")`,
	}}}
	processors["transform/names"] = obj{"error_mode": "ignore", "trace_statements": names, "log_statements": names, "metric_statements": names}

	for _, d := range t.Destinations {
		exporter, config := destinationExporter(d)
		exporters[exporter] = config
		to := []string{exporter}
		if d.Traces && t.Traces.On {
			pipelines["traces/"+d.ID] = obj{"receivers": []string{"otlp"}, "processors": []string{"memory_limiter", "k8s_attributes/names", "transform/names", "batch"}, "exporters": to}
		}
		if d.Logs != nil && t.Logs.On {
			// The same lines ClickHouse reads, less the cluster's exclusions, from this
			// destination's own lowest level.
			chain := []string{"memory_limiter", "k8s_attributes/names", "filter/lines", "transform/lines"}
			if _, ok := processors["filter/exclude"]; ok {
				chain = append(chain, "filter/exclude")
			}
			if under := belowLevel(d.Logs.MinLevel); d.Logs.MinLevel != "" && under != "" {
				processors["filter/level-"+d.ID] = obj{"error_mode": "ignore", "logs": obj{"log_record": []string{under}}}
				chain = append(chain, "filter/level-"+d.ID)
			}
			pipelines["logs/"+d.ID] = obj{"receivers": []string{"file_log"}, "processors": append(chain, "transform/names", "batch"), "exporters": to}
		}
		if d.Metrics != nil && t.Metrics.On {
			// Every metric, not only the ones aduana keeps, less what the drop rules match.
			tail := []string{"transform/names"}
			if len(d.Metrics.Drop) > 0 {
				var match []string
				for _, p := range d.Metrics.Drop {
					match = append(match, `IsMatch(metric.name, `+ottlString(p)+`)`)
				}
				processors["filter/drop-"+d.ID] = obj{"error_mode": "ignore", "metrics": obj{"metric": match}}
				tail = append(tail, "filter/drop-"+d.ID)
			}
			if d.Metrics.Delta {
				tail = append(tail, "cumulative_to_delta")
				processors["cumulative_to_delta"] = obj{}
			}
			tail = append(tail, "batch")
			pipelines["metrics/"+d.ID] = obj{"receivers": []string{"otlp"}, "processors": append([]string{"memory_limiter", "k8s_attributes/names"}, tail...), "exporters": to}

			// Every usage figure of app containers, and nothing of other containers.
			processors["filter/app-containers"] = obj{
				"error_mode": "ignore",
				"metrics":    obj{"metric": []string{`resource.attributes["aduana.app_id"] == nil or resource.attributes["k8s.container.name"] != "app"`}},
			}
			pipelines["metrics/"+d.ID+"-containers"] = obj{"receivers": []string{"kubeletstats"}, "processors": append([]string{"memory_limiter", "k8s_attributes/names", "filter/app-containers"}, tail...), "exporters": to}
		}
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
	collectorEnv := []obj{
		{"name": "K8S_NODE_NAME", "valueFrom": obj{"fieldRef": obj{"fieldPath": "spec.nodeName"}}},
		{"name": "K8S_NODE_IP", "valueFrom": obj{"fieldRef": obj{"fieldPath": "status.hostIP"}}},
		{"name": "ADUANA_STORE_PASSWORD", "valueFrom": obj{"secretKeyRef": obj{"name": TelemetrySecret, "key": TelemetryStoreWritePassword}}},
	}
	for _, d := range s.Destinations {
		for i, h := range d.Headers {
			key := destinationSecretKey(d.ID, i)
			entries[key] = TelemetryKeyPrefix + DestinationSealedName(d.ID, h)
			collectorEnv = append(collectorEnv, obj{"name": DestinationHeaderEnv(d.ID, i), "valueFrom": obj{"secretKeyRef": obj{"name": TelemetrySecret, "key": key}}})
		}
	}
	b.payload.SecretRefs = append(b.payload.SecretRefs, &agentv1.SecretRef{Namespace: TelemetryNamespace, Name: TelemetrySecret, Labels: labels, Entries: entries})

	// JSON is YAML, so both programs read these as they are.
	obi, err := json.MarshalIndent(obiConfig(s), "", "  ")
	if err != nil {
		b.fail(err)
		return
	}
	collector, err := json.MarshalIndent(collectorConfig(s, t.LogMasking), "", "  ")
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
		"env":  collectorEnv,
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
	out := "off"
	if t.Enabled {
		out = fmt.Sprintf("store %s/%s, traces %v %d%% kept %dd, logs %v from %q excluding %d kept %dd, metrics %v kept %dd",
			t.Store.Address, t.Store.Database, t.Traces.On, t.Traces.Percent, t.Traces.RetentionDays,
			t.Logs.On, t.Logs.MinLevel, len(t.Logs.Exclude), t.Logs.RetentionDays, t.Metrics.On, t.Metrics.RetentionDays)
	}
	for i, d := range t.Destinations {
		if i == 0 {
			out += ", also to"
		} else {
			out += ";"
		}
		var signals []string
		if d.Traces {
			signals = append(signals, "traces")
		}
		if d.Logs != nil {
			signals = append(signals, fmt.Sprintf("logs from %q", d.Logs.MinLevel))
		}
		if d.Metrics != nil {
			signals = append(signals, fmt.Sprintf("metrics dropping %d", len(d.Metrics.Drop)))
		}
		out += fmt.Sprintf(" %s (%s %s: %s)", d.Name, d.Protocol, d.Endpoint, strings.Join(signals, ", "))
	}
	return out
}
