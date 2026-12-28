// Package render turns what developers describe into native Kubernetes manifests. It is
// the only place in the platform that knows what those manifests look like.
package render

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Instances is how many copies of an app run. With Autoscale on, an autoscaler keeps
// between Min and Max running, following CPU use. Off, Min copies run and Max equals Min.
type Instances struct {
	Min       int32 `json:"min"`
	Max       int32 `json:"max"`
	Autoscale bool  `json:"autoscale"`
	// TargetCPU and TargetMemory are the average use, in percent of what each instance
	// has, above which instances are added. Zero leaves that resource out; with Autoscale
	// at least one is set.
	TargetCPU    int32 `json:"targetCpu,omitempty"`
	TargetMemory int32 `json:"targetMemory,omitempty"`
	// ScaleDownDelaySeconds is how long use must stay low before instances are removed,
	// so a brief dip doesn't remove capacity that is needed again a moment later.
	ScaleDownDelaySeconds int32 `json:"scaleDownDelaySeconds,omitempty"`
}

// Autoscaling defaults and bounds.
const (
	DefaultTargetCPU      = 75
	DefaultScaleDownDelay = 300
	MaxInstances          = 50
)

// Summary is how the change list shows instances.
func (i Instances) Summary() string {
	if !i.Autoscale {
		return fmt.Sprintf("%d (fixed)", i.Min)
	}
	var at []string
	if i.TargetCPU > 0 {
		at = append(at, fmt.Sprintf("%d%% CPU", i.TargetCPU))
	}
	if i.TargetMemory > 0 {
		at = append(at, fmt.Sprintf("%d%% memory", i.TargetMemory))
	}
	return fmt.Sprintf("%d to %d, at %s, %s wait", i.Min, i.Max, strings.Join(at, " or "), waitLabel(i.ScaleDownDelaySeconds))
}

func waitLabel(seconds int32) string {
	if seconds%60 == 0 && seconds > 0 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%ds", seconds)
}

// AppSpec is what the canvas edits and what each revision stores.
type AppSpec struct {
	Image string `json:"image"`
	// Port is the main application port. Zero turns networking off: the app gets no Service, no
	// ports, and no routes, which suits workers that only make outbound connections.
	Port int32 `json:"port"`
	// Ports are extra ports beside Port, the main application port.
	Ports     []AppPort         `json:"ports,omitempty"`
	Instances Instances         `json:"instances"`
	Resources Resources         `json:"resources"`
	Variables map[string]string `json:"variables"`
	// Routes are the public host and path pairs that reach this app.
	Routes []Route `json:"routes"`
	// Health is the readiness check. It is never used as a liveness or startup probe.
	Health HealthSpec `json:"health"`
	// Command replaces the image's entrypoint and arguments when set, in exec form.
	Command []string `json:"command,omitempty"`
	// ImageBuilder is how aduana built Image, when that changes how it starts:
	// BuilderBuildpacks, or empty. Builds set it, and it follows the image into rollbacks.
	ImageBuilder string `json:"imageBuilder,omitempty"`
	// Security is the workload security the app runs with. Deploys fill it in from the
	// defaults and AppSecurity; what a revision stores is ignored.
	Security SecuritySpec `json:"security"`
	// AppSecurity is what the app overrides of the default workload security.
	AppSecurity AppSecurity `json:"appSecurity"`
	// Network is the network policy settings, changed through their own endpoint.
	Network NetworkSpec `json:"network"`
	// Deploy is how a new revision replaces the running one.
	Deploy DeploySpec `json:"deploy"`
	// Volume is the app's persistent storage, if it has any.
	Volume *Volume `json:"volume,omitempty"`
	// ConfigFiles are text files mounted read-only into every instance.
	ConfigFiles []ConfigFile `json:"configFiles,omitempty"`
	// Delivery decides which versions reach the app. Changed through its own endpoints.
	Delivery *Delivery `json:"delivery,omitempty"`
}

// Resources is what each instance gets. CPU is a request with no limit; memory is both
// the request and the limit. Both are one of the steps in CPUSteps and MemorySteps.
type Resources struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}

