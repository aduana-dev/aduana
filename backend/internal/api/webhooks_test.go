package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// receiver is an endpoint webhooks call. It answers with the codes queued in replies, then 200.
type receiver struct {
	*httptest.Server
	mu      sync.Mutex
	got     []received
	replies []int
}

type received struct {
	method string
	query  url.Values
	header http.Header
	body   []byte
	event  eventPayload
}

func newReceiver(t *testing.T) *receiver {
	rc := &receiver{}
	rc.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var ev eventPayload
		_ = json.Unmarshal(body, &ev)
		rc.mu.Lock()
		rc.got = append(rc.got, received{method: r.Method, query: r.URL.Query(), header: r.Header.Clone(), body: body, event: ev})
		code := http.StatusOK
		if len(rc.replies) > 0 {
			code, rc.replies = rc.replies[0], rc.replies[1:]
		}
		rc.mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(rc.Close)
	return rc
}

func (rc *receiver) events() []received {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]received(nil), rc.got...)
}

type hookHarness struct {
	t      *testing.T
	e      *env
	admin  *client
	c      *cluster
	agent  *fakeAgent
	rc     *receiver
	secret string
	hook   webhookView
}

func newHookHarness(t *testing.T) *hookHarness {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	h := &hookHarness{t: t, e: e, admin: admin, c: c, agent: agent, rc: newReceiver(t)}
	admin.must(201, "POST", h.hooksPath(), webhookRequest{Name: "ci", URL: h.rc.URL + "/hook?token=t0ken", Events: []string{eventPreDeploy, eventPostDeploy}}).json(t, &h.hook)
	h.secret = h.hook.Secret
	return h
}

func (h *hookHarness) hooksPath() string { return h.c.envPath() + "/webhooks" }

func (h *hookHarness) ctx() context.Context {
	return audit.WithActor(context.Background(), audit.System)
}

// apply answers the bundles the agent is offered, as applied or failed, until no deployment
// waits for the cluster.
func (h *hookHarness) apply(ok bool) {
	h.t.Helper()
	pending := func() int {
		var n int
		_ = h.e.app.QueryRow(context.Background(), "SELECT count(*) FROM deployments WHERE status = 'pending'").Scan(&n)
		return n
	}
	for {
		nudge := h.agent.mustRead().GetRevisionAvailable()
		if nudge == nil || nudge.Scope != h.c.Env.ID.String() {
			continue
		}
		res := &agentv1.ApplyResult{Scope: nudge.Scope, Revision: nudge.Revision, Ok: ok}
		if !ok {
			res.Errors = []*agentv1.ResourceError{{Kind: "Deployment", Name: "web", Message: "admission webhook denied"}}
		}
		h.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: res}})
		for range 40 {
			if pending() == 0 {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
}

func (h *hookHarness) report(app uuid.UUID, desired, ready int32, phase string) {
	h.t.Helper()
	// The same status may already be recorded, as after a restart, so wait for this
	// report itself to land rather than for its values.
	var before time.Time
	_ = h.e.app.QueryRow(context.Background(), "SELECT observed_at FROM workload_status WHERE app_id = $1", app).Scan(&before)
	h.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{
		Workloads: []*agentv1.WorkloadStatus{{AppId: app.String(), Desired: desired, Ready: ready, Updated: ready, Phase: phase}},
	}}})
	h.e.eventually("status recorded", func() bool {
		var got int32
		var p string
		var at time.Time
		_ = h.e.app.QueryRow(context.Background(), "SELECT desired, phase, observed_at FROM workload_status WHERE app_id = $1", app).Scan(&got, &p, &at)
		return got == desired && p == phase && at.After(before)
	})
}

// settle runs the run driver and sends due deliveries.
func (h *hookHarness) settle() {
	h.e.srv.settleRuns(h.ctx())
	h.e.srv.deliverWebhooks(h.ctx())
}

