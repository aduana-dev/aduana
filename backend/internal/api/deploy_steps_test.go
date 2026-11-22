package api

import (
	"context"
	"strings"
	"testing"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

type stepsResponse struct {
	Status string `json:"status"`
	Open   bool   `json:"open"`
	Steps  []struct {
		Key, Label, State, Summary, Log string
		Lines                           []struct{ Level, Text, URL string }
	} `json:"steps"`
}

func (r stepsResponse) step(t *testing.T, key string) (state, summary string, lines []string, log string) {
	t.Helper()
	for _, s := range r.Steps {
		if s.Key == key {
			for _, l := range s.Lines {
				lines = append(lines, l.Level+": "+l.Text)
			}
			return s.State, s.Summary, lines, s.Log
		}
	}
	return "", "", nil, ""
}

func (r stepsResponse) keys() string {
	var out []string
	for _, s := range r.Steps {
		out = append(out, s.Key)
	}
	return strings.Join(out, " ")
}

type deployList struct {
	Deployments []struct {
		ID, RunID, Kind, RunStatus string
	} `json:"deployments"`
	Runs []struct {
		ID, Status, Error string
	} `json:"runs"`
	Builds []struct{ ID, Status string } `json:"builds"`
}

func TestDeployStepsFollowAnImageDeploy(t *testing.T) {
	h := newHookHarness(t)
	h.rc.replies = []int{500, 500, 500, 500, 500, 500, 500, 500} // The webhook keeps failing
	app := h.e.createApp(h.admin, h.c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	appPath := h.c.envPath() + "/apps/" + app.ID.String()

	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.settle()
	var list deployList
	h.admin.must(200, "GET", appPath+"/deployments", nil).json(t, &list)
	if len(list.Deployments) != 1 || list.Deployments[0].RunID == "" || list.Deployments[0].Kind != "deploy" || list.Deployments[0].RunStatus != "deploying" {
		t.Fatalf("deployments: %+v", list.Deployments)
	}
	path := appPath + "/deploy-steps?deployment=" + list.Deployments[0].ID
	var steps stepsResponse
	h.admin.must(200, "GET", path, nil).json(t, &steps)
	// Scanning is off and nobody asked for approval, so neither shows.
	if got := steps.keys(); got != "pre_deploy deploy health network post_deploy" {
		t.Fatalf("steps: %s", got)
	}
	if !steps.Open || steps.Status != "deploying" {
		t.Fatalf("status: %+v", steps)
	}
	if st, _, lines, _ := steps.step(t, "pre_deploy"); st != stepRunning || !strings.Contains(strings.Join(lines, "\n"), "ci: attempt 1 failed · HTTP 500") {
		t.Fatalf("pre_deploy: %s %v", st, lines)
	}
	if st, _, _, _ := steps.step(t, "deploy"); st != stepRunning {
		t.Fatalf("deploy before applying: %s", st)
	}
	if st, sum, _, _ := steps.step(t, "post_deploy"); st != stepWaiting || !strings.Contains(sum, "settles") {
		t.Fatalf("post_deploy: %s %s", st, sum)
	}

	h.apply(true)
	h.report(app.ID, 2, 1, "progressing")
	h.settle()
	h.admin.must(200, "GET", path, nil).json(t, &steps)
	if st, _, _, _ := steps.step(t, "deploy"); st != stepDone {
		t.Fatalf("deploy after applying: %s", st)
	}
	if st, sum, _, _ := steps.step(t, "health"); st != stepRunning || sum != "1/2 ready" {
		t.Fatalf("health while rolling out: %s %s", st, sum)
	}
	if st, _, lines, _ := steps.step(t, "network"); st != stepDone || len(lines) != 1 || !strings.Contains(lines[0], "web.apps.test") {
		t.Fatalf("network: %s %v", st, lines)
	}

	h.report(app.ID, 2, 2, "healthy")
	h.settle()
	h.admin.must(200, "GET", path, nil).json(t, &steps)
	if steps.Open || steps.Status != runSucceeded {
		t.Fatalf("after settling: %+v", steps)
	}
	if st, sum, _, _ := steps.step(t, "health"); st != stepDone || sum != "2/2 ready" {
		t.Fatalf("health once settled: %s %s", st, sum)
	}

	// Once the webhook gives up, the step warns and says why; the deploy stays a success.
	for range 10 {
		if _, err := h.e.app.Exec(context.Background(), "UPDATE webhook_deliveries SET next_attempt_at = now() WHERE status = 'pending'"); err != nil {
			t.Fatal(err)
		}
		h.e.srv.deliverWebhooks(h.ctx())
	}
	h.admin.must(200, "GET", path, nil).json(t, &steps)
	if st, sum, lines, _ := steps.step(t, "pre_deploy"); st != stepWarning || sum != "1 of 1 failed" || !strings.Contains(strings.Join(lines, "\n"), "the endpoint answered 500") {
		t.Fatalf("failed webhook: %s %s %v", st, sum, lines)
	}
	if steps.Status != runSucceeded {
		t.Fatalf("a webhook failed the deploy: %s", steps.Status)
	}
}

func TestDeployStepsSayWhyTheClusterRefused(t *testing.T) {
	h := newHookHarness(t)
	app := h.e.createApp(h.admin, h.c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := h.c.envPath() + "/apps/" + app.ID.String()
	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.apply(false)
	h.settle()

	var list deployList
	h.admin.must(200, "GET", appPath+"/deployments", nil).json(t, &list)
	var steps stepsResponse
	h.admin.must(200, "GET", appPath+"/deploy-steps?run="+list.Deployments[0].RunID, nil).json(t, &steps)
	if steps.Status != runFailed {
		t.Fatalf("status: %s", steps.Status)
	}
	if st, _, lines, _ := steps.step(t, "deploy"); st != stepFailed || !strings.Contains(strings.Join(lines, "\n"), "admission webhook denied") {
		t.Fatalf("deploy: %s %v", st, lines)
	}
	if st, _, _, _ := steps.step(t, "health"); st != stepSkipped {
		t.Fatalf("health after a refused deploy: %s", st)
	}
	if st, _, _, _ := steps.step(t, "network"); st != stepSkipped {
		t.Fatalf("network after a refused deploy: %s", st)
	}
	if st, _, _, _ := steps.step(t, "post_deploy"); st != stepDone {
		t.Fatalf("post_deploy: %s", st)
	}

	// Another app's deploy, or a made-up one, isn't found here.
	other := h.e.createApp(h.admin, h.c, "api", render.AppSpec{Image: "nginx:1"})
	h.admin.must(404, "GET", h.c.envPath()+"/apps/"+other.ID.String()+"/deploy-steps?deployment="+list.Deployments[0].ID, nil)
	h.admin.must(400, "GET", appPath+"/deploy-steps", nil)
}

func TestDeployStepsShowAFailedBuildsLog(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()

	// A build under way is a run with no deployment yet.
	var list deployList
	admin.must(200, "GET", s.appPath+"/deployments", nil).json(t, &list)
	if len(list.Deployments) != 0 || len(list.Runs) != 1 || list.Runs[0].Status != runBuilding {
		t.Fatalf("while building: %+v", list)
	}
	runPath := s.appPath + "/deploy-steps?run=" + list.Runs[0].ID
	var steps stepsResponse
	admin.must(200, "GET", runPath, nil).json(t, &steps)
	if got := steps.keys(); got != "build deploy health" {
		t.Fatalf("steps while building: %s", got)
	}
	if st, _, _, _ := steps.step(t, "deploy"); st != stepWaiting {
		t.Fatalf("deploy while building: %s", st)
	}

	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{
		BuildId: p.BuildId, Phase: "failed", Log: "step 3/7: RUN npm ci\nnpm ERR! missing package.json\n", Message: "The Dockerfile's RUN npm ci failed.",
	}}})
	e.eventually("build failed", func() bool {
		return e.count("SELECT count(*) FROM builds WHERE id = $1 AND status = 'failed'", p.BuildId) == 1
	})
	e.srv.settleRuns(audit.WithActor(context.Background(), audit.System))
	admin.must(200, "GET", s.appPath+"/deployments", nil).json(t, &list)
	if len(list.Runs) != 1 || list.Runs[0].Status != runFailed {
		t.Fatalf("after the build failed: %+v", list.Runs)
	}
	admin.must(200, "GET", runPath, nil).json(t, &steps)
	st, sum, _, log := steps.step(t, "build")
	if st != stepFailed || !strings.Contains(sum, "npm ci") || !strings.Contains(log, "missing package.json") {
		t.Fatalf("build: %s %q %q", st, sum, log)
	}
	if st, sum, _, _ := steps.step(t, "deploy"); st != stepSkipped || sum != "Not reached" {
		t.Fatalf("deploy after a failed build: %s %s", st, sum)
	}
}