// Millicores is the CPU each instance requests, or 0 when it isn't one of CPUSteps' forms:
// millicores ("250m") or whole cores ("2").
func (r Resources) Millicores() int64 {
	if v, ok := strings.CutSuffix(r.CPU, "m"); ok {
		n, _ := strconv.ParseInt(v, 10, 64)
		return n
	}
	n, _ := strconv.ParseInt(r.CPU, 10, 64)
	return n * 1000
}

// MemoryBytes is each instance's memory limit, or 0 when it isn't in Mi or Gi.
func (r Resources) MemoryBytes() int64 {
	for suffix, unit := range map[string]int64{"Mi": 1 << 20, "Gi": 1 << 30} {
		if v, ok := strings.CutSuffix(r.Memory, suffix); ok {
			n, _ := strconv.ParseInt(v, 10, 64)
			return n * unit
		}
	}
	return 0
}

// Summary is how the change list shows resources.
func (r Resources) Summary() string { return r.CPU + " CPU, " + r.Memory + " memory" }

// Route sends requests for a host, under a path, to the app. Path is a prefix that
// matches whole path segments: /api matches /api and /api/users, not /apis.
type Route struct {
	Host string `json:"host"`
	Path string `json:"path"`
	// StripPrefix removes Path before the request reaches the app, so /api/users
	// arrives as /users. The original prefix is sent in X-Forwarded-Prefix.
	StripPrefix bool `json:"stripPrefix,omitempty"`
	// Port is the name of the extra TCP port that serves the route. Empty is the application port.
	Port string `json:"port,omitempty"`
}

// Key identifies the host and path a route claims.
func (r Route) Key() string { return r.Host + r.Path }

// URL is how people read a route.
func (r Route) URL() string {
	if r.Path == "/" {
		return r.Host
	}
	return r.Host + r.Path
}

