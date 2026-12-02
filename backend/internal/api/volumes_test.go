package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	agentv1 "aduana/proto/agent/v1"

	"aduana/backend/internal/render"
)

func volumeSpec(path string, size int32) render.AppSpec {
	return render.AppSpec{Image: "postgres:17", Port: 5432, Deploy: render.DeploySpec{Workload: render.WorkloadStateful},
		Volume: &render.Volume{MountPath: path, SizeGi: size}}
}

func (e *env) latestVolume(path string, admin *client) *render.Volume {
	e.t.Helper()
	var v struct {
		Apps []struct {
			Spec render.AppSpec `json:"spec"`
		} `json:"apps"`
	}
	admin.must(200, "GET", path, nil).json(e.t, &v)
	return v.Apps[0].Spec.Volume
}

func TestVolumesGrowButNeverShrinkAndSurviveRollbacks(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "db", render.AppSpec{Image: "postgres:17", Port: 5432})
	path := c.envPath() + "/apps/" + app.ID.String()
	ack := func() *agentv1.BundlePayload {
		nudge := agent.mustRead().GetRevisionAvailable()
		payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
		agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_ApplyResult{ApplyResult: &agentv1.ApplyResult{
			Scope: nudge.Scope, Revision: nudge.Revision, Ok: true}}})
		return payload
	}
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	ack()
	stateless := *e.deployedRevision(app.ID)

	// A volume needs a stateful app.
	stless := volumeSpec("/var/lib/postgresql", 5)
	stless.Deploy = render.DeploySpec{}
	if r := admin.do("PUT", path, updateAppRequest{stless}); r.Status != 400 || !strings.Contains(string(r.Body), "stateful") {
		t.Fatalf("volume on a stateless app: %d %s", r.Status, r.Body)
	}

	// Attaching names the volume, and later saves without a name keep it.
	admin.must(204, "PUT", path, updateAppRequest{volumeSpec("/var/lib/postgresql", 5)})
	v := e.latestVolume(c.envPath()+"/apps", admin)
	if v == nil || !strings.HasPrefix(v.Name, "data-") {
		t.Fatalf("volume: %+v", v)
	}
	name := v.Name
	admin.must(204, "PUT", path, updateAppRequest{volumeSpec("/data", 5)})
	if v := e.latestVolume(c.envPath()+"/apps", admin); v.Name != name || v.MountPath != "/data" {
		t.Fatalf("renamed volume: %+v, want %s", v, name)
	}
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	payload := ack()
	if !slices.Equal(payload.KeepClaims, []string{app.ID.String() + "/" + name}) || !payload.PruneClaims {
		t.Fatalf("keep claims: %v", payload.KeepClaims)
	}
	if !strings.Contains(string(joined(payload)), `"volumeClaimTemplates"`) {
		t.Fatalf("no claim template: %s", joined(payload))
	}

	// Once deployed it can grow, never shrink.
	if r := admin.do("PUT", path, updateAppRequest{volumeSpec("/data", 2)}); r.Status != 400 || !strings.Contains(string(r.Body), "can grow but not shrink") {
		t.Fatalf("shrink: %d %s", r.Status, r.Body)
	}
	admin.must(204, "PUT", path, updateAppRequest{volumeSpec("/data", 10)})

	// Rolling back to the revision from before the volume would drop its data.
	if r := admin.do("POST", path+"/rollback", rollbackRequest{Revision: stateless}); r.Status != 409 {
		t.Fatalf("rollback to stateless: %d %s", r.Status, r.Body)
	}

	// Usage the agent reports shows on the app, fullest first.
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_StatusUpdate{StatusUpdate: &agentv1.StatusUpdate{Workloads: []*agentv1.WorkloadStatus{{
		AppId: app.ID.String(), Desired: 2, Ready: 2, Updated: 2, Phase: "healthy",
		Volumes: []*agentv1.VolumeUsage{
			{Instance: "db-0", Claim: name + "-db-0", UsedBytes: 1 << 30, CapacityBytes: 5 << 30},
			{Instance: "db-1", Claim: name + "-db-1", UsedBytes: 4 << 30, CapacityBytes: 5 << 30},
		},
	}}}}})
	e.eventually("volume usage stored", func() bool {
		var raw []byte
		_ = e.app.QueryRow(context.Background(), "SELECT volumes FROM workload_status WHERE app_id = $1", app.ID).Scan(&raw)
		return len(raw) > 2
	})
	var list struct {
		Apps []struct {
			Status *appStatus `json:"status"`
		} `json:"apps"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &list)
	if vs := list.Apps[0].Status.Volumes; len(vs) != 2 || vs[0].Instance != "db-1" {
		raw, _ := json.Marshal(vs)
		t.Fatalf("volumes: %s", raw)
	}

	// The same usage reported again adds no history; a change does.
	var history struct {
		Series []usageSeries `json:"series"`
	}
	e.eventually("usage history", func() bool {
		admin.must(200, "GET", path+"/volume/usage?range=1h", nil).json(t, &history)
		return len(history.Series) == 2
	})
	if s := history.Series[1]; s.Instance != "db-1" || s.CapacityBytes != 5<<30 || len(s.Points) != 1 || s.Points[0].UsedBytes != 4<<30 {
		t.Fatalf("history: %+v", history.Series)
	}
	var samples int
	_ = e.app.QueryRow(context.Background(), "SELECT count(*) FROM volume_usage WHERE app_id = $1", app.ID).Scan(&samples)
	if samples != 2 {
		t.Fatalf("samples: %d", samples)
	}
}
