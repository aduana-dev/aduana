package api

import (
	"context"
	"testing"
	"time"

	"aduana/backend/internal/render"
)

// An app's CPU and memory are read from the cluster's ClickHouse, averaged and peaked
// across its instances per step, beside what each instance is given.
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
	row := func(appID, metric string, v float64) map[string]any {
		return map[string]any{"ServiceName": appID, "MetricName": metric, "TimeUnix": at.UTC().Format("2006-01-02 15:04:05.000000000"), "Value": v,
			"ResourceAttributes": map[string]string{"k8s.pod.name": "web-abc"}}
	}
	st.insert("otel_metrics_gauge",
		row(app.ID.String(), render.ContainerCPU, 0.1), row(app.ID.String(), render.ContainerCPU, 0.3), // Two instances, in cores
		row(app.ID.String(), render.ContainerMemory, 100<<20), row(app.ID.String(), render.ContainerMemory, 300<<20),
		row(app.ID.String(), "container.cpu.time", 99), // Not one the chart reads
		row(other.ID.String(), render.ContainerCPU, 2),
	)

	var got struct {
		Points []struct {
			T                                    time.Time
			CPUAvg, CPUMax, MemoryAvg, MemoryMax *float64
		}
		CPURequestMillicores *int64
		MemoryLimitBytes     *int64
	}
	admin.must(200, "GET", c.envPath()+"/observability/usage?range=15m&app="+app.ID.String(), nil).json(t, &got)
	if len(got.Points) != 1 {
		t.Fatalf("points: %+v", got.Points)
	}
	p := got.Points[0]
	if !p.T.Equal(at.Truncate(time.Minute)) || *p.CPUAvg != 200 || *p.CPUMax != 300 || *p.MemoryAvg != 200<<20 || *p.MemoryMax != 300<<20 {
		t.Fatalf("point: %v cpu %v/%v memory %v/%v", p.T, *p.CPUAvg, *p.CPUMax, *p.MemoryAvg, *p.MemoryMax)
	}
	if got.CPURequestMillicores == nil || *got.CPURequestMillicores != 250 || got.MemoryLimitBytes == nil || *got.MemoryLimitBytes != 512<<20 {
		t.Fatalf("resources: %v %v", got.CPURequestMillicores, got.MemoryLimitBytes)
	}

	// Never deployed: usage, but nothing to compare it with.
	admin.must(200, "GET", c.envPath()+"/observability/usage?app="+other.ID.String(), nil).json(t, &got)
	if len(got.Points) != 1 || got.CPURequestMillicores != nil {
		t.Fatalf("other: %+v", got)
	}
	admin.must(400, "GET", c.envPath()+"/observability/usage", nil)
}