func (h *hookHarness) runs(app uuid.UUID) []store.DeployRun {
	h.t.Helper()
	rows, err := h.e.app.Query(context.Background(), "SELECT id, kind, status, error FROM deploy_runs WHERE app_id = $1 ORDER BY started_at", app)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []store.DeployRun
	for rows.Next() {
		var r store.DeployRun
		if err := rows.Scan(&r.ID, &r.Kind, &r.Status, &r.Error); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// sequence lists the events received, as "event:kind:status".
func (h *hookHarness) sequence() []string {
	var out []string
	for _, r := range h.rc.events() {
		s := r.event.Event
		if r.event.Deploy != nil {
			s += ":" + r.event.Deploy.Kind + ":" + r.event.Deploy.Status
		}
		out = append(out, s)
	}
	return out
}

func (h *hookHarness) wantSequence(want ...string) {
	h.t.Helper()
	if got := h.sequence(); strings.Join(got, " ") != strings.Join(want, " ") {
		h.t.Fatalf("events:\n got %v\nwant %v", got, want)
	}
}

func TestWebhookSettingsKeepTheSecretSecret(t *testing.T) {
	h := newHookHarness(t)
	admin, path := h.admin, h.hooksPath()
	if !strings.HasPrefix(h.secret, "whsec_") {
		t.Fatalf("secret: %q", h.secret)
	}
	r := admin.must(200, "GET", path, nil)
	if strings.Contains(string(r.Body), h.secret) {
		t.Fatal("listing leaks the secret")
	}
	var cipher []byte
	if err := h.e.app.QueryRow(context.Background(), "SELECT secret_cipher FROM project_webhooks").Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cipher), h.secret) {
		t.Fatal("secret stored in plain text")
	}
	for _, ev := range admin.audit("") {
		if strings.Contains(string(ev.Changes), h.secret) || strings.Contains(string(ev.Changes), "t0ken") {
			t.Fatalf("audit %s leaks the secret or the URL's token", ev.Action)
		}
	}

	// Bad settings are refused.
	for _, bad := range []webhookRequest{
		{Name: "x", URL: "ftp://example.test", Events: []string{eventPreDeploy}},
		{Name: "x", URL: "http://169.254.169.254/latest", Events: []string{eventPreDeploy}},
		{Name: "x", URL: "https://example.test", Events: []string{"deleted"}},
		{Name: "x", URL: "https://example.test", Events: []string{}},
		{Name: "", URL: "https://example.test", Events: []string{eventPreDeploy}},
	} {
		if r := admin.do("POST", path, bad); r.Status != 400 {
			t.Errorf("%+v: %d %s", bad, r.Status, r.Body)
		}
	}

	// Rotating gives a new secret, once.
	var rotated webhookView
	admin.must(200, "POST", path+"/"+h.hook.ID.String()+"/rotate-secret", nil).json(t, &rotated)
	if rotated.Secret == "" || rotated.Secret == h.secret {
		t.Fatal("secret not rotated")
	}
	off := false
	var updated webhookView
	admin.must(200, "PATCH", path+"/"+h.hook.ID.String(), webhookRequest{Name: "ci", URL: h.rc.URL, Events: []string{eventPostDeploy}, Enabled: &off}).json(t, &updated)
	if updated.Enabled || len(updated.Events) != 1 || updated.Secret != "" {
		t.Fatalf("update: %+v", updated)
	}

	// Only people allowed to manage webhooks reach them.
	dev, devID := h.e.addUser("dev@test.local", "Developer")
	h.e.addTeam(admin, "devs", []uuid.UUID{h.c.Project.ID}, devID, "app:read", "app:deploy")
	if r := dev.do("GET", path, nil); r.Status != 403 {
		t.Fatalf("a developer listed webhooks: %d", r.Status)
	}
	if r := dev.do("POST", path+"/"+h.hook.ID.String()+"/test", nil); r.Status != 403 {
		t.Fatalf("a developer tested a webhook: %d", r.Status)
	}

	admin.must(204, "DELETE", path+"/"+h.hook.ID.String(), nil)
	if !hasEvent(admin.audit(""), "webhook.delete", "success") {
		t.Fatal("delete not audited")
	}
}

