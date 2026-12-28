package api

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// usageRow is one reading of an instance's CPU or memory.
func usageRow(app uuid.UUID, pod, metric string, at time.Time, v float64) map[string]any {
	return map[string]any{"ServiceName": app.String(), "MetricName": metric, "TimeUnix": at.UTC().Format("2006-01-02 15:04:05.000000000"), "Value": v,
		"ResourceAttributes": map[string]string{"k8s.pod.name": pod}}
}

// trafficRow is the bytes an instance moved in one direction since the reading before.
func trafficRow(app uuid.UUID, pod, direction string, at time.Time, v float64) map[string]any {
	row := usageRow(app, pod, render.PodNetwork, at, v)
	row["Attributes"] = map[string]string{"direction": direction, "interface": "eth0"}
	return row
}

type usageResponse struct {
	To     time.Time
	Points []struct {
		T                                 time.Time
		CPUTotal, CPUAvg, CPUMax          *float64
		MemoryTotal, MemoryAvg, MemoryMax *float64
		NetworkIn, NetworkOut             *float64
	}
	CPURequestMillicores *int64
	MemoryLimitBytes     *int64
	Unavailable          []struct{ EnvironmentName string }
}

func is(p *float64, want float64) bool { return p != nil && *p > want-0.001 && *p < want+0.001 }

// What apps use is read from the cluster's ClickHouse per step: one app's average and
// busiest instance beside what each instance is given, and totals over any number of apps.
func TestObservabilityUsage(t *testing.T) {
	st := newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Resources: render.Resources{CPU: "250m", Memory: "512Mi"}})
	other := e.createApp(admin, c, "worker", render.AppSpec{Image: "nginx:1"})
	if _, err := e.owner.Exec(context.Background(), `UPDATE apps SET deployed_revision = 1 WHERE id = $1`, app.ID); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())
	e.connectAgent(c).serveQueries(st)

	at := time.Now().Add(-5 * time.Minute).Truncate(time.Minute).Add(10 * time.Second)
	st.insert("otel_metrics_gauge",
		usageRow(app.ID, "web-a", render.ContainerCPU, at, 0.1), usageRow(app.ID, "web-b", render.ContainerCPU, at, 0.3), // Two instances, in cores
		usageRow(app.ID, "web-a", render.ContainerMemory, at, 100<<20), usageRow(app.ID, "web-b", render.ContainerMemory, at, 300<<20),
		usageRow(app.ID, "web-a", "container.cpu.time", at, 99), // Not one the chart reads
		usageRow(other.ID, "worker-a", render.ContainerCPU, at, 2),
		usageRow(uuid.New(), "stranger", render.ContainerCPU, at, 50), // Another environment's app on the same cluster
		usageRow(app.ID, "web-a", render.ContainerCPU, time.Now(), 9), // Its minute isn't over, so other nodes may not have reported
	)
	st.insert("otel_metrics_sum",
		trafficRow(app.ID, "web-a", "receive", at, 6000), trafficRow(app.ID, "web-b", "receive", at, 12000),
		trafficRow(app.ID, "web-a", "transmit", at, 600),
		trafficRow(other.ID, "worker-a", "transmit", at, 1200),
	)

	read := func(query string) usageResponse {
		t.Helper()
		var got usageResponse
		admin.must(200, "GET", c.envPath()+"/observability/usage?range=15m"+query, nil).json(t, &got)
		if len(got.Points) != 1 || !got.Points[0].T.Equal(at.Truncate(time.Minute)) {
			t.Fatalf("usage%s: want one settled point: %+v", query, got.Points)
		}
		return got
	}
	got := read("&app=" + app.ID.String())
	p := got.Points[0]
	if !is(p.CPUAvg, 200) || !is(p.CPUMax, 300) || !is(p.CPUTotal, 400) || !is(p.MemoryAvg, 200<<20) || !is(p.MemoryMax, 300<<20) || !is(p.MemoryTotal, 400<<20) {
		t.Fatalf("CPU and memory: %+v", p)
	}
	if !is(p.NetworkIn, 300) || !is(p.NetworkOut, 10) {
		t.Fatalf("network, in bytes per second: %v %v", p.NetworkIn, p.NetworkOut)
	}
	if got.CPURequestMillicores == nil || *got.CPURequestMillicores != 250 || got.MemoryLimitBytes == nil || *got.MemoryLimitBytes != 512<<20 {
		t.Fatalf("resources: %v %v", got.CPURequestMillicores, got.MemoryLimitBytes)
	}

	// Never deployed: usage, but nothing to compare it with.
	if got = read("&app=" + other.ID.String()); got.CPURequestMillicores != nil {
		t.Fatalf("other: %+v", got)
	}

	// Every app of the environment, and nobody else's.
	got = read("")
	if p = got.Points[0]; !is(p.CPUTotal, 2400) || !is(p.MemoryTotal, 400<<20) || !is(p.NetworkIn, 300) || !is(p.NetworkOut, 30) || got.CPURequestMillicores != nil {
		t.Fatalf("the environment: %+v", p)
	}
}

