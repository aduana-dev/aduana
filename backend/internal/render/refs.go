package render

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// refPattern matches a reference to another app's variable or secret: ${{ app.NAME }}.
var refPattern = regexp.MustCompile(`\$\{\{\s*([a-z]([a-z0-9-]*[a-z0-9])?)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// ownPattern matches the short form of a reference to the app's own system variable:
// ${{ E_APP_NAMESPACE }}.
var ownPattern = regexp.MustCompile(`\$\{\{\s*(` + SystemPrefix + `[A-Z0-9_]+)\s*\}\}`)

// Qualify writes references to the app's own system variables in full, ${{ app.E_NAME }},
// so they resolve like any other. Other text is left alone.
func Qualify(value, app string) string {
	return ownPattern.ReplaceAllStringFunc(value, func(m string) string {
		name := ownPattern.FindStringSubmatch(m)[1]
		if !IsSystemVariable(name) {
			return m
		}
		return "${{ " + app + "." + name + " }}"
	})
}

// Ref is one ${{ app.NAME }} inside a variable's value.
type Ref struct {
	App  string
	Name string
}

// Refs lists the references in a value, in order of appearance.
func Refs(value string) []Ref {
	var out []Ref
	for _, m := range refPattern.FindAllStringSubmatch(value, -1) {
		out = append(out, Ref{App: m[1], Name: m[3]})
	}
	return out
}

// HasRefs reports whether a value references another app.
func HasRefs(value string) bool { return refPattern.MatchString(value) }

// RefError is a reference that can't be resolved. It's something people fix, not a fault.
type RefError struct{ Message string }

func (e *RefError) Error() string { return e.Message }

func refErr(format string, args ...any) error {
	return &RefError{Message: fmt.Sprintf(format, args...)}
}

// lookup knows what every deployed app in an Environment offers to reference.
type lookup struct {
	env  Environment
	apps map[string]App
}

// source says where a referenced value lives, and what identifies its current content.
type source struct {
	object  string // ConfigMap or Secret name, which is the app's name
	secret  bool
	version string // Changes when the referenced value changes
	// literal is set for a system variable: its value is known here and isn't secret, so
	// it is written into the container instead of read from an object.
	literal bool
	value   string
}

func (l lookup) resolve(from string, r Ref) (source, error) {
	target, ok := l.apps[r.App]
	if !ok {
		return source{}, refErr("%s references %s.%s, but there's no deployed app called %s in this environment", from, r.App, r.Name, r.App)
	}
	for _, s := range target.Secrets {
		if s.Name == r.Name {
			return source{object: target.Name, secret: true, version: s.SealedKey()}, nil
		}
	}
	vars := target.variables()
	if v, ok := vars[r.Name]; ok {
		if HasRefs(v) {
			return source{}, refErr("%s references %s.%s, which itself references another app. Reference the original instead", from, r.App, r.Name)
		}
		return source{object: target.Name, version: v}, nil
	}
	if v, ok := systemValue(l.env, target, r.Name); ok {
		return source{literal: true, value: v, version: v}, nil
	}
	return source{}, refErr("%s references %s.%s, but %s has no variable or secret called %s", from, r.App, r.Name, r.App, r.Name)
}

func keyRef(src source, key string) obj {
	kind := "configMapKeyRef"
	if src.secret {
		kind = "secretKeyRef"
	}
	return obj{kind: obj{"name": src.object, "key": key}}
}

// referenceEnv turns variables that reference other apps into container env entries.
// The values are resolved in the cluster: a whole-value reference reads the other app's
// ConfigMap or Secret directly, and a value with text around references reads each one
// into a helper variable and combines them with Kubernetes $(VAR) expansion. Secret
// values never pass through aduana. It also returns a digest input that changes whenever a
// referenced value changes, so the Deployment rolls.
func referenceEnv(a App, l lookup, vars map[string]string) ([]obj, string, error) {
	names := make([]string, 0, len(vars))
	for k, v := range vars {
		if HasRefs(v) {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	var helpers, env []obj
	var digest strings.Builder
	helperFor := map[Ref]string{}
	for _, name := range names {
		value := vars[name]
		matches := refPattern.FindAllStringSubmatchIndex(value, -1)
		// A value that is exactly one reference reads it directly.
		if len(matches) == 1 && matches[0][0] == 0 && matches[0][1] == len(value) {
			r := Refs(value)[0]
			src, err := l.resolve(a.Name+"."+name, r)
			if err != nil {
				return nil, "", err
			}
			if src.literal {
				env = append(env, obj{"name": name, "value": escapeExpansion(src.value)})
			} else {
				env = append(env, obj{"name": name, "valueFrom": keyRef(src, r.Name)})
			}
			fmt.Fprintf(&digest, "%s<-%s.%s@%s\x00", name, r.App, r.Name, src.version)
			continue
		}
		var out strings.Builder
		last := 0
		for _, m := range matches {
			// $( in literal text would be expanded by Kubernetes, so it is escaped.
			out.WriteString(strings.ReplaceAll(value[last:m[0]], "$(", "$$("))
			r := Ref{App: value[m[2]:m[3]], Name: value[m[6]:m[7]]}
			if IsSystemVariable(r.Name) {
				if src, err := l.resolve(a.Name+"."+name, r); err == nil && src.literal {
					// A system variable's value is written in place; it needs no helper.
					out.WriteString(escapeExpansion(src.value))
					last = m[1]
					continue
				}
			}
			helper, ok := helperFor[r]
			if !ok {
				src, err := l.resolve(a.Name+"."+name, r)
				if err != nil {
					return nil, "", err
				}
				helper = "ADUANA_REF_" + strconv.Itoa(len(helperFor)+1)
				helperFor[r] = helper
				helpers = append(helpers, obj{"name": helper, "valueFrom": keyRef(src, r.Name)})
				fmt.Fprintf(&digest, "%s<-%s.%s@%s\x00", helper, r.App, r.Name, src.version)
			}
			out.WriteString("$(" + helper + ")")
			last = m[1]
		}
		out.WriteString(strings.ReplaceAll(value[last:], "$(", "$$("))
		env = append(env, obj{"name": name, "value": out.String()})
		fmt.Fprintf(&digest, "%s=%s\x00", name, out.String())
	}
	// Helpers come first: Kubernetes only expands variables defined earlier in the list.
	return append(helpers, env...), digest.String(), nil
}
