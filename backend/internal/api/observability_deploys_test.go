package api

import (
	"context"
	"testing"

	"aduana/backend/internal/render"
)

// The Observability charts mark deployments that rolled something out, in the range, for
// the environment or one app. In-place and pending deployments aren't markers.
func TestObservabilityDeployMarkers(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	api := e.createApp(admin, c, "api", render.AppSpec{Image: "nginx:1"})
	for _, id := range []string{web.ID.String(), api.ID.String()} {
		admin.must(202, "POST", c.envPath()+"/apps/"+id+"/deploy", map[string]any{})
	}
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE deployments SET status = 'applied', created_at = now() - interval '5 minutes', finished_at = now()`)
	exec(`UPDATE deployments SET status = 'failed' WHERE app_id = $1`, api.ID)
	exec(`INSERT INTO deployments (app_id, app_revision, bundle_id, status, created_at, in_place)
		SELECT app_id, app_revision, bundle_id, 'applied', now() - interval '4 minutes', true FROM deployments WHERE app_id = $1`, web.ID)
	exec(`INSERT INTO deployments (app_id, app_revision, bundle_id, status, created_at)
		SELECT app_id, app_revision, bundle_id, 'applied', now() - interval '2 hours' FROM deployments WHERE app_id = $1 AND NOT in_place`, web.ID)

	type resp struct {
		Deployments []deployMarker
	}
	base := c.envPath() + "/observability/deployments"
	var out resp
	admin.must(200, "GET", base+"?range=1h", nil).json(t, &out)
	if len(out.Deployments) != 2 {
		t.Fatalf("environment: %+v", out.Deployments)
	}
	failed := 0
	for _, m := range out.Deployments {
		if m.Failed {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("failed markers: %+v", out.Deployments)
	}
	admin.must(200, "GET", base+"?range=1h&app="+web.ID.String(), nil).json(t, &out)
	if len(out.Deployments) != 1 || out.Deployments[0].AppID != web.ID || out.Deployments[0].Failed {
		t.Fatalf("one app: %+v", out.Deployments)
	}
	admin.must(200, "GET", base+"?range=24h", nil).json(t, &out)
	if len(out.Deployments) != 3 {
		t.Fatalf("a day: %+v", out.Deployments)
	}

	// A later deployment of a changed revision: its diff is against the deployment before.
	admin.must(204, "PUT", c.envPath()+"/apps/"+web.ID.String(), map[string]any{"spec": render.AppSpec{Image: "nginx:2"}})
	exec(`INSERT INTO deployments (app_id, app_revision, bundle_id, status, created_at, triggered_by)
		SELECT app_id, 2, bundle_id, 'applied', now() - interval '3 minutes', (SELECT id FROM users LIMIT 1) FROM deployments WHERE app_id = $1 LIMIT 1`, web.ID)
	admin.must(200, "GET", base+"?range=1h&app="+web.ID.String(), nil).json(t, &out)
	last := out.Deployments[len(out.Deployments)-1]
	if last.Revision != 2 || last.Author == nil || *last.Author == "" {
		t.Fatalf("marker: %+v", last)
	}
	var diff struct {
		Revision     int32
		FromRevision *int32
		Items        []changeItem
	}
	admin.must(200, "GET", c.envPath()+"/apps/"+web.ID.String()+"/deployments/"+last.ID.String()+"/diff", nil).json(t, &diff)
	if diff.Revision != 2 || diff.FromRevision == nil || *diff.FromRevision != 1 || len(diff.Items) != 1 || diff.Items[0].Key != "setting:image" || diff.Items[0].To != "nginx:2" {
		t.Fatalf("diff: %+v", diff)
	}
	admin.must(404, "GET", c.envPath()+"/apps/"+api.ID.String()+"/deployments/"+last.ID.String()+"/diff", nil)

	// The first deployment of an app has nothing before it: everything in it is new.
	exec(`UPDATE deployments SET created_at = now() - interval '10 minutes' WHERE app_id = $1 AND app_revision = 1 AND created_at > now() - interval '30 minutes'`, api.ID)
	var first resp
	admin.must(200, "GET", base+"?range=1h&app="+api.ID.String(), nil).json(t, &first)
	admin.must(200, "GET", c.envPath()+"/apps/"+api.ID.String()+"/deployments/"+first.Deployments[0].ID.String()+"/diff", nil).json(t, &diff)
	if diff.FromRevision != nil || len(diff.Items) == 0 {
		t.Fatalf("first deployment: %+v", diff)
	}
}