func TestPingIsSignedAndRetried(t *testing.T) {
	h := newHookHarness(t)
	h.rc.replies = []int{500}
	var res struct {
		DeliveryID uuid.UUID `json:"deliveryId"`
	}
	h.admin.must(202, "POST", h.hooksPath()+"/"+h.hook.ID.String()+"/test", nil).json(t, &res)
	h.e.srv.deliverWebhooks(h.ctx())
	got := h.rc.events()
	if len(got) != 1 || got[0].event.Event != eventPing {
		t.Fatalf("ping: %+v", got)
	}
	hd := got[0].header
	if hd.Get("X-Aduana-Signature") != signWebhook([]byte(h.secret), hd.Get("X-Aduana-Timestamp"), got[0].body) {
		t.Fatal("signature doesn't verify with the secret")
	}
	if hd.Get("X-Aduana-Delivery") != res.DeliveryID.String() || hd.Get("X-Aduana-Event") != eventPing {
		t.Fatalf("headers: %v", hd)
	}

	// The 500 leaves it pending for a retry, which isn't due yet.
	var status string
	var attempts int
	var code int32
	q := "SELECT status, attempts, coalesce(response_code, 0) FROM webhook_deliveries WHERE id = $1"
	if err := h.e.app.QueryRow(context.Background(), q, res.DeliveryID).Scan(&status, &attempts, &code); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || attempts != 1 || code != 500 {
		t.Fatalf("after a 500: %s %d %d", status, attempts, code)
	}
	h.e.srv.deliverWebhooks(h.ctx())
	if len(h.rc.events()) != 1 {
		t.Fatal("retried before its backoff")
	}
	if _, err := h.e.app.Exec(context.Background(), "UPDATE webhook_deliveries SET next_attempt_at = now()"); err != nil {
		t.Fatal(err)
	}
	h.e.srv.deliverWebhooks(h.ctx())
	if err := h.e.app.QueryRow(context.Background(), q, res.DeliveryID).Scan(&status, &attempts, &code); err != nil {
		t.Fatal(err)
	}
	if status != "delivered" || attempts != 2 || code != 200 {
		t.Fatalf("after retrying: %s %d %d", status, attempts, code)
	}

	// Deliveries show in the API, and can be sent again.
	var list struct {
		Deliveries []deliveryView `json:"deliveries"`
	}
	h.admin.must(200, "GET", h.hooksPath()+"/"+h.hook.ID.String()+"/deliveries", nil).json(t, &list)
	if len(list.Deliveries) != 1 || list.Deliveries[0].Status != "delivered" {
		t.Fatalf("deliveries: %+v", list)
	}
	h.admin.must(202, "POST", h.hooksPath()+"/"+h.hook.ID.String()+"/deliveries/"+res.DeliveryID.String()+"/redeliver", nil)
	h.e.srv.deliverWebhooks(h.ctx())
	if len(h.rc.events()) != 3 {
		t.Fatalf("redelivery not sent: %d", len(h.rc.events()))
	}
}

