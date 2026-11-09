// Package render turns what developers describe into native Kubernetes manifests. It is
// the only place in the platform that knows what those manifests look like.
package render

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Instances is how many copies of an app run. Min and Max differ for automatic scaling.
type Instances struct {
	Min int32 `json:"min"`
	Max int32 `json:"max"`
}

// AppSpec is what the canvas edits and what each revision stores.
type AppSpec struct {
	Image     string            `json:"image"`
	Port      int32             `json:"port"`
	Instances Instances         `json:"instances"`
	Size      string            `json:"size"`
	Variables map[string]string `json:"variables"`
	// Routes are the public host and path pairs that reach this app.
	Routes      []Route `json:"routes"`
	HealthCheck string  `json:"healthCheck"`
	// Command replaces the image's entrypoint and arguments when set, in exec form.
	Command []string `json:"command,omitempty"`
}

// Route sends requests for a host, under a path, to the app. Path is a prefix that
// matches whole path segments: /api matches /api and /api/users, not /apis.
type Route struct {
	Host string `json:"host"`
	Path string `json:"path"`
	// StripPrefix removes Path before the request reaches the app, so /api/users
	// arrives as /users. The original prefix is sent in X-Forwarded-Prefix.
	StripPrefix bool `json:"stripPrefix,omitempty"`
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
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*s = AppSpec(v.plain)
	for _, h := range v.PublicURLs {
		s.Routes = append(s.Routes, Route{Host: h, Path: "/"})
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
	return nil
}

var sizes = map[string]struct{ cpu, memory, cpuLimit, memoryLimit string }{
	"small":  {"100m", "128Mi", "500m", "256Mi"},
	"medium": {"250m", "256Mi", "1", "512Mi"},
	"large":  {"500m", "512Mi", "2", "1Gi"},
}

// Normalize fills in defaults so that every stored spec is complete.
func (s *AppSpec) Normalize() {
	s.Image = strings.TrimSpace(s.Image)
	if s.Port == 0 {
		s.Port = 8080
	}
	if s.Instances.Min == 0 {
		s.Instances.Min = 1
	}
	if s.Instances.Max == 0 {
		s.Instances.Max = s.Instances.Min
	}
	if s.Size == "" {
		s.Size = "small"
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
	}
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
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("the port must be between 1 and 65535")
	}
	if s.Instances.Min < 1 || s.Instances.Max > 50 || s.Instances.Min > s.Instances.Max {
		return errors.New("instances must be between 1 and 50, with the minimum no higher than the maximum")
	}
	if _, ok := sizes[s.Size]; !ok {
		return errors.New("size must be small, medium, or large")
	}
	for k, v := range s.Variables {
		if !varPattern.MatchString(k) {
			return fmt.Errorf("%q isn't a valid variable name", k)
		}
		if len(v) > 32*1024 {
			return fmt.Errorf("the value of %s is too long", k)
		}
	}
	if s.HealthCheck != "" && !strings.HasPrefix(s.HealthCheck, "/") {
		return errors.New("the health check must be a path such as /healthz")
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
		if len(r.Path) > 256 || !pathPattern.MatchString(r.Path) {
			return fmt.Errorf("%q isn't a valid path. Use something like /api", r.Path)
		}
	}
	return nil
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
