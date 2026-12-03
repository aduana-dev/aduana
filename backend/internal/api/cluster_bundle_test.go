package api

import (
	"bytes"
	"context"
	"testing"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// A cluster gets a new cluster bundle when aduana starts rendering it differently, as after
// an upgrade, and only then.
func TestClusterBundlesFollowUpgrades(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	settings := render.DefaultTelemetry()
	settings.Enabled = true
	settings.Store = render.TelemetryStore{Address: "http://ch.test:8123", Database: "obs", WriteUser: "w", ReadUser: "r", RetentionDays: 7}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", telemetryRequest{Telemetry: settings, WritePassword: "w-secret", ReadPassword: "r-secret"})

	ctx := context.Background()
	latest := func() int64 {
		t.Helper()
		var rev int64
		if err := e.app.QueryRow(ctx, "SELECT max(revision) FROM bundles WHERE cluster_id = $1 AND scope = $2", c.ID, render.ClusterScope).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	before := latest()

	e.srv.RefreshClusterBundles(ctx)
	if got := latest(); got != before {
		t.Fatalf("nothing changed, but the bundle went from %d to %d", before, got)
	}

	e.srv.cfg.Telemetry.CollectorImage = "otel/opentelemetry-collector-contrib:9.9.9"
	e.srv.RefreshClusterBundles(ctx)
	if got := latest(); got != before+1 {
		t.Fatalf("after an upgrade: revision %d, want %d", got, before+1)
	}
	raw, err := e.srv.q.LatestBundlePayload(ctx, store.LatestBundlePayloadParams{ClusterID: c.ID, Scope: render.ClusterScope})
	if err != nil || !bytes.Contains(raw, []byte("9.9.9")) {
		t.Fatalf("the new bundle lacks the new image: %v", err)
	}
	var actor string
	if err := e.app.QueryRow(ctx, "SELECT actor_type FROM audit_events WHERE action = 'cluster.bundle_refresh' AND target_id = $1", c.ID.String()).Scan(&actor); err != nil || actor != audit.System.Type {
		t.Fatalf("audit: %q %v", actor, err)
	}

	// Once sent, it isn't sent again.
	e.srv.RefreshClusterBundles(ctx)
	if got := latest(); got != before+1 {
		t.Fatalf("sent twice: revision %d", got)
	}
}

// The cluster list says whether the agent applied the bundle that carries the telemetry
// pod, and how that pod is doing as the agent last reported it.
func TestClustersShowTheTelemetryPod(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	settings := render.DefaultTelemetry()
	settings.Enabled = true
	settings.Store = render.TelemetryStore{Address: "http://ch.test:8123", Database: "obs", WriteUser: "w", ReadUser: "r", RetentionDays: 7}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", telemetryRequest{Telemetry: settings, WritePassword: "w-secret", ReadPassword: "r-secret"})

	type listed struct {
		Clusters []struct {
			TelemetryDeploy *bundleState
			TelemetryPod    *telemetryPodView
			TelemetryStatus any `json:"telemetryStatus"`
		}
	}
	get := func() (out listed) {
		admin.must(200, "GET", "/clusters", nil).json(t, &out)
		return out
	}
	got := get().Clusters[0]
	if got.TelemetryDeploy == nil || got.TelemetryDeploy.AppliedAt != nil || got.TelemetryPod != nil {
		t.Fatalf("before the agent: %+v %+v", got.TelemetryDeploy, got.TelemetryPod)
	}

	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_TelemetryStatus{TelemetryStatus: &agentv1.TelemetryStatus{
		Found: true, Desired: 2, Ready: 1, Updated: 2, Available: 1,
		Pods: []*agentv1.TelemetryPod{{Name: "aduana-telemetry-x", Node: "n2", Restarts: 4, Reason: "CrashLoopBackOff", Message: "back-off"}, {Name: "aduana-telemetry-y", Node: "n1", Ready: true}},
	}}})
	e.eventually("telemetry status stored", func() bool { return get().Clusters[0].TelemetryPod != nil })
	p := get().Clusters[0].TelemetryPod
	if !p.Found || p.Desired != 2 || p.Ready != 1 || p.Stale || len(p.Pods) != 2 || p.Pods[0].Reason != "CrashLoopBackOff" || p.Pods[0].Restarts != 4 {
		t.Fatalf("pod: %+v", p)
	}
	if got := get().Clusters[0]; got.TelemetryStatus != nil {
		t.Fatalf("the raw column is sent: %v", got.TelemetryStatus)
	}
}