func TestDeployWebhooksWaitForHealth(t *testing.T) {
	h := newHookHarness(t)
	app := h.e.createApp(h.admin, h.c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := h.c.envPath() + "/apps/" + app.ID.String()

	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.settle()
	h.wantSequence("pre_deploy:deploy:deploying")
	pre := h.rc.events()[0].event
	if pre.App.Name != "web" || pre.Environment.Name != "staging" || pre.Project.Name != "Shop" || pre.Deploy.Image != "nginx:1" ||
		pre.Deploy.Revision == nil || *pre.Deploy.Revision != 1 || pre.Deploy.TriggeredBy == nil || *pre.Deploy.TriggeredBy != adminEmail {
		t.Fatalf("pre_deploy payload: %s", h.rc.events()[0].body)
	}

	// Applied isn't done: the instances must be healthy.
	h.apply(true)
	h.settle()
	h.report(app.ID, 1, 0, "progressing")
	h.settle()
	h.wantSequence("pre_deploy:deploy:deploying")
	h.report(app.ID, 1, 1, "healthy")
	h.settle()
	h.wantSequence("pre_deploy:deploy:deploying", "post_deploy:deploy:succeeded")
	if post := h.rc.events()[1].event; post.Deploy.ID != pre.Deploy.ID || post.Deploy.FinishedAt == nil || post.Deploy.DurationSeconds == nil {
		t.Fatalf("post_deploy payload: %s", h.rc.events()[1].body)
	}

	// A restart is its own run.
	h.admin.must(202, "POST", appPath+"/restart", nil)
	h.apply(true)
	h.report(app.ID, 1, 1, "healthy")
	h.settle()
	// A deploy that stays degraded fails once it has had its chance.
	h.admin.must(204, "PUT", appPath, updateAppRequest{Spec: render.AppSpec{Image: "nginx:broken"}})
	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.apply(true)
	h.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{
		Workloads: []*agentv1.WorkloadStatus{{AppId: app.ID.String(), Desired: 1, Ready: 0, Phase: "degraded", Reason: "ImagePullBackOff"}},
	}}})
	h.e.eventually("degraded", func() bool {
		var p string
		_ = h.e.app.QueryRow(context.Background(), "SELECT phase FROM workload_status WHERE app_id = $1", app.ID).Scan(&p)
		return p == "degraded"
	})
	h.settle()
	runs := h.runs(app.ID)
	if err := h.e.srv.settleRun(h.ctx(), runs[len(runs)-1].ID, time.Now().Add(failAfter+time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.e.srv.deliverWebhooks(h.ctx())
	h.wantSequence("pre_deploy:deploy:deploying", "post_deploy:deploy:succeeded",
		"pre_deploy:restart:deploying", "post_deploy:restart:succeeded",
		"pre_deploy:deploy:deploying", "post_deploy:deploy:failed")
	if last := h.rc.events()[5].event; !strings.Contains(last.Deploy.Error, "couldn't download") {
		t.Fatalf("failure reason: %q", last.Deploy.Error)
	}

	// Rolling back and shutting down are runs of their own kinds.
	h.admin.must(202, "POST", appPath+"/rollback", rollbackRequest{Revision: 1})
	h.apply(true)
	h.report(app.ID, 1, 1, "healthy")
	h.settle()
	h.admin.must(202, "POST", appPath+"/stop", nil)
	h.apply(true)
	h.report(app.ID, 0, 0, "healthy")
	h.settle()
	got := h.sequence()
	if strings.Join(got[6:], " ") != "pre_deploy:rollback:deploying post_deploy:rollback:succeeded pre_deploy:stop:deploying post_deploy:stop:succeeded" {
		t.Fatalf("rollback and stop: %v", got[6:])
	}
}

// The canvas stamps an app when liveRuns names a new run, so a run shows up there only once
// its own deploy is healthy, whatever the app reported before.
func TestLiveRunsWaitForTheDeployToBeHealthy(t *testing.T) {
	h := newHookHarness(t)
	app := h.e.createApp(h.admin, h.c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := h.c.envPath() + "/apps/" + app.ID.String()
	type liveRun struct {
		ID       uuid.UUID `json:"id"`
		Revision *int32    `json:"revision"`
	}
	live := func() *liveRun {
		t.Helper()
		var got struct {
			LiveRuns map[string]liveRun `json:"liveRuns"`
		}
		h.admin.must(200, "GET", h.c.envPath()+"/apps", nil).json(t, &got)
		if r, ok := got.LiveRuns[app.ID.String()]; ok {
			return &r
		}
		return nil
	}

	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.apply(true)
	h.settle()
	if got := live(); got != nil {
		t.Fatalf("live before any instance is healthy: %+v", got)
	}
	h.report(app.ID, 1, 1, "healthy")
	h.settle()
	first := live()
	if first == nil || first.Revision == nil || *first.Revision != 1 {
		t.Fatalf("first deploy: %+v", first)
	}

	// The next deploy is applied while the last report is still the old revision's.
	h.admin.must(204, "PUT", appPath, updateAppRequest{Spec: render.AppSpec{Image: "nginx:2"}})
	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.apply(true)
	h.settle()
	if got := live(); got == nil || got.ID != first.ID {
		t.Fatalf("live on the old revision's health: %+v", got)
	}
	events, cancel := h.e.srv.hub.subscribe(h.c.Env.ID)
	defer cancel()
	// The report says what the last one said, so by itself it tells canvases nothing: what
	// they hear of is the run going live.
	h.report(app.ID, 1, 1, "healthy")
	h.settle()
	second := live()
	if second == nil || second.ID == first.ID || second.Revision == nil || *second.Revision != 2 {
		t.Fatalf("second deploy: %+v", second)
	}
	h.e.eventually("canvases told it's live", func() bool { return len(events) > 0 })

	// A repo app's run starts with its build, so it can start before another deploy and still
	// go live after it.
	if _, err := h.e.app.Exec(context.Background(), "UPDATE deploy_runs SET started_at = started_at - interval '1 hour' WHERE id = $1", second.ID); err != nil {
		t.Fatal(err)
	}
	if got := live(); got == nil || got.ID != second.ID {
		t.Fatalf("a deploy that started first and finished last: %+v", got)
	}

	// A restart changes nothing that's live.
	h.admin.must(202, "POST", appPath+"/restart", nil)
	h.apply(true)
	h.report(app.ID, 1, 1, "healthy")
	h.settle()
	if got := live(); got == nil || got.ID != second.ID {
		t.Fatalf("after a restart: %+v", got)
	}
}

func TestDeployWebhooksSupersedeFailAndFilter(t *testing.T) {
	h := newHookHarness(t)
	app := h.e.createApp(h.admin, h.c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := h.c.envPath() + "/apps/" + app.ID.String()

	// A webhook for another environment, and one switched off, get nothing.
	var prod struct {
		ID uuid.UUID `json:"id"`
	}
	h.admin.must(201, "POST", "/projects/"+h.c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "qa", ClusterID: h.c.ID}).json(t, &prod)
	h.admin.must(201, "POST", "/projects/"+h.c.Project.ID.String()+"/environments/"+prod.ID.String()+"/webhooks", webhookRequest{Name: "prod only", URL: h.rc.URL + "/prod", Events: webhookEvents})
	off := false
	h.admin.must(201, "POST", h.hooksPath(), webhookRequest{Name: "off", URL: h.rc.URL + "/off", Events: webhookEvents, Enabled: &off})
	h.admin.must(201, "POST", h.hooksPath(), webhookRequest{Name: "post only", URL: h.rc.URL + "/post", Events: []string{eventPostDeploy}})

	// A second deploy before the first settled replaces it.
	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.admin.must(204, "PUT", appPath, updateAppRequest{Spec: render.AppSpec{Image: "nginx:2"}})
	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	// The cluster refuses it.
	h.apply(false)
	h.settle()

	// Each run's events arrive in order; runs are sent side by side.
	byRun := map[string]map[uuid.UUID][]string{}
	for _, r := range h.rc.events() {
		var hook string
		if err := h.e.app.QueryRow(context.Background(), "SELECT w.name FROM webhook_deliveries d JOIN project_webhooks w ON w.id = d.webhook_id WHERE d.id = $1",
			r.header.Get("X-Aduana-Delivery")).Scan(&hook); err != nil {
			t.Fatal(err)
		}
		if hook != "ci" && hook != "post only" {
			t.Fatalf("%s heard about a deploy it didn't want", hook)
		}
		if byRun[hook] == nil {
			byRun[hook] = map[uuid.UUID][]string{}
		}
		byRun[hook][r.event.Deploy.ID] = append(byRun[hook][r.event.Deploy.ID], r.event.Event+":"+r.event.Deploy.Status)
	}
	runs := h.runs(app.ID)
	if len(runs) != 2 || !strings.Contains(runs[1].Error, "admission webhook denied") {
		t.Fatalf("runs: %+v", runs)
	}
	want := map[string][2]string{
		"ci":        {"pre_deploy:deploying post_deploy:superseded", "pre_deploy:deploying post_deploy:failed"},
		"post only": {"post_deploy:superseded", "post_deploy:failed"},
	}
	for hook, w := range want {
		for i, run := range runs {
			if got := strings.Join(byRun[hook][run.ID], " "); got != w[i] {
				t.Errorf("%s, run %d: %q, want %q", hook, i, got, w[i])
			}
		}
	}
}

func TestRepoAppWebhooksSpanBuildAndDeploy(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	rc := newReceiver(t)
	admin.must(201, "POST", s.envPath()+"/webhooks", webhookRequest{Name: "ci", URL: rc.URL, Events: webhookEvents})
	h := &hookHarness{t: t, e: e, admin: admin, c: s.cluster, agent: s.agent, rc: rc}

	// The first build fails: one run, from the build's start to its failure.
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	h.settle()
	h.wantSequence("pre_deploy:deploy:building")
	if c := rc.events()[0].event.Deploy.Commit; c == nil || c.SHA == "" {
		t.Fatalf("no commit in pre_deploy: %s", rc.events()[0].body)
	}
	s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "failed", Log: "boom\n"}}})
	e.eventually("build failed", func() bool {
		var st string
		_ = e.app.QueryRow(context.Background(), "SELECT status FROM builds WHERE id = $1", p.BuildId).Scan(&st)
		return st == "failed"
	})
	h.settle()
	h.wantSequence("pre_deploy:deploy:building", "post_deploy:deploy:failed")

	// The next one builds and deploys: still one pre_deploy, then one post_deploy once healthy.
	s.deploy(admin)
	e.tick()
	p, _ = s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("a", 64))
	e.eventually("build deployed", func() bool {
		var n int
		_ = e.app.QueryRow(context.Background(), "SELECT count(*) FROM deployments WHERE app_id = $1", s.app).Scan(&n)
		return n == 1
	})
	h.apply(true)
	h.report(s.app, 1, 1, "healthy")
	h.settle()
	h.wantSequence("pre_deploy:deploy:building", "post_deploy:deploy:failed", "pre_deploy:deploy:building", "post_deploy:deploy:succeeded")
	post := rc.events()[3].event.Deploy
	if post.Commit == nil || !strings.Contains(post.Image, "@sha256:") || post.Revision == nil {
		t.Fatalf("post_deploy payload: %s", rc.events()[3].body)
	}
	if runs := h.runs(s.app); len(runs) != 2 {
		t.Fatalf("runs: %+v", runs)
	}
}