// A step wider than a minute shows its minutes' mean: an instance replaced by another during
// the step isn't counted on top of it.
func TestObservabilityUsageOverARollout(t *testing.T) {
	st := newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())
	e.connectAgent(c).serveQueries(st)

	step := time.Now().Add(-time.Hour).Truncate(15 * time.Minute)
	for i, pod := range []string{"old", "old", "new", "new"} {
		at := step.Add(time.Duration(i) * time.Minute)
		st.insert("otel_metrics_gauge", usageRow(app.ID, pod, render.ContainerCPU, at, 0.5))
		st.insert("otel_metrics_sum", trafficRow(app.ID, pod, "receive", at, 600))
	}
	var got usageResponse
	admin.must(200, "GET", c.envPath()+"/observability/usage?range=24h", nil).json(t, &got)
	if len(got.Points) != 1 || !is(got.Points[0].CPUTotal, 500) || !is(got.Points[0].NetworkIn, 10) {
		t.Fatalf("points: %+v", got.Points)
	}
}

// Across projects, usage is added up over the clusters that answer, and only over the apps
// the caller may read.
func TestObservabilityUsageAcrossClusters(t *testing.T) {
	one, two := newTestStore(t), newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Resources: render.Resources{CPU: "250m", Memory: "512Mi"}})
	if _, err := e.owner.Exec(context.Background(), `UPDATE apps SET deployed_revision = 1 WHERE id = $1`, app.ID); err != nil {
		t.Fatal(err)
	}
	newCluster := func(name string) *cluster {
		var created struct {
			Cluster         clusterView `json:"cluster"`
			InstallManifest string      `json:"installManifest"`
		}
		admin.must(201, "POST", "/clusters", createClusterRequest{
			Name: name, BaseDomain: name + ".test", GatewayClass: "gc", GatewayNamespace: "gw-system", ClusterIssuer: "issuer",
		}).json(t, &created)
		return &cluster{ID: created.Cluster.ID, Token: tokenFrom(t, created.InstallManifest)}
	}
	second, lost := newCluster("second"), newCluster("lost")
	var billing store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Billing"}).json(t, &billing)
	newEnvApp := func(name string, cl *cluster) store.App {
		var en store.Environment
		var a store.App
		admin.must(201, "POST", "/projects/"+billing.ID.String()+"/environments", createEnvironmentRequest{Name: name, ClusterID: cl.ID}).json(t, &en)
		admin.must(201, "POST", "/projects/"+billing.ID.String()+"/environments/"+en.ID.String()+"/apps", createAppRequest{Name: "api", Spec: render.AppSpec{Image: "nginx:1"}}).json(t, &a)
		return a
	}
	billed := newEnvApp("test", second)
	newEnvApp("gone", lost)
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", one.settings())
	admin.must(204, "PUT", "/clusters/"+second.ID.String()+"/telemetry", two.settings())
	admin.must(204, "PUT", "/clusters/"+lost.ID.String()+"/telemetry", two.settings())
	e.connectAgent(c).serveQueries(one)
	e.connectAgent(second).serveQueries(two)

	at := time.Now().Add(-5 * time.Minute).Truncate(time.Minute).Add(10 * time.Second)
	one.insert("otel_metrics_gauge", usageRow(app.ID, "web-a", render.ContainerCPU, at, 0.1))
	one.insert("otel_metrics_sum", trafficRow(app.ID, "web-a", "receive", at, 600))
	two.insert("otel_metrics_gauge", usageRow(billed.ID, "api-a", render.ContainerCPU, at, 0.4))
	two.insert("otel_metrics_sum", trafficRow(billed.ID, "api-a", "receive", at, 1200))

	read := func(c *client, query string) usageResponse {
		t.Helper()
		var got usageResponse
		c.must(200, "GET", "/observability/usage?range=15m"+query, nil).json(t, &got)
		if len(got.Points) != 1 {
			t.Fatalf("usage%s: %+v", query, got)
		}
		return got
	}
	all := read(admin, "")
	if p := all.Points[0]; !is(p.CPUTotal, 500) || !is(p.CPUMax, 400) || p.CPUAvg != nil || !is(p.NetworkIn, 30) {
		t.Fatalf("both clusters: %+v", p)
	}
	if len(all.Unavailable) != 1 || all.Unavailable[0].EnvironmentName != "gone" {
		t.Fatalf("unavailable: %+v", all.Unavailable)
	}
	// One app reads as it does in its own environment.
	if got := read(admin, "&app="+app.ID.String()); !is(got.Points[0].CPUAvg, 100) || got.CPURequestMillicores == nil || *got.CPURequestMillicores != 250 {
		t.Fatalf("one app: %+v", got)
	}

	_, devID := e.signIn("dev@test.local", "user")
	e.addTeam(admin, "Billing team", []uuid.UUID{billing.ID}, devID, "app:observability")
	member, _ := e.signIn("dev@test.local", "user")
	if got := read(member, ""); !is(got.Points[0].CPUTotal, 400) {
		t.Fatalf("the member's usage: %+v", got.Points)
	}
	member.must(404, "GET", "/observability/usage?app="+app.ID.String(), nil)
}
