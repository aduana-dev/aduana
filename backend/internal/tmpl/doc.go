// Package tmpl is what a template holds: services that become apps, their variables and
// the connections between them. It knows nothing about storage or HTTP.
package tmpl

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aduana/backend/internal/render"
)

// Service sources.
const (
	SourceImage = "image"
	SourceRepo  = "repo"
)

// Doc is a template's draft, or one of its published versions.
type Doc struct {
	Services []Service `json:"services"`
}

// Service becomes one app when the template is deployed.
type Service struct {
	// Key identifies the service inside the template. It never changes, even when the
	// service is renamed, so canvas positions and deploy inputs stay attached to it.
	Key string `json:"key"`
	// Name is the app's name, which people may change when they deploy.
	Name   string `json:"name"`
	Source string `json:"source"`
	// Image, for an image service. With TagInput, people choose the tag when they deploy
	// and the image's own tag is the default.
	Image    string `json:"image,omitempty"`
	TagInput bool   `json:"tagInput,omitempty"`
	// Repo, for a service built from a Git repository.
	Repo *Repo `json:"repo,omitempty"`
	// Spec is the app's settings. Its image, variables, routes and security are not
	// used: variables live in Variables, and routes depend on the cluster.
	Spec      render.AppSpec `json:"spec"`
	Variables []Variable     `json:"variables"`
	Position  Position       `json:"position"`
}

// Repo is where a repo service builds from. The Git server is found from the clone URL
// when the template is deployed, as for any repo app. An empty branch is asked for then.
type Repo struct {
	URL        string `json:"url"`
	Branch     string `json:"branch"`
	Dockerfile string `json:"dockerfile"`
	// Build options, checked when the template is deployed. Context "." is the repo root,
	// an empty target builds the last stage, and the GIT_* and E_* build args are added.
	Context   string            `json:"context,omitempty"`
	Target    string            `json:"target,omitempty"`
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
	// Builder is "buildpacks" to build without a Dockerfile; empty uses the Dockerfile.
	Builder    string      `json:"builder,omitempty"`
	StaticSite *StaticSite `json:"staticSite,omitempty"` // Only with buildpacks
}

// StaticSite is a site a package.json script builds and a web server serves.
type StaticSite struct {
	Script string `json:"script"`
	Output string `json:"output"`
}

// Variable is one variable of a service. A value can be text, references to other
// services' variables (${{ service.NAME }}), and generated secrets
// (${{ secret(32) }} or ${{ secret(32, "abc123") }}). An empty value that isn't
// optional is a required input.
type Variable struct {
	Name        string `json:"name"`
	Value       string `json:"value"`
	Description string `json:"description,omitempty"`
	Optional    bool   `json:"optional,omitempty"`
	// Secret makes it a secret of the deployed app, so its value is never shown again.
	Secret bool `json:"secret,omitempty"`
}

// Position is where the service sits on the template's canvas.
type Position struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Limits keep a template small enough to read and to deploy in one step.
const (
	MaxServices  = 20
	MaxVariables = 100
	MaxSecretLen = 256
)

// DefaultCharset is what generated secrets are made of when the template names none.
const DefaultCharset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// secretPattern matches a generated secret: ${{ secret(32) }} or ${{ secret(32, "abc") }}.
var secretPattern = regexp.MustCompile(`\$\{\{\s*secret\(\s*(\d+)\s*(?:,\s*"([^"]*)"\s*)?\)\s*\}\}`)

// Generator is one ${{ secret(...) }} inside a value.
type Generator struct {
	Length  int
	Charset string
}

// Generators lists the generated secrets in a value.
func Generators(value string) []Generator {
	var out []Generator
	for _, m := range secretPattern.FindAllStringSubmatch(value, -1) {
		n, _ := strconv.Atoi(m[1])
		cs := m[2]
		if cs == "" {
			cs = DefaultCharset
		}
		out = append(out, Generator{Length: n, Charset: cs})
	}
	return out
}

// Required reports whether people must fill the variable in when they deploy.
func (v Variable) Required() bool { return strings.TrimSpace(v.Value) == "" && !v.Optional }

