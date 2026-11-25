package tmpl

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	"aduana/backend/internal/render"
)

// Rename gives services new names, keyed by service key, and rewrites what names them:
// references in other services' variables, and network rules. Names left out stay.
func Rename(d Doc, names map[string]string) Doc {
	old := map[string]string{} // Old name to new
	for _, s := range d.Services {
		if n, ok := names[s.Key]; ok && n != "" && n != s.Name {
			old[s.Name] = n
		}
	}
	if len(old) == 0 {
		return d
	}
	out := Doc{Services: make([]Service, len(d.Services))}
	for i, s := range d.Services {
		if n, ok := old[s.Name]; ok {
			s.Name = n
		}
		vars := make([]Variable, len(s.Variables))
		for j, v := range s.Variables {
			v.Value = renameRefs(v.Value, old)
			vars[j] = v
		}
		s.Variables = vars
		s.Spec.Network.Ingress = renamePeers(s.Spec.Network.Ingress, old)
		s.Spec.Network.Egress = renamePeers(s.Spec.Network.Egress, old)
		out.Services[i] = s
	}
	return out
}

var refName = regexp.MustCompile(`(\$\{\{\s*)([a-z]([a-z0-9-]*[a-z0-9])?)(\.[A-Za-z_][A-Za-z0-9_]*\s*\}\})`)

func renameRefs(value string, old map[string]string) string {
	return refName.ReplaceAllStringFunc(value, func(m string) string {
		p := refName.FindStringSubmatch(m)
		if n, ok := old[p[2]]; ok {
			return p[1] + n + p[4]
		}
		return m
	})
}

func renamePeers(rules []render.PolicyRule, old map[string]string) []render.PolicyRule {
	out := make([]render.PolicyRule, len(rules))
	for i, r := range rules {
		peers := make([]render.Peer, len(r.Peers))
		for j, p := range r.Peers {
			if n, ok := old[p.App]; ok && p.Kind == render.PeerApp {
				p.App = n
			}
			peers[j] = p
		}
		out[i] = render.PolicyRule{Peers: peers}
	}
	return out
}

// Inputs is what people fill in for one service when they deploy.
type Inputs struct {
	Name      string            `json:"name"`
	Tag       string            `json:"tag"`
	Branch    string            `json:"branch"`
	Variables map[string]string `json:"variables"`
}

// Resolved is one service ready to become an app.
type Resolved struct {
	Variables map[string]string // Plain variables
	Secrets   map[string]string // Secret values, generated or typed
	Image     string            // With the chosen tag; empty for a repo service
	Branch    string            // For a repo service
}

// Missing is a required input left empty.
type Missing struct {
	Service string `json:"service"` // The service's key
	Name    string `json:"name"`    // A variable's name, or "tag" or "branch"
}

// Resolve works out a service's values from the template and what people typed. Typed
// values win over the template's. Generated secrets are made fresh.
func Resolve(s Service, in Inputs) (Resolved, []Missing) {
	r := Resolved{Variables: map[string]string{}, Secrets: map[string]string{}}
	var missing []Missing
	switch s.Source {
	case SourceImage:
		r.Image = s.Image
		if s.TagInput {
			tag := strings.TrimSpace(in.Tag)
			if tag == "" {
				tag = imageTag(s.Image)
			}
			if tag == "" {
				missing = append(missing, Missing{s.Key, "tag"})
			} else {
				r.Image = WithTag(s.Image, tag)
			}
		}
	case SourceRepo:
		r.Branch = s.Repo.Branch
		if b := strings.TrimSpace(in.Branch); b != "" {
			r.Branch = b
		}
		if r.Branch == "" {
			missing = append(missing, Missing{s.Key, "branch"})
		}
	}
	for _, v := range s.Variables {
		value := v.Value
		if typed, ok := in.Variables[v.Name]; ok && typed != "" {
			value = typed
		}
		if strings.TrimSpace(value) == "" {
			if !v.Optional {
				missing = append(missing, Missing{s.Key, v.Name})
			}
			continue
		}
		value = generate(value)
		if v.Secret {
			r.Secrets[v.Name] = value
		} else {
			r.Variables[v.Name] = value
		}
	}
	return r, missing
}

// Generate replaces each ${{ secret(...) }} in a value with a new random value, as an
// app's variable does when it's saved. It refuses lengths outside 1 to MaxSecretLen.
func Generate(value string) (string, error) {
	for _, g := range Generators(value) {
		if g.Length < 1 || g.Length > MaxSecretLen {
			return "", fmt.Errorf("a generated secret is 1 to %d characters long", MaxSecretLen)
		}
	}
	return generate(value), nil
}

// generate replaces each ${{ secret(...) }} with a new random value.
func generate(value string) string {
	return secretPattern.ReplaceAllStringFunc(value, func(m string) string {
		g := Generators(m)[0]
		return randomString(g.Length, g.Charset)
	})
}

func randomString(n int, charset string) string {
	chars := []rune(charset)
	var b strings.Builder
	limit := big.NewInt(int64(len(chars)))
	for range n {
		i, err := rand.Int(rand.Reader, limit)
		if err != nil {
			panic(fmt.Sprintf("reading random bytes: %v", err))
		}
		b.WriteRune(chars[i.Int64()])
	}
	return b.String()
}

// imageTag is an image's tag, or empty when it has none or is pinned by digest.
func imageTag(image string) string {
	if strings.Contains(image, "@") {
		return ""
	}
	last := image[strings.LastIndex(image, "/")+1:]
	if i := strings.LastIndex(last, ":"); i >= 0 {
		return last[i+1:]
	}
	return ""
}

// WithTag is image with its tag replaced: rabbitmq:4 with 4.1 is rabbitmq:4.1.
func WithTag(image, tag string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	slash := strings.LastIndex(image, "/")
	if i := strings.LastIndex(image, ":"); i > slash {
		image = image[:i]
	}
	return image + ":" + tag
}

// DefaultTag is the tag people start from when the template asks for one.
func DefaultTag(image string) string { return imageTag(image) }
