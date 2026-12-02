package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	agentv1 "aduana/proto/agent/v1"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

type rolloutHarness struct {
	t       *testing.T
	e       *env
	admin   *client
	agent   *fakeAgent
	c       *cluster
	app     store.App
	appPath string
}

// nextBundle reads the next bundle the platform offers, marks it applied, and returns its
// objects by kind and name.
func (h *rolloutHarness) nextBundle() map[string]map[string]any {
	h.t.Helper()
	for {
		m := h.agent.mustRead()
		nudge := m.GetRevisionAvailable()
		if nudge == nil {
			continue
		}
		payload, _ := h.agent.fetch(nudge.Scope, nudge.Revision)
		h.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{
			Scope: nudge.Scope, Revision: nudge.Revision, Ok: true,
		}}})
		out := map[string]map[string]any{}
		for _, raw := range payload.Manifests {
			var o map[string]any
			if err := json.Unmarshal(raw, &o); err != nil {
				h.t.Fatal(err)
			}
			out[o["kind"].(string)+"/"+o["metadata"].(map[string]any)["name"].(string)] = o
		}
		return out
	}
}

// report sends a status for one workload of the app, about revision.
func (h *rolloutHarness) report(slot string, revision int32, healthy bool) {
	image := fmt.Sprint(revision)
	phase := "progressing"
	ready := int32(0)
	if healthy {
		phase, ready = "healthy", 2
	}
	h.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{
		Workloads: []*agentv1.WorkloadStatus{{AppId: h.app.ID.String(), Slot: slot, Revision: revision, Desired: 2, Ready: ready, Updated: ready, Phase: phase,
			Instances: []*agentv1.Instance{{Name: "web-" + slot + "-" + image, State: "ready"}}}},
	}}})
}

func (h *rolloutHarness) view() appView {
	h.t.Helper()
	var out struct {
		Apps []appView `json:"apps"`
	}
	h.admin.must(200, "GET", h.c.envPath()+"/apps", nil).json(h.t, &out)
	return out.Apps[0]
}

// waitFor runs the rollout driver until the app's rollout reaches phase.
func (h *rolloutHarness) waitFor(phase string) appView {
	h.t.Helper()
	var v appView
	h.e.eventually("rollout "+phase, func() bool {
		h.e.srv.advanceRollouts(audit.WithActor(context.Background(), audit.System))
		v = h.view()
		return v.Rollout != nil && v.Rollout.Phase == phase
	})
	return v
}

func (h *rolloutHarness) setSpec(mutate func(*render.AppSpec)) {
	h.t.Helper()
	v := h.view()
	var spec render.AppSpec
	if err := json.Unmarshal(v.Spec, &spec); err != nil {
		h.t.Fatal(err)
	}
	mutate(&spec)
	h.admin.must(204, "PUT", h.appPath, updateAppRequest{Spec: spec})
}

func selectorOf(t *testing.T, o map[string]any) string {
	t.Helper()
	raw, _ := json.Marshal(o["spec"].(map[string]any)["selector"])
	return string(raw)
}

func imageOf(o map[string]any) string {
	return o["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"].(string)
}