func TestWebhookRequestIsConfigurable(t *testing.T) {
	h := newHookHarness(t)
	path := h.hooksPath() + "/" + h.hook.ID.String()
	custom := webhookRequest{
		Name: "chat", URL: h.rc.URL + "/notify?fixed=1", Events: webhookEvents, Method: "put",
		Params: []webhookParam{{Name: "app", Value: "{{app.name}}"}, {Name: "status", Value: "{{deploy.status}}"}},
		Headers: []webhookHeader{
			{Name: "Authorization", Value: "Bearer s3cr3t-token", Secret: true},
			{Name: "X-Team", Value: "core"},
			{Name: "Content-Type", Value: "application/json; charset=utf-8"},
		},
		Body: `{"text": "{{app.name}} is {{deploy.status}}", "error": "{{deploy.error}}", "deploy": {{deploy}}}`,
	}
	var saved webhookView
	h.admin.must(200, "PATCH", path, custom).json(t, &saved)
	if saved.Method != "PUT" || len(saved.Headers) != 3 || saved.Headers[0].Value != "" || !saved.Headers[0].Secret || saved.Headers[1].Value != "core" {
		t.Fatalf("saved: %+v", saved)
	}

	// Secret header values never come back, and aren't stored or audited in the clear.
	if r := h.admin.must(200, "GET", h.hooksPath(), nil); strings.Contains(string(r.Body), "s3cr3t-token") {
		t.Fatal("listing leaks a secret header")
	}
	var cipher []byte
	if err := h.e.app.QueryRow(context.Background(), "SELECT headers_cipher FROM project_webhooks").Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cipher), "s3cr3t-token") {
		t.Fatal("headers stored in the clear")
	}
	for _, ev := range h.admin.audit("") {
		if strings.Contains(string(ev.Changes), "s3cr3t-token") {
			t.Fatalf("audit %s leaks a secret header", ev.Action)
		}
	}

	// Saving again with the secret left empty keeps it.
	custom.Headers[0].Value = ""
	h.admin.must(200, "PATCH", path, custom)

	app := h.e.createApp(h.admin, h.c, "web", render.AppSpec{Image: "nginx:1"})
	appPath := h.c.envPath() + "/apps/" + app.ID.String()
	h.admin.must(204, "PUT", appPath, updateAppRequest{Spec: render.AppSpec{Image: "nginx:broken"}})
	h.admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	h.apply(false) // A failure has an error message with quotes and a newline to escape.
	h.settle()

	got := h.rc.events()
	if len(got) != 2 {
		t.Fatalf("calls: %d", len(got))
	}
	post := got[1]
	if post.header.Get("Authorization") != "Bearer s3cr3t-token" || post.header.Get("X-Team") != "core" ||
		post.header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("headers: %v", post.header)
	}
	if post.header.Get("X-Aduana-Signature") != signWebhook([]byte(h.secret), post.header.Get("X-Aduana-Timestamp"), post.body) {
		t.Fatal("signature doesn't cover the body sent")
	}
	var body struct {
		Text   string         `json:"text"`
		Error  string         `json:"error"`
		Deploy map[string]any `json:"deploy"`
	}
	if err := json.Unmarshal(post.body, &body); err != nil {
		t.Fatalf("body isn't JSON: %v\n%s", err, post.body)
	}
	if body.Text != "web is failed" || !strings.Contains(body.Error, "admission webhook denied") || body.Deploy["status"] != "failed" {
		t.Fatalf("body: %s", post.body)
	}
	if post.method != http.MethodPut || post.query.Get("app") != "web" || post.query.Get("status") != "failed" || post.query.Get("fixed") != "1" {
		t.Fatalf("request: %s ?%s", post.method, post.query.Encode())
	}

	// GET sends no body, only parameters.
	get := custom
	get.Method, get.Body = "GET", ""
	h.admin.must(200, "PATCH", path, get)
	h.admin.must(202, "POST", path+"/test", nil)
	h.e.srv.deliverWebhooks(h.ctx())
	ping := h.rc.events()[2]
	if ping.method != http.MethodGet || len(ping.body) != 0 {
		t.Fatalf("GET: %s %q", ping.method, ping.body)
	}

	// Mistakes are caught when saving.
	for name, bad := range map[string]func(*webhookRequest){
		"unknown placeholder": func(r *webhookRequest) { r.Body = `{"a": "{{app.nmae}}"}` },
		"invalid JSON":        func(r *webhookRequest) { r.Body = `{"a": {{app.name}}}` },
		"body on GET":         func(r *webhookRequest) { r.Method = "GET" },
		"reserved header":     func(r *webhookRequest) { r.Headers = []webhookHeader{{Name: "X-Aduana-Signature", Value: "x"}} },
		"header on two lines": func(r *webhookRequest) { r.Headers = []webhookHeader{{Name: "X-A", Value: "a\nb"}} },
		"new secret, no value": func(r *webhookRequest) {
			r.Headers = []webhookHeader{{Name: "X-Api-Key", Secret: true}}
		},
		"method": func(r *webhookRequest) { r.Method = "TRACE" },
	} {
		req := custom
		req.Headers = append([]webhookHeader(nil), custom.Headers...)
		bad(&req)
		if r := h.admin.do("PATCH", path, req); r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
}