func TestDeployStepsShowTheGate(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	digest := "sha256:" + strings.Repeat("3", 64)
	c, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@"+digest)
	e.trivyReports(cleanReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, nil)
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})

	var list deployList
	admin.must(200, "GET", appPath+"/deployments", nil).json(t, &list)
	var steps stepsResponse
	admin.must(200, "GET", appPath+"/deploy-steps?deployment="+list.Deployments[0].ID, nil).json(t, &steps)
	if st, sum, _, _ := steps.step(t, "gate"); st != stepDone || sum != "Passed" {
		t.Fatalf("gate: %s %s", st, sum)
	}
	if st, sum, lines, _ := steps.step(t, "scan"); st != stepDone || sum != "1 low" || !strings.Contains(strings.Join(lines, "\n"), "CVE-2024-9143") {
		t.Fatalf("scan: %s %s %v", st, sum, lines)
	}

	// A rollback isn't checked, and says so.
	admin.must(204, "PUT", appPath, map[string]any{"spec": render.AppSpec{Image: "ghcr.io/acme/api@" + digest, Port: 80}})
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	admin.must(200, "GET", appPath+"/deploy-steps?deployment="+firstDeployment(t, admin, appPath), nil).json(t, &steps)
	if st, sum, _, _ := steps.step(t, "gate"); st != stepDone || sum != "Image unchanged" {
		t.Fatalf("gate for a settings change: %s %s", st, sum)
	}
	admin.must(202, "POST", appPath+"/rollback", map[string]any{"revision": 1})
	admin.must(200, "GET", appPath+"/deploy-steps?deployment="+firstDeployment(t, admin, appPath), nil).json(t, &steps)
	if st, sum, _, _ := steps.step(t, "gate"); st != stepSkipped || !strings.Contains(sum, "Rollbacks") {
		t.Fatalf("gate for a rollback: %s %s", st, sum)
	}

	// With the gate off, the step says that.
	gateOff(admin, c)
	admin.must(204, "PUT", appPath, map[string]any{"spec": render.AppSpec{Image: "ghcr.io/acme/api@sha256:" + strings.Repeat("4", 64)}})
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	admin.must(200, "GET", appPath+"/deploy-steps?deployment="+firstDeployment(t, admin, appPath), nil).json(t, &steps)
	if st, sum, _, _ := steps.step(t, "gate"); st != stepSkipped || sum != "Off in this environment" {
		t.Fatalf("gate when off: %s %s", st, sum)
	}
}

func firstDeployment(t *testing.T, c *client, appPath string) string {
	t.Helper()
	var list deployList
	c.must(200, "GET", appPath+"/deployments", nil).json(t, &list)
	return list.Deployments[0].ID
}
