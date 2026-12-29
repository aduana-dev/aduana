package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"aduana/obs"
)

// lockedBuffer is written by the server's goroutines and read by the test.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// captureLogs sends everything logged during the test to a buffer, in the format the
// programs use, and returns a function that reads the lines so far.
func captureLogs(t *testing.T, level slog.Level) func() []map[string]any {
	t.Helper()
	out := &lockedBuffer{}
	before := slog.Default()
	slog.SetDefault(slog.New(obs.NewJSONHandler(out, level, "aduana-backend", "test")))
	t.Cleanup(func() { slog.SetDefault(before) })
	return func() []map[string]any {
		out.mu.Lock()
		defer out.mu.Unlock()
		var lines []map[string]any
		for _, raw := range strings.Split(strings.TrimSpace(out.b.String()), "\n") {
			if raw == "" {
				continue
			}
			var line map[string]any
			if err := json.Unmarshal([]byte(raw), &line); err != nil {
				t.Fatalf("not a JSON line: %q", raw)
			}
			lines = append(lines, line)
		}
		return lines
	}
}

func requestLines(lines []map[string]any, method, path string) []map[string]any {
	var out []map[string]any
	for _, l := range lines {
		if l["msg"] == "request" && l["method"] == method && l["path"] == path {
			out = append(out, l)
		}
	}
	return out
}

func TestRequestsAreLogged(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	read := captureLogs(t, slog.LevelDebug)

	admin.must(201, "POST", "/projects", nameRequest{"logged"})
	admin.must(200, "GET", "/projects", nil)
	// Not following redirects: the callback answers with one, to the sign-in page.
	plain := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := plain.Get(e.http.URL + "/api/v1/auth/oidc/callback?code=sign-in-code-123&state=abc")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	requestID := res.Header.Get("X-Request-Id")
	if h, err := plain.Get(e.http.URL + "/healthz"); err == nil {
		h.Body.Close()
	}
	lines := read()

	created := requestLines(lines, "POST", "/api/v1/projects")
	if len(created) != 1 {
		t.Fatalf("want one line for the POST, got %v", created)
	}
	if l := created[0]; l["level"] != "INFO" || l["route"] != "/api/v1/projects" || l["status"] != float64(201) || l["user"] == nil || l["request_id"] == nil || l["client"] == nil {
		t.Errorf("POST line: %v", l)
	}
	// Reads are most of the traffic, so they only show at debug level.
	if got := requestLines(lines, "GET", "/api/v1/projects"); len(got) != 1 || got[0]["level"] != "DEBUG" {
		t.Errorf("GET line: %v", got)
	}
	callback := requestLines(lines, "GET", "/api/v1/auth/oidc/callback")
	if len(callback) != 1 || callback[0]["request_id"] != requestID || requestID == "" {
		t.Fatalf("callback line: %v (request %s)", callback, requestID)
	}
	if len(requestLines(lines, "GET", "/healthz")) != 0 {
		t.Error("health checks are logged")
	}
	// A sign-in code travels in the query string. No line may hold one.
	for _, l := range lines {
		raw, _ := json.Marshal(l)
		if bytes.Contains(raw, []byte("sign-in-code-123")) {
			t.Errorf("a line holds the query string: %s", raw)
		}
	}
}

// A route's pattern is what its requests are grouped by, so IDs must not be in it.
func TestRequestLogNamesTheRoutePattern(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	var p struct {
		ID string `json:"id"`
	}
	admin.must(201, "POST", "/projects", nameRequest{"routed"}).json(t, &p)
	read := captureLogs(t, slog.LevelDebug)
	admin.must(200, "GET", "/projects/"+p.ID+"/environments", nil)
	got := requestLines(read(), "GET", "/api/v1/projects/"+p.ID+"/environments")
	if len(got) != 1 || got[0]["route"] != "/api/v1/projects/{projectID}/environments" {
		t.Errorf("got %v", got)
	}
}

// A failure of ours says which request it was, so the line can be matched to the
// request's own line and to the X-Request-Id the caller saw.
func TestFailuresCarryTheirRequest(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	read := captureLogs(t, slog.LevelInfo)
	// Listing projects fails from here on. The database is this test's own.
	if _, err := e.super.Exec(context.Background(), "ALTER TABLE projects RENAME TO projects_gone"); err != nil {
		t.Fatal(err)
	}
	r := admin.do("GET", "/projects", nil)
	if r.Status != 500 {
		t.Fatalf("want 500, got %d", r.Status)
	}
	var failed, request map[string]any
	for _, l := range read() {
		switch l["msg"] {
		case "request failed":
			failed = l
		case "request":
			request = l
		}
	}
	if failed == nil || request == nil {
		t.Fatalf("missing lines: failed=%v request=%v", failed, request)
	}
	if failed["request_id"] == nil || failed["request_id"] != request["request_id"] || request["level"] != "ERROR" {
		t.Errorf("failed=%v request=%v", failed, request)
	}
}