// Normalize fills in defaults, so that every stored document is complete.
func (d *Doc) Normalize() {
	if d.Services == nil {
		d.Services = []Service{}
	}
	for i := range d.Services {
		s := &d.Services[i]
		s.Name = strings.TrimSpace(s.Name)
		s.Image = strings.TrimSpace(s.Image)
		if s.Source == "" {
			s.Source = SourceImage
		}
		if s.Source == SourceRepo {
			s.Image, s.TagInput = "", false
			if s.Repo == nil {
				s.Repo = &Repo{}
			}
			s.Repo.URL = strings.TrimSpace(s.Repo.URL)
			s.Repo.Branch = strings.TrimSpace(s.Repo.Branch)
			if s.Repo.Dockerfile = strings.TrimSpace(s.Repo.Dockerfile); s.Repo.Dockerfile == "" {
				s.Repo.Dockerfile = "Dockerfile"
			}
			s.Repo.Context = strings.TrimSpace(s.Repo.Context)
			s.Repo.Target = strings.TrimSpace(s.Repo.Target)
			if s.Repo.Builder != render.BuilderBuildpacks {
				s.Repo.Builder, s.Repo.StaticSite = "", nil
			}
		} else {
			s.Repo = nil
		}
		if s.Variables == nil {
			s.Variables = []Variable{}
		}
		for j := range s.Variables {
			s.Variables[j].Name = strings.TrimSpace(s.Variables[j].Name)
			s.Variables[j].Description = strings.TrimSpace(s.Variables[j].Description)
			if s.Name != "" {
				s.Variables[j].Value = render.Qualify(s.Variables[j].Value, s.Name)
			}
		}
		spec := &s.Spec
		spec.Image = s.imageForSpec()
		spec.Variables, spec.Routes = nil, nil
		spec.Security, spec.ImageBuilder = render.SecuritySpec{}, ""
		spec.Normalize()
		spec.Image, spec.Variables = "", nil
	}
}

// imageForSpec stands in for the image when settings are checked: a repo service has none
// until it's built.
func (s Service) imageForSpec() string {
	if s.Source == SourceRepo || s.Image == "" {
		return "template/" + s.Key + ":placeholder"
	}
	return s.Image
}

// Problem is something that keeps a template from being published, on one service, or
// on the whole template when Service is empty.
type Problem struct {
	Service string `json:"service,omitempty"` // The service's key
	Message string `json:"message"`
}

func (p Problem) Error() string { return p.Message }

// Validate lists what keeps a normalized document from being published. A draft may have
// problems; a published version has none.
func (d Doc) Validate() []Problem {
	var out []Problem
	add := func(key, format string, args ...any) { out = append(out, Problem{key, fmt.Sprintf(format, args...)}) }
	if len(d.Services) == 0 {
		add("", "add at least one service")
	}
	if len(d.Services) > MaxServices {
		add("", "a template can have at most %d services", MaxServices)
	}
	names := map[string]Service{}
	keys := map[string]bool{}
	for _, s := range d.Services {
		if s.Key == "" || keys[s.Key] {
			add("", "every service needs its own key")
		}
		keys[s.Key] = true
		if err := render.ValidName(s.Name, 40); err != nil {
			add(s.Key, "service name %q: %v", s.Name, err)
		} else if _, dup := names[s.Name]; dup {
			add(s.Key, "two services are called %s", s.Name)
		}
		names[s.Name] = s
	}
	for _, s := range d.Services {
		for _, p := range s.validate(names) {
			add(s.Key, "%s: %s", s.Name, p)
		}
	}
	return out
}

func (s Service) validate(services map[string]Service) []string {
	var out []string
	switch s.Source {
	case SourceImage:
		if s.Image == "" {
			out = append(out, "enter an image, such as rabbitmq:4-management")
		}
	case SourceRepo:
		if s.Repo == nil || s.Repo.URL == "" {
			out = append(out, "enter the repository's clone URL")
		}
	default:
		out = append(out, fmt.Sprintf("%q isn't a source", s.Source))
	}
	spec := s.Spec
	spec.Image = s.imageForSpec()
	if spec.Volume != nil && spec.Volume.Name == "" {
		spec.Volume = &render.Volume{Name: "data-aaaaaa", MountPath: spec.Volume.MountPath, SizeGi: spec.Volume.SizeGi}
	}
	if err := spec.Validate(nil); err != nil {
		out = append(out, err.Error())
	}
	out = append(out, s.validatePeers(services)...)
	if len(s.Variables) > MaxVariables {
		out = append(out, fmt.Sprintf("at most %d variables", MaxVariables))
	}
	seen := map[string]bool{}
	for _, v := range s.Variables {
		if err := render.ValidSecretName(v.Name); err != nil {
			out = append(out, fmt.Sprintf("variable %q: %v", v.Name, err))
			continue
		}
		if seen[v.Name] {
			out = append(out, fmt.Sprintf("%s is listed twice", v.Name))
		}
		seen[v.Name] = true
		if len(v.Value) > 32*1024 || len(v.Description) > 500 {
			out = append(out, fmt.Sprintf("%s is too long", v.Name))
		}
		for _, g := range Generators(v.Value) {
			if g.Length < 1 || g.Length > MaxSecretLen {
				out = append(out, fmt.Sprintf("%s: a generated secret is 1 to %d characters long", v.Name, MaxSecretLen))
			}
		}
		if v.Secret && render.HasRefs(v.Value) {
			out = append(out, fmt.Sprintf("%s: a secret can't reference another service; make it a plain variable", v.Name))
		}
		for _, r := range render.Refs(v.Value) {
			if msg := checkRef(r, s, services); msg != "" {
				out = append(out, fmt.Sprintf("%s: %s", v.Name, msg))
			}
		}
	}
	return out
}

