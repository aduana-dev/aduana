package api

import (
	"strings"
	"testing"
)

func TestActivityFields(t *testing.T) {
	changes := map[string]any{
		"host":          "app.example.com",
		"teamId":        "6f1c",
		"permissions":   []any{"app:read", "app:write"},
		"previous":      []any{"app:read"},
		"spec":          map[string]any{"variables": map[string]any{"DB_URL": "postgres://u:p@h"}},
		"variables":     map[string]any{"PLAIN": "hunter2"},
		"webhookSecret": "s3cr3t",
		"auth":          map[string]any{"apiToken": "tok", "enabled": true},
		"replicas":      map[string]any{"from": 1.0, "to": 3.0},
		"oldName":       "web", "newName": "frontend",
		"error": "boom",
	}
	got := map[string]activityField{}
	for _, f := range activityFields(changes) {
		got[f.Key] = f
		for _, bad := range []string{"postgres://", "hunter2", "s3cr3t", "tok", "boom", "6f1c"} {
			if strings.Contains(f.After+f.Before, bad) {
				t.Errorf("field %s leaks %q", f.Key, bad)
			}
		}
	}
	check := func(key, before, after string) {
		t.Helper()
		f, ok := got[key]
		if !ok {
			t.Fatalf("missing field %s in %v", key, got)
		}
		if f.Before != before || f.After != after {
			t.Errorf("%s = %q → %q, want %q → %q", key, f.Before, f.After, before, after)
		}
	}
	check("host", "", "app.example.com")
	check("permissions", "app:read", "app:read, app:write")
	check("replicas", "1", "3")
	check("name", "web", "frontend")
	check("auth.enabled", "", "yes")
	if got["host"].Label != "Domain" || got["auth.enabled"].Label != "Auth · Enabled" {
		t.Errorf("labels: %q, %q", got["host"].Label, got["auth.enabled"].Label)
	}
	if len(activityFields(changes, "host"))+1 != len(got) {
		t.Error("skip didn't leave out host")
	}
}
