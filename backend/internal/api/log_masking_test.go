package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"aduana/backend/internal/config"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

func TestOperatorsKeepLogMaskingRules(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	dev, _ := e.addUser("dev@test.local", "Developer")

	rule := logMaskRuleRequest{Name: "Test tokens", Pattern: `gh_token_\w+`}
	if r := dev.do("POST", "/log-masking/rules", rule); r.Status != 403 {
		t.Fatalf("developer added a rule: %d", r.Status)
	}
	admin.must(400, "POST", "/log-masking/rules", logMaskRuleRequest{Name: "Empty", Pattern: `a*`})
	admin.must(400, "POST", "/log-masking/rules", logMaskRuleRequest{Name: "Nested", Pattern: `(x(?P<secret>y))`})
	admin.must(400, "POST", "/log-masking/rules", logMaskRuleRequest{Name: "", Pattern: `x`})
	var created store.LogMaskRule
	admin.must(201, "POST", "/log-masking/rules", rule).json(t, &created)

	// Anyone signed in sees what is masked, built-in rules first.
	var list struct {
		Builtins []struct {
			Name, Example, Masked string
		}
		Rules []store.LogMaskRule
	}
	dev.must(200, "GET", "/log-masking", nil).json(t, &list)
	if len(list.Builtins) == 0 || len(list.Rules) != 1 || list.Rules[0].Pattern != rule.Pattern {
		t.Fatalf("list: %+v", list)
	}
	for _, b := range list.Builtins {
		if b.Masked == b.Example || !strings.Contains(b.Masked, "***") {
			t.Errorf("built-in %s shows its example unmasked: %q", b.Name, b.Masked)
		}
	}

	var preview struct{ Masked string }
	admin.must(200, "POST", "/log-masking/preview", map[string]string{"pattern": `pin=(?P<secret>\d+)`, "sample": "gh_token_12345 pin=12345678"}).json(t, &preview)
	if preview.Masked != "gh_t*** pin=1234***" {
		t.Fatalf("preview: %q", preview.Masked)
	}
	admin.must(400, "POST", "/log-masking/preview", map[string]string{"pattern": `(`, "sample": "x"})

	path := "/log-masking/rules/" + created.ID.String()
	admin.must(200, "PUT", path, logMaskRuleRequest{Name: "GitHub test tokens", Pattern: `gh_token_\d+`})
	admin.must(200, "PUT", path, logMaskRuleRequest{Name: "GitHub test tokens", Pattern: `gh_token_\d+`}) // No change
	if r := dev.do("DELETE", path, nil); r.Status != 403 {
		t.Fatalf("developer deleted a rule: %d", r.Status)
	}
	admin.must(204, "DELETE", path, nil)
	admin.must(404, "DELETE", path, nil)
	for _, action := range []string{"log_mask_rule.create", "log_mask_rule.update", "log_mask_rule.delete"} {
		if !hasEvent(admin.audit("&action=log_mask_rule"), action, "success") {
			t.Errorf("%s not audited", action)
		}
	}
}

func TestLiveLogsAreMasked(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	admin.must(201, "POST", "/log-masking/rules", logMaskRuleRequest{Name: "Test tokens", Pattern: `gh_token_\w+`})
	c := e.setupCluster(admin)
	agent := e.connectAgent(c)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})

	path := e.http.URL + "/api/v1" + c.envPath() + "/apps/" + app.ID.String() + "/logs"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", path, nil)
	res, err := admin.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	start := agent.mustRead().GetStreamLogs()
	if start == nil {
		t.Fatal("no stream started")
	}
	line := "pushing with gh_token_12345 and ghp_R2d2C3poL8x9Wq7Zk4Yt6Uv1Ab5Cd3Ef0Gh password=hunter2hunter2\n"
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_LogChunk{LogChunk: &agentv1.LogChunk{StreamId: start.StreamId, Instance: "p1", Text: line}}})
	buf := make([]byte, 512)
	n, _ := res.Body.Read(buf)
	got := string(buf[:n])
	if !strings.Contains(got, `pushing with gh_t*** and ghp_*** password=hunt***`) || strings.Contains(got, "12345") || strings.Contains(got, "hunter2hunter2") {
		t.Fatalf("got %q", got)
	}
}

func TestBuildLogsAreStoredMasked(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{
		BuildId: p.BuildId, Phase: "failed", Log: "npm ERR! auth failed with npm_token=abcdefgh12345678\n",
	}}})
	var stored string
	e.eventually("build failed", func() bool {
		var status string
		_ = e.app.QueryRow(context.Background(), "SELECT status, log FROM builds").Scan(&status, &stored)
		return status == "failed"
	})
	if !strings.Contains(stored, "npm_token=abcd***") || strings.Contains(stored, "12345678") {
		t.Fatalf("stored: %q", stored)
	}

	// A log stored before a rule existed is masked when shown.
	if _, err := e.app.Exec(context.Background(), "UPDATE builds SET log = 'using gh_token_12345'"); err != nil {
		t.Fatal(err)
	}
	admin.must(201, "POST", "/log-masking/rules", logMaskRuleRequest{Name: "Test tokens", Pattern: `gh_token_\w+`})
	r := admin.must(200, "GET", s.appPath+"/builds", nil)
	if strings.Contains(string(r.Body), "gh_token_12345") || !strings.Contains(string(r.Body), "gh_t***") {
		t.Fatalf("builds: %s", r.Body)
	}
}

func TestLogMaskingReachesTheCollector(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.Telemetry.OBIImage, c.Telemetry.CollectorImage = "obi:test", "otelcol:test"
	})
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.connectAgent(c)
	settings := telemetryRequest{Telemetry: render.DefaultTelemetry()}
	settings.Enabled = true
	settings.Store = render.TelemetryStore{Address: "https://ch.example.test:8443/", Database: "obs_dev", WriteUser: "obs_writer", ReadUser: "obs_reader"}
	settings.WritePassword, settings.ReadPassword = "w", "r"
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", settings)
	_, before, _ := e.clusterBundle(agent, c)
	if !strings.Contains(before, "replace_pattern(log.body") {
		t.Fatal("the collector doesn't mask the built-in patterns")
	}

	admin.must(201, "POST", "/log-masking/rules", logMaskRuleRequest{Name: "Test tokens", Pattern: `gh_token_\w+`})
	_, after, _ := e.clusterBundle(agent, c)
	if after == before || !strings.Contains(after, "gh_token_") {
		t.Fatal("a new rule didn't reach the collector")
	}
}