// TestWebhookURLBlocksInternalTargets guards the SSRF boundary: with internal targets off
// (the default), a webhook URL must not name the loopback, private, link-local, carrier-
// grade NAT or unspecified addresses, where the backend host and the cluster's own services
// sit. Only link-local used to be refused, which left 127.0.0.1, RFC 1918 and the in-cluster
// API server reachable.
func TestWebhookURLBlocksInternalTargets(t *testing.T) {
	reject := []string{
		"http://127.0.0.1/hook",
		"http://127.0.0.1:8080/hook",
		"https://127.0.0.1/hook",
		"http://[::1]/hook",
		"http://10.0.0.5/hook",
		"http://10.96.0.1:443/", // in-cluster Kubernetes API
		"http://172.16.4.4/hook",
		"http://192.168.1.1/hook",
		"http://169.254.169.254/latest/meta-data/", // cloud instance metadata
		"http://100.64.0.1/hook",                   // carrier-grade NAT
		"http://[fc00::1]/hook",                    // IPv6 unique-local
		"http://0.0.0.0/hook",
	}
	for _, raw := range reject {
		if err := validateWebhookURL(raw, false); err == nil {
			t.Errorf("validateWebhookURL(%q, false) = nil, want it rejected as internal", raw)
		}
	}
	accept := []string{
		"https://example.com/hook",
		"https://hooks.example.com:8443/path?q=1",
		"http://8.8.8.8/hook", // a public literal is fine; only internal ranges are blocked
	}
	for _, raw := range accept {
		if err := validateWebhookURL(raw, false); err != nil {
			t.Errorf("validateWebhookURL(%q, false) = %v, want it accepted", raw, err)
		}
	}
}