// UnmarshalJSON also reads revisions saved before routes existed, when an app had a
// list of hosts that each served the whole app.
func (s *AppSpec) UnmarshalJSON(data []byte) error {
	type plain AppSpec
	var v struct {
		plain
		PublicURLs []string `json:"publicUrls"`
		// HealthCheck is the path of the http check revisions had before health had types.
		HealthCheck string `json:"healthCheck"`
		// Size is the named size revisions had before CPU and memory were chosen apart.
		Size string `json:"size"`
		// Port shadows the embedded one to tell a missing port, which is 8080 as it always
		// was, from an explicit 0, which turns networking off.
		Port *int32 `json:"port"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*s = AppSpec(v.plain)
	s.Port = DefaultPort
	if v.Port != nil {
		s.Port = *v.Port
	}
	for _, h := range v.PublicURLs {
		s.Routes = append(s.Routes, Route{Host: h, Path: "/"})
	}
	if v.HealthCheck != "" && s.Health.Type == "" {
		// Keep what they had: no initial delay and a 5 second interval.
		none := int32(0)
		s.Health = HealthSpec{Type: HealthHTTP, Path: v.HealthCheck, InitialDelaySeconds: &none, PeriodSeconds: 5, FailureThreshold: 3}
	}
	if r, ok := legacySizes[v.Size]; ok && s.Resources == (Resources{}) {
		s.Resources = r
	}
	// Before autoscaling had a switch, a maximum above the minimum turned it on.
	var probe struct {
		Instances struct {
			Autoscale *bool `json:"autoscale"`
		} `json:"instances"`
	}
	if err := json.Unmarshal(data, &probe); err == nil && probe.Instances.Autoscale == nil {
		s.Instances.Autoscale = s.Instances.Max > s.Instances.Min
	}
	return nil
}

var (
	pathPattern  = regexp.MustCompile(`^(/[A-Za-z0-9._~!$&'()*+,;=:@%-]+)*/?$`)
	namePattern  = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)
	imagePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`)
	varPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	labelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	hostPattern  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

// ValidName checks an app or environment name, which become Kubernetes object names.
func ValidName(name string, maxLen int) error {
	if len(name) > maxLen || !namePattern.MatchString(name) {
		return fmt.Errorf("use lowercase letters, numbers, and dashes, starting with a letter, up to %d characters", maxLen)
	}
	return nil
}

// ValidDomain checks a base domain.
func ValidDomain(domain string) error {
	if len(domain) > 200 || !hostPattern.MatchString(domain) {
		return errors.New("enter a domain such as apps.example.com")
	}
	return nil
}

// ValidSecretName checks a secret's name, which becomes an environment variable.
func ValidSecretName(name string) error {
	if len(name) > 128 || !varPattern.MatchString(name) {
		return errors.New("use letters, numbers, and underscores, not starting with a number")
	}
	return reservedName(name)
}

// Apps get a CPU request and no CPU limit, so they can use idle CPU without throttling.
// Memory is guaranteed: the request equals the limit, so nodes are never overcommitted on it.
// The steps are canonical Kubernetes quantities, so what is applied reads back the same.
var (
	CPUSteps    = []string{"50m", "100m", "250m", "500m", "1", "1500m", "2", "2500m", "3", "4"}
	MemorySteps = []string{"64Mi", "128Mi", "256Mi", "512Mi", "1Gi", "1536Mi", "2Gi", "2560Mi", "3Gi", "4Gi", "6Gi", "8Gi"}
	// DefaultResources is what a new app gets.
	DefaultResources = Resources{CPU: "100m", Memory: "256Mi"}
)

// legacySizes are the named sizes older revisions stored.
var legacySizes = map[string]Resources{
	"small":  {"100m", "256Mi"},
	"medium": {"250m", "512Mi"},
	"large":  {"500m", "1Gi"},
}

// DefaultPort is the main port of a spec that doesn't name one.
const DefaultPort = 8080

// Networking reports whether the app accepts connections: it has a Service and can have
// ports and routes.
func (s AppSpec) Networking() bool { return s.Port != 0 }

// Normalize fills in defaults so that every stored spec is complete.
func (s *AppSpec) Normalize() {
	s.Image = strings.TrimSpace(s.Image)
	if s.Instances.Min == 0 {
		s.Instances.Min = 1
	}
	if s.Instances.Max == 0 || !s.Instances.Autoscale {
		s.Instances.Max = s.Instances.Min
	}
	if s.Instances.Autoscale {
		if s.Instances.TargetCPU == 0 && s.Instances.TargetMemory == 0 {
			s.Instances.TargetCPU = DefaultTargetCPU
		}
		if s.Instances.ScaleDownDelaySeconds == 0 {
			s.Instances.ScaleDownDelaySeconds = DefaultScaleDownDelay
		}
	} else {
		s.Instances.TargetCPU, s.Instances.TargetMemory, s.Instances.ScaleDownDelaySeconds = 0, 0, 0
	}
	if s.Resources.CPU == "" {
		s.Resources.CPU = DefaultResources.CPU
	}
	if s.Resources.Memory == "" {
		s.Resources.Memory = DefaultResources.Memory
	}
	if s.Variables == nil {
		s.Variables = map[string]string{}
	}
	if s.Routes == nil {
		s.Routes = []Route{}
	}
	for i := range s.Routes {
		s.Routes[i].Host = strings.ToLower(strings.TrimSpace(s.Routes[i].Host))
		s.Routes[i].Path = NormalizePath(s.Routes[i].Path)
		if s.Routes[i].Path == "/" {
			s.Routes[i].StripPrefix = false // Nothing to strip
		}
		if p := strings.ToLower(strings.TrimSpace(s.Routes[i].Port)); p == "http" {
			s.Routes[i].Port = ""
		} else {
			s.Routes[i].Port = p
		}
	}
	s.Ports = normalizePorts(s.Ports)
	s.Health.normalize()
	s.Security.normalize()
	s.Network.normalize()
	s.Deploy.normalize()
	if s.Volume != nil {
		s.Volume.normalize()
	}
	s.ConfigFiles = normalizeConfigFiles(s.ConfigFiles)
}

// Validate checks a normalized spec. domains are the base domains of the app's cluster.
func (s *AppSpec) Validate(domains []string) error {
	if s.Image == "" || len(s.Image) > 512 || !imagePattern.MatchString(s.Image) {
		return errors.New("enter an image such as ghcr.io/acme/checkout:1.4.2")
	}
	if len(s.Command) > 64 {
		return errors.New("the start command can have at most 64 parts")
	}
	size := 0
	for _, part := range s.Command {
		size += len(part)
	}
	if size > 4096 {
		return errors.New("the start command must be at most 4096 characters")
	}
	if len(s.Command) > 0 && strings.TrimSpace(s.Command[0]) == "" {
		return errors.New("the start command must begin with a program")
	}
	if !s.Networking() {
		if len(s.Ports) > 0 || len(s.Routes) > 0 {
			return errors.New("turn networking on to add ports or routes")
		}
		if (s.Health.Type == HealthHTTP || s.Health.Type == HealthTCP) && s.Health.Port == 0 {
			return errors.New("the health check needs a port: turn networking on, choose a port for the check, or use a command check")
		}
	} else if s.Port < 1 || s.Port > 65535 {
		return errors.New("the port must be between 1 and 65535")
	}
	if err := validatePorts(s.Port, s.Ports); err != nil {
		return err
	}
	if err := s.Instances.validate(); err != nil {
		return err
	}
	if err := s.Deploy.validate(s); err != nil {
		return err
	}
	if !slices.Contains(CPUSteps, s.Resources.CPU) {
		return fmt.Errorf("CPU must be one of %s", strings.Join(CPUSteps, ", "))
	}
	if !slices.Contains(MemorySteps, s.Resources.Memory) {
		return fmt.Errorf("memory must be one of %s", strings.Join(MemorySteps, ", "))
	}
	for k, v := range s.Variables {
		if !varPattern.MatchString(k) {
			return fmt.Errorf("%q isn't a valid variable name", k)
		}
		if err := reservedName(k); err != nil {
			return err
		}
		if len(v) > 32*1024 {
			return fmt.Errorf("the value of %s is too long", k)
		}
	}
	if err := s.Health.validate(); err != nil {
		return err
	}
	if len(s.Routes) > 50 {
		return errors.New("an app can have at most 50 routes")
	}
	seen := map[string]bool{}
	for _, r := range s.Routes {
		if seen[r.Key()] {
			return fmt.Errorf("%s is listed twice", r.URL())
		}
		seen[r.Key()] = true
		if !hostMatchesDomain(r.Host, domains) {
			return fmt.Errorf("%s must be one name under a base domain, such as my-app.%s", r.Host, firstOr(domains, "apps.example.com"))
		}
		if r.Port != "" && !s.hasTCPPort(r.Port) {
			return fmt.Errorf("%s points to port %q, which isn't one of the app's TCP ports", r.URL(), r.Port)
		}
		if len(r.Path) > 256 || !pathPattern.MatchString(r.Path) {
			return fmt.Errorf("%q isn't a valid path. Use something like /api", r.Path)
		}
	}
	if err := s.Security.validate(); err != nil {
		return err
	}
	if err := s.AppSecurity.validate(); err != nil {
		return err
	}
	if s.Volume != nil {
		if err := s.Volume.validate(s); err != nil {
			return err
		}
	}
	if err := validateConfigFiles(s); err != nil {
		return err
	}
	return s.Network.validate()
}

// A wildcard listener matches exactly one label under the base domain.
func hostMatchesDomain(host string, domains []string) bool {
	label, rest, ok := strings.Cut(host, ".")
	if !ok || !labelPattern.MatchString(label) {
		return false
	}
	for _, d := range domains {
		if rest == d {
			return true
		}
	}
	return false
}

func firstOr(list []string, fallback string) string {
	if len(list) > 0 {
		return list[0]
	}
	return fallback
}

// NormalizePath makes paths comparable: a leading slash, no trailing slash, no empty
// segments. An empty path is the whole host.
func NormalizePath(p string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(p), func(r rune) bool { return r == '/' })
	return "/" + strings.Join(parts, "/")
}