// checkRef says what's wrong with a reference from service from, or nothing.
func checkRef(r render.Ref, from Service, services map[string]Service) string {
	target, ok := services[r.App]
	if !ok {
		return fmt.Sprintf("references %s.%s, but the template has no service called %s", r.App, r.Name, r.App)
	}
	if target.Name == from.Name && !render.IsSystemVariable(r.Name) {
		return fmt.Sprintf("references its own service; use the variable %s directly", r.Name)
	}
	for _, v := range target.Variables {
		if v.Name == r.Name {
			if render.HasRefs(v.Value) {
				return fmt.Sprintf("references %s.%s, which itself references another service. Reference the original instead", r.App, r.Name)
			}
			return ""
		}
	}
	if render.IsSystemVariable(r.Name) {
		spec := target.Spec
		for _, sv := range render.SystemVariables(render.Environment{}, render.App{Name: target.Name, Spec: spec}) {
			if sv.Name == r.Name {
				return ""
			}
		}
		return fmt.Sprintf("references %s.%s, which %s doesn't have", r.App, r.Name, r.App)
	}
	return fmt.Sprintf("references %s.%s, but %s has no variable called %s", r.App, r.Name, r.App, r.Name)
}

// validatePeers allows network rules that name other services and admin destinations;
// rules naming a particular environment can't travel with a template, and label selectors
// can't be set on apps.
func (s Service) validatePeers(services map[string]Service) []string {
	var out []string
	rules := append(append([]render.PolicyRule{}, s.Spec.Network.Ingress...), s.Spec.Network.Egress...)
	for _, rule := range rules {
		for _, p := range rule.Peers {
			switch p.Kind {
			case render.PeerApp:
				if _, ok := services[p.App]; !ok && p.App != render.AllApps {
					out = append(out, fmt.Sprintf("a network rule names %s, which isn't a service of the template", p.App))
				}
			case render.PeerDestination:
			default:
				out = append(out, fmt.Sprintf("network rules can name services or destinations, not a %s", p.Kind))
			}
		}
	}
	return out
}

// Decode reads a stored document.
func Decode(raw []byte) (Doc, error) {
	var d Doc
	if err := json.Unmarshal(raw, &d); err != nil {
		return d, err
	}
	d.Normalize()
	return d, nil
}

// ErrTooLarge is a document past the size a draft may have.
var ErrTooLarge = errors.New("the template is too large")

// MaxSize is the largest a stored document may be, in bytes.
const MaxSize = 512 * 1024

// ServiceNames lists the services' names, in order.
func (d Doc) ServiceNames() []string {
	out := make([]string, len(d.Services))
	for i, s := range d.Services {
		out[i] = s.Name
	}
	return out
}

// HasService reports whether a service has that key.
func (d Doc) HasService(key string) bool {
	return slices.ContainsFunc(d.Services, func(s Service) bool { return s.Key == key })
}

// KeepKeys gives the services of next the keys that prev has for services of the same
// name, when next has them under another key. A key is a service's identity: deploys
// find their apps by it, so a service that comes back under a new key looks like a new
// one and an upgrade would add a second app with the same name. Callers that rebuild a
// draft from scratch, such as the MCP server, derive keys from names and so can do this.
// Services whose key already exists in prev, and names that are ambiguous, are left alone.
func KeepKeys(prev, next Doc) Doc {
	used := map[string]bool{}
	for _, s := range next.Services {
		used[s.Key] = true
	}
	out := Doc{Services: slices.Clone(next.Services)}
	for i, s := range out.Services {
		if prev.HasService(s.Key) {
			continue
		}
		var match []Service
		for _, p := range prev.Services {
			if p.Name == s.Name && !used[p.Key] {
				match = append(match, p)
			}
		}
		if len(match) != 1 {
			continue
		}
		delete(used, s.Key)
		used[match[0].Key] = true
		out.Services[i].Key = match[0].Key
	}
	return out
}
