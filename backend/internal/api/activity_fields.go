package api

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// activityField is one value an activity event recorded, shown in its details. Before is
// set when the event recorded what the value was.
type activityField struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Before string `json:"before,omitempty"`
	After  string `json:"after"`
}

// hiddenFieldKeys are change keys never shown in Activity: payloads that can hold variable
// values, internal bookkeeping, and what the revision diff shows already.
var hiddenFieldKeys = map[string]bool{
	"spec": true, "variables": true, "secrets": true, "values": true,
	"token": true, "password": true, "key": true, "privateKey": true, "secretValue": true, "webhookSecret": true,
	"unchanged": true, "error": true, "bundleRevision": true, "previous": true, "alert": true, "rule": true,
}

// sensitiveWords mark a key whose value is never shown, wherever it is nested.
var sensitiveWords = []string{"secret", "token", "password", "credential", "privatekey", "apikey"}

var fieldLabels = map[string]string{
	"host": "Domain", "pullRequest": "Pull request", "toRevision": "Rolled back to revision", "fromRevision": "From revision",
	"apps": "Apps", "app": "App", "name": "Name", "commit": "Commit", "summary": "Summary", "kind": "Kind",
	"abortedRevision": "Aborted revision", "stopped": "Stopped revision", "step": "Step",
	"restorableDays": "Restorable for (days)", "approvers": "Approvers", "url": "URL", "branch": "Branch",
}

func sensitiveKey(k string) bool {
	l := strings.ToLower(k)
	for _, w := range sensitiveWords {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

// fieldLabel turns a dotted change key into words: "settings.minReplicas" is "Settings · Min replicas".
func fieldLabel(key string) string {
	parts := strings.Split(key, ".")
	for i, p := range parts {
		if l, ok := fieldLabels[p]; ok {
			parts[i] = l
			continue
		}
		var b strings.Builder
		for j, r := range p {
			if j > 0 && unicode.IsUpper(r) {
				b.WriteByte(' ')
				r = unicode.ToLower(r)
			} else if r == '_' {
				r = ' '
			}
			b.WriteRune(r)
		}
		s := b.String()
		if s != "" {
			s = strings.ToUpper(s[:1]) + s[1:]
		}
		parts[i] = s
	}
	return strings.Join(parts, " · ")
}

// fieldText shows a JSON value as text: scalars as themselves, lists of scalars joined,
// anything else as compact JSON.
func fieldText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "yes"
		}
		return "no"
	case float64:
		return fmt.Sprintf("%g", t)
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			switch e.(type) {
			case map[string]any, []any:
				b, _ := json.Marshal(t)
				return string(b)
			}
			parts = append(parts, fieldText(e))
		}
		return strings.Join(parts, ", ")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// beforeAfter reads a {from,to}, {before,after} or {old,new} pair.
func beforeAfter(m map[string]any) (any, any, bool) {
	for _, p := range [][2]string{{"from", "to"}, {"before", "after"}, {"old", "new"}} {
		b, okB := m[p[0]]
		a, okA := m[p[1]]
		if okB && okA && len(m) == 2 {
			return b, a, true
		}
	}
	return nil, nil, false
}

// activityFields lists what an event recorded, flattening nested objects into dotted keys
// and leaving out anything that could hold a secret or a variable value.
// skip names more top-level keys to leave out, such as what a revision diff shows already.
func activityFields(changes map[string]any, skip ...string) []activityField {
	skipped := map[string]bool{}
	for _, k := range skip {
		skipped[k] = true
	}
	out := []activityField{}
	var walk func(prefix string, m map[string]any, depth int)
	walk = func(prefix string, m map[string]any, depth int) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if (depth == 0 && (hiddenFieldKeys[k] || skipped[k])) || sensitiveKey(k) || (depth > 0 && (k == "variables" || k == "value" || k == "values")) {
				continue
			}
			if strings.HasSuffix(k, "Id") || strings.HasSuffix(k, "ID") {
				continue // Raw IDs mean nothing to people; the names sit beside them
			}
			v := m[k]
			key := k
			if prefix != "" {
				key = prefix + "." + k
			}
			// A key recorded as before and after, such as {"replicas": {"from": 1, "to": 2}},
			// or a pair of keys such as oldName/newName.
			if sub, ok := v.(map[string]any); ok {
				if b, a, ok := beforeAfter(sub); ok {
					out = append(out, activityField{Key: key, Label: fieldLabel(key), Before: fieldText(b), After: fieldText(a)})
					continue
				}
				if depth < 3 {
					walk(key, sub, depth+1)
					continue
				}
			}
			if strings.HasPrefix(k, "old") && len(k) > 3 && unicode.IsUpper(rune(k[3])) {
				continue // Shown with its new value
			}
			f := activityField{Key: key, Label: fieldLabel(key), After: fieldText(v)}
			if k == "permissions" {
				if prev, ok := m["previous"]; ok {
					f.Before = fieldText(prev) // Access grants record what they replaced
				}
			}
			if rest, ok := strings.CutPrefix(k, "new"); ok && rest != "" && unicode.IsUpper(rune(rest[0])) {
				if old, ok := m["old"+rest]; ok {
					base := strings.ToLower(rest[:1]) + rest[1:]
					if prefix != "" {
						base = prefix + "." + base
					}
					f = activityField{Key: base, Label: fieldLabel(base), Before: fieldText(old), After: fieldText(v)}
				}
			}
			if f.After == "" && f.Before == "" {
				continue
			}
			out = append(out, f)
		}
	}
	walk("", changes, 0)
	return out
}