// TestWebhookURLAllowInternal covers the operator opt-in: loopback and private targets
// become allowed, but link-local (cloud instance metadata) stays blocked either way.
func TestWebhookURLAllowInternal(t *testing.T) {
	nowAllowed := []string{"http://127.0.0.1:8080/hook", "http://10.0.0.5/hook", "http://100.64.0.1/hook", "http://[fc00::1]/hook"}
	for _, raw := range nowAllowed {
		if err := validateWebhookURL(raw, true); err != nil {
			t.Errorf("validateWebhookURL(%q, true) = %v, want it accepted when internal targets are allowed", raw, err)
		}
	}
	stillBlocked := []string{"http://169.254.169.254/latest/meta-data/", "http://[fe80::1]/hook", "http://0.0.0.0/hook"}
	for _, raw := range stillBlocked {
		if err := validateWebhookURL(raw, true); err == nil {
			t.Errorf("validateWebhookURL(%q, true) = nil, want link-local or unspecified still blocked", raw)
		}
	}
}

// TestBlockedIP covers the predicate the dial-time Control uses, so a host name that
// resolves to an internal address (including through DNS rebinding) is refused on connect.
func TestBlockedIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.1.2.3", "172.31.255.255", "192.168.0.1",
		"169.254.169.254", "100.64.0.1", "100.127.255.255", "fc00::1", "fe80::1", "0.0.0.0",
	}
	for _, s := range blocked {
		if ip := net.ParseIP(s); ip == nil || !blockedIP(ip, false) {
			t.Errorf("blockedIP(%q, false) = false, want true", s)
		}
	}
	public := []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "100.63.255.255", "100.128.0.0", "2606:2800:220:1::1"}
	for _, s := range public {
		if ip := net.ParseIP(s); ip == nil || blockedIP(ip, false) {
			t.Errorf("blockedIP(%q, false) = true, want false", s)
		}
	}
	// link-local stays blocked even when internal targets are allowed; private ranges don't.
	if ip := net.ParseIP("169.254.169.254"); !blockedIP(ip, true) {
		t.Error("blockedIP(169.254.169.254, true) = false, want link-local always blocked")
	}
	if ip := net.ParseIP("127.0.0.1"); blockedIP(ip, true) {
		t.Error("blockedIP(127.0.0.1, true) = true, want loopback allowed when internal targets are allowed")
	}
}