func TestBlueGreenRollout(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Instances: render.Instances{Min: 2, Max: 2},
		Routes: []render.Route{{Host: "web.apps.test", Path: "/"}},
		Deploy: render.DeploySpec{Strategy: render.StrategyBlueGreen, BlueGreen: render.BlueGreenSpec{
			ScaleDownDelaySeconds: 300, Preview: render.PreviewSpec{Mode: render.PreviewHeader}}}})
	h := &rolloutHarness{t: t, e: e, admin: admin, agent: agent, c: c, app: app, appPath: c.envPath() + "/apps/" + app.ID.String()}

	// A first deploy goes straight onto the blue slot.
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	objs := h.nextBundle()
	if _, ok := objs["Deployment/web"]; ok {
		t.Fatal("a blue/green app rendered the plain Deployment")
	}
	if imageOf(objs["Deployment/web-blue"]) != "nginx:1" || !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"blue"`) {
		t.Fatalf("first deploy: %v", objs["Service/web"])
	}
	h.report("blue", 1, true)

	// A new revision starts in green while blue keeps serving.
	h.setSpec(func(s *render.AppSpec) { s.Image = "nginx:2" })
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	objs = h.nextBundle()
	if imageOf(objs["Deployment/web-blue"]) != "nginx:1" || imageOf(objs["Deployment/web-green"]) != "nginx:2" {
		t.Fatal("slots don't hold live and candidate")
	}
	if !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"blue"`) {
		t.Fatal("traffic moved before promotion")
	}
	if !strings.Contains(selectorOf(t, objs["Service/web-preview"]), `"aduana.io/slot":"green"`) {
		t.Fatal("no preview of the candidate")
	}
	var route []byte
	for key, o := range objs {
		if strings.HasPrefix(key, "HTTPRoute/web-") {
			route, _ = json.Marshal(o)
		}
	}
	if !strings.Contains(string(route), `"name":"X-Aduana-Preview"`) || !strings.Contains(string(route), `"name":"web-preview"`) {
		t.Fatalf("header preview missing: %s", route)
	}
	v := h.view()
	if v.Rollout.Phase != phaseDeploying || deref(v.Rollout.CandidateRevision) != 2 || v.Rollout.LiveRevision != 1 {
		t.Fatalf("rollout: %+v", v.Rollout)
	}
	// Promoting before the candidate is healthy is refused.
	admin.must(409, "POST", h.appPath+"/rollout/promote", map[string]any{})

	// A healthy status about another revision, such as one sent before the deploy
	// reached the slot, doesn't make the candidate ready.
	h.report("green", 1, true)
	time.Sleep(200 * time.Millisecond)
	e.srv.advanceRollouts(audit.WithActor(context.Background(), audit.System))
	if v := h.view(); v.Rollout.Phase != phaseDeploying {
		t.Fatalf("a status about revision 1 moved the rollout to %s", v.Rollout.Phase)
	}
	h.report("green", 2, true)
	v = h.waitFor(phaseReady)
	if v.Status == nil || v.Status.Instances[0].Name != "web-blue-1" || v.Rollout.Other == nil || v.Rollout.Other.Instances[0].Name != "web-green-2" {
		t.Fatalf("statuses not kept apart: %+v %+v", v.Status, v.Rollout.Other)
	}

	// Promotion switches the Service and the statuses with it.
	admin.must(202, "POST", h.appPath+"/rollout/promote", map[string]any{})
	objs = h.nextBundle()
	if !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"green"`) || imageOf(objs["Deployment/web-blue"]) != "nginx:1" {
		t.Fatal("promotion didn't switch to green, or stopped blue too soon")
	}
	if _, ok := objs["Service/web-preview"]; ok {
		t.Fatal("preview kept after promotion")
	}
	v = h.view()
	if v.Rollout.Phase != phasePromoted || v.Rollout.ActiveSlot != "green" || deref(v.Rollout.PreviousRevision) != 1 || v.Status.Instances[0].Name != "web-green-2" {
		t.Fatalf("after promotion: %+v status %+v", v.Rollout, v.Status)
	}

	// Rolling back while blue still runs only switches back.
	admin.must(202, "POST", h.appPath+"/rollback", rollbackRequest{Revision: 1})
	objs = h.nextBundle()
	if !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"blue"`) {
		t.Fatal("rollback didn't switch back to blue")
	}
	v = h.view()
	if v.Rollout.Phase != phasePromoted || v.Rollout.ActiveSlot != "blue" || v.Rollout.LiveRevision != 3 {
		t.Fatalf("after rollback: %+v", v.Rollout)
	}

	// Once the previous revision has been kept long enough, it stops.
	if _, err := e.owner.Exec(context.Background(), "UPDATE app_rollouts SET scale_down_at = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	h.waitFor(phaseIdle)
	objs = h.nextBundle()
	if objs["Deployment/web-green"]["spec"].(map[string]any)["replicas"] != float64(0) {
		t.Fatal("previous slot still running")
	}

	// Aborting leaves the live revision serving and the candidate as a pending change.
	h.setSpec(func(s *render.AppSpec) { s.Image = "nginx:broken" })
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	h.nextBundle()
	admin.must(202, "POST", h.appPath+"/rollout/abort", map[string]any{})
	objs = h.nextBundle()
	if objs["Deployment/web-green"]["spec"].(map[string]any)["replicas"] != float64(0) || !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"blue"`) {
		t.Fatal("abort didn't stop the candidate")
	}
	v = h.view()
	if v.Rollout.Phase != phaseIdle || deref(v.DeployedRevision) != 3 || v.LatestRevision != 4 {
		t.Fatalf("after abort: rollout %+v deployed %v latest %d", v.Rollout, v.DeployedRevision, v.LatestRevision)
	}

	// Leaving blue/green runs the plain Deployment beside blue until it is healthy.
	h.setSpec(func(s *render.AppSpec) {
		s.Image = "nginx:1"
		s.Deploy = render.DeploySpec{Strategy: render.StrategyRolling}
	})
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	objs = h.nextBundle()
	if _, ok := objs["Deployment/web-blue"]; !ok || selectorOf(t, objs["Service/web"]) != `{"aduana.io/app":"web"}` {
		t.Fatal("blue stopped before the plain Deployment was ready")
	}
	if _, ok := objs["Deployment/web"]; !ok {
		t.Fatal("no plain Deployment")
	}
	h.report("", 5, true)
	e.eventually("left slots", func() bool {
		e.srv.advanceRollouts(audit.WithActor(context.Background(), audit.System))
		return h.view().Rollout == nil
	})
	objs = h.nextBundle()
	if _, ok := objs["Deployment/web-blue"]; ok {
		t.Fatal("slots kept after leaving blue/green")
	}

	for _, action := range []string{"app.rollout_promote", "app.rollout_abort", "app.rollout_ready", "app.rollout_settle", "app.rollout_complete"} {
		if !hasEvent(admin.audit("&action="+action), action, "success") {
			t.Errorf("no %s audit record", action)
		}
	}
}

func TestMovingAnAppOntoBlueGreen(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080})
	h := &rolloutHarness{t: t, e: e, admin: admin, agent: agent, c: c, app: app, appPath: c.envPath() + "/apps/" + app.ID.String()}
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	h.nextBundle()
	h.report("", 1, true)

	h.setSpec(func(s *render.AppSpec) {
		s.Image = "nginx:2"
		s.Deploy = render.DeploySpec{Strategy: render.StrategyBlueGreen}
	})
	admin.must(202, "POST", h.appPath+"/deploy", map[string]any{})
	objs := h.nextBundle()
	if imageOf(objs["Deployment/web"]) != "nginx:1" || imageOf(objs["Deployment/web-blue"]) != "nginx:2" {
		t.Fatal("moving onto slots replaced the running Deployment")
	}
	if selectorOf(t, objs["Service/web"]) != `{"aduana.io/app":"web"}` {
		t.Fatal("the Service must reach both while moving")
	}
	if v := h.view(); v.Rollout == nil || v.Rollout.Phase != phaseEntering {
		t.Fatalf("rollout: %+v", v.Rollout)
	}
	h.report("blue", 2, true)
	h.waitFor(phaseIdle)
	objs = h.nextBundle()
	if _, ok := objs["Deployment/web"]; ok {
		t.Fatal("the old Deployment outlived the move")
	}
	if !strings.Contains(selectorOf(t, objs["Service/web"]), `"aduana.io/slot":"blue"`) {
		t.Fatal("the Service didn't move to blue")
	}
	if v := h.view(); v.Status == nil || v.Status.Instances[0].Name != "web-blue-2" {
		t.Fatalf("status didn't follow the slot: %+v", v.Status)
	}
}

func TestPreviewHostsCollideWithRoutes(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.createApp(admin, c, "other", render.AppSpec{Image: "nginx:1", Port: 8080, Routes: []render.Route{{Host: "web-preview.apps.test", Path: "/"}}})
	r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: render.AppSpec{Image: "nginx:1", Port: 8080,
		Routes: []render.Route{{Host: "web.apps.test", Path: "/"}},
		Deploy: render.DeploySpec{Strategy: render.StrategyBlueGreen, BlueGreen: render.BlueGreenSpec{Preview: render.PreviewSpec{Mode: render.PreviewSubdomain}}}}})
	if r.Status != 409 {
		t.Fatalf("preview host taken by another app: got %d %s", r.Status, r.Body)
	}
}

func TestBlueGreenNeedsAnAgentThatReportsSlots(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "dev": true, "0.2.3": false, "v0.3.0": false, "v0.3.1": true, "0.10.0": true, "1.0.0-rc1": true} {
		if agentSupportsSlots(v) != ok {
			t.Errorf("%q: got %v", v, !ok)
		}
	}
}
