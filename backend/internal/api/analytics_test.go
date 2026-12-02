package api

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Analytics sums up only the projects and environments the caller can see, counts a
// build once per image it shipped, and fills every day of the chart.
func TestAnalytics(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.allowRegistry(admin, "reg.test")
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "reg.test/web@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	api := e.createApp(admin, c, "api", render.AppSpec{Image: "nginx:1"})
	otherEnv := e.createProjectEnv(admin, c, "Other")
	var hidden store.App
	admin.must(201, "POST", otherEnv+"/apps", createAppRequest{Name: "hidden", Spec: render.AppSpec{Image: "nginx:1"}}).json(t, &hidden)
	never := e.createApp(admin, c, "never", render.AppSpec{Image: "nginx:1"}) // Never deployed

	for _, p := range []string{c.envPath() + "/apps/" + web.ID.String(), c.envPath() + "/apps/" + api.ID.String(), otherEnv + "/apps/" + hidden.ID.String()} {
		admin.must(202, "POST", p+"/deploy", map[string]any{})
	}
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Every deploy applied in 10s. web's image came from a 50s build, then web was
	// redeployed as is, and a deploy of api failed.
	exec(`UPDATE deployments SET status = 'applied', created_at = now() - interval '100 seconds', finished_at = now() - interval '90 seconds'`)
	exec(`UPDATE apps SET deployed_revision = 1 WHERE id <> $1`, never.ID)
	exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, status, image, image_digest, created_at, dispatched_at, finished_at)
		VALUES ($1, $2, 'abc', 'succeeded', 'reg.test/web', 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', now() - interval '300 seconds', now() - interval '200 seconds', now() - interval '150 seconds')`, web.ID, c.ID)
	exec(`INSERT INTO builds (app_id, cluster_id, commit_sha, status, image, finished_at) VALUES
		($1, $2, 'def', 'failed', 'reg.test/web', now()), ($1, $2, 'ghi', 'skipped', 'reg.test/web', now()),
		($3, $2, 'jkl', 'succeeded', 'reg.test/hidden', now())`, web.ID, c.ID, hidden.ID)
	exec(`INSERT INTO deployments (app_id, app_revision, bundle_id, status, created_at, finished_at)
		SELECT app_id, app_revision, bundle_id, 'applied', now() - interval '50 seconds', now() - interval '40 seconds' FROM deployments WHERE app_id = $1`, web.ID)
	exec(`INSERT INTO deployments (app_id, app_revision, bundle_id, status, created_at, finished_at)
		SELECT app_id, app_revision, bundle_id, 'failed', now() - interval '30 seconds', now() - interval '20 seconds' FROM deployments WHERE app_id = $1`, api.ID)
	for id, phase := range map[uuid.UUID]string{web.ID: "healthy", api.ID: "degraded", hidden.ID: "healthy"} {
		exec(`INSERT INTO workload_status (app_id, desired, ready, updated, restarts, phase) VALUES ($1, 1, 1, 1, 0, $2)`, id, phase)
	}

	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Shop team", []uuid.UUID{c.Project.ID}, devID, "app:read", "app:write")
	dev.must(204, "PUT", c.envPath()+"/apps/"+api.ID.String(), map[string]any{"spec": render.AppSpec{Image: "nginx:2"}})

	var stats analyticsStats
	admin.must(200, "GET", "/analytics/stats", nil).json(t, &stats)
	if stats.Projects != 2 || stats.Services != (analyticsServices{Online: 2, Total: 3}) || stats.DeployTime.Deploys != 4 {
		t.Fatalf("admin stats: %+v", stats)
	}
	dev.must(200, "GET", "/analytics/stats", nil).json(t, &stats)
	dt := stats.DeployTime
	if stats.Projects != 1 || stats.Services != (analyticsServices{Online: 1, Total: 2}) || dt.Deploys != 3 || dt.Builds != 1 {
		t.Fatalf("dev stats: %+v", stats)
	}
	if stats.Builds != (analyticsBuilds{Succeeded: 1, Failed: 1}) {
		t.Fatalf("dev builds: %+v", stats.Builds)
	}
	near := func(p *float64, want float64) bool { return p != nil && math.Abs(*p-want) < 0.5 }
	if !near(dt.AvgApplySeconds, 10) || !near(dt.AvgBuildSeconds, 50) || !near(dt.AvgSeconds, 80.0/3) {
		t.Fatalf("dev deploy time: apply %v build %v total %v", *dt.AvgApplySeconds, dt.AvgBuildSeconds, dt.AvgSeconds)
	}

	var chart struct {
		Days []analyticsDay `json:"days"`
	}
	sum := func(c *client, query string) (total, failed int64) {
		t.Helper()
		c.must(200, "GET", "/analytics/deployments"+query, nil).json(t, &chart)
		for _, d := range chart.Days {
			total, failed = total+d.Total, failed+d.Failed
		}
		return
	}
	if total, failed := sum(admin, "?tz=UTC"); total != 5 || failed != 1 || len(chart.Days) != 7 {
		t.Fatalf("admin chart: %d %d %+v", total, failed, chart.Days)
	}
	if total, _ := sum(dev, "?days=30&tz=Europe/Madrid"); total != 4 || len(chart.Days) != 30 {
		t.Fatalf("dev chart: %d %+v", total, chart.Days)
	}
	otherID := strings.Split(otherEnv, "/")[2]
	dev.must(404, "GET", "/analytics/deployments?project="+otherID, nil)
	dev.must(400, "GET", "/analytics/deployments?tz=Mars/Base", nil)

	var activity struct {
		Events []analyticsActivityItem `json:"events"`
	}
	dev.must(200, "GET", "/analytics/activity", nil).json(t, &activity)
	if len(activity.Events) == 0 {
		t.Fatal("dev sees no activity")
	}
	for _, ev := range activity.Events {
		if ev.ProjectID != c.Project.ID || ev.ProjectName != "Shop" {
			t.Fatalf("dev sees another project's activity: %+v", ev)
		}
	}
	dev.must(200, "GET", "/analytics/activity?app="+web.ID.String(), nil).json(t, &activity)
	for _, ev := range activity.Events {
		if ev.TargetID != web.ID.String() {
			t.Fatalf("app filter let through %+v", ev)
		}
	}
	dev.must(200, "GET", "/analytics/activity?actor="+devID.String(), nil).json(t, &activity)
	if len(activity.Events) != 1 || activity.Events[0].Action != "app.update" || activity.Events[0].TargetName != "api" {
		t.Fatalf("actor filter: %+v", activity.Events)
	}
	admin.must(200, "GET", "/analytics/activity?project="+otherID, nil).json(t, &activity)
	if len(activity.Events) == 0 || activity.Events[0].ProjectName != "Other" {
		t.Fatalf("admin project filter: %+v", activity.Events)
	}
	dev.must(404, "GET", "/analytics/activity?project="+otherID, nil)
}

// Security analytics count deployed services by what their image's scan found, count each
// image's findings once, and leave out projects the caller can't see.
func TestSecurityAnalytics(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	d := func(ch string) string { return "sha256:" + strings.Repeat(ch, 64) }
	e.allowRegistry(admin, "reg.test")
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "reg.test/shop@" + d("1")})
	api := e.createApp(admin, c, "api", render.AppSpec{Image: "reg.test/shop@" + d("1")}) // Same image as web
	worker := e.createApp(admin, c, "worker", render.AppSpec{Image: "reg.test/worker@" + d("2")})
	fresh := e.createApp(admin, c, "fresh", render.AppSpec{Image: "reg.test/fresh@" + d("4")}) // Not scanned yet
	e.createApp(admin, c, "draft", render.AppSpec{Image: "reg.test/draft@" + d("5")})          // Never deployed
	otherEnv := e.createProjectEnv(admin, c, "Other")
	var hidden store.App
	admin.must(201, "POST", otherEnv+"/apps", createAppRequest{Name: "hidden", Spec: render.AppSpec{Image: "reg.test/hidden@" + d("3")}}).json(t, &hidden)

	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uuid.UUID{web.ID, api.ID, worker.ID, fresh.ID, hidden.ID} {
		exec(`UPDATE apps SET deployed_revision = 1 WHERE id = $1`, id)
	}
	for _, digest := range []string{d("1"), d("2"), d("3")} {
		exec(`INSERT INTO scans (id, kind, subject, status, finished_at) VALUES (gen_random_uuid(), 'image', $1, 'succeeded', now())`, digest)
	}
	exec(`INSERT INTO findings (subject, kind, rule_id, package, installed, fixed, severity) VALUES
		($1, 'vulnerability', 'CVE-1', 'openssl', '3.0', '3.1', 'critical'),
		($1, 'vulnerability', 'CVE-2', 'curl', '8.0', '', 'high'),
		($2, 'vulnerability', 'CVE-2', 'curl', '8.0', '8.1', 'high'),
		($2, 'vulnerability', 'CVE-3', 'zlib', '1.2', '', 'medium'),
		($3, 'vulnerability', 'CVE-9', 'secret-lib', '1.0', '1.1', 'critical')`, d("1"), d("2"), d("3"))
	exec(`INSERT INTO findings (subject, kind, rule_id, package, installed, severity) VALUES
		($1, 'secret', 'aws-key', '/app/.env', '3', 'critical'),
		($2, 'secret', 'token', '/srv/key', '1', 'high')`, d("2"), d("3"))
	exec(`INSERT INTO findings (subject, kind, rule_id, package, installed, severity, resolved_at) VALUES
		($1, 'vulnerability', 'CVE-OLD', 'old', '1', 'critical', now())`, d("1"))

	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Shop team", []uuid.UUID{c.Project.ID}, devID, "app:read")

	var sec analyticsSecurity
	dev.must(200, "GET", "/analytics/security", nil).json(t, &sec)
	if s := sec.Services; s.Deployed != 4 || s.Scanned != 3 || s.WithCritical != 2 || s.WithHigh != 1 {
		t.Fatalf("services: %+v", s)
	}
	v := sec.Vulnerabilities
	if v.Images != 2 || v.Counts["critical"] != 1 || v.Counts["high"] != 2 || v.Counts["medium"] != 1 || v.Fixable != 2 {
		t.Fatalf("vulnerabilities: %+v", v)
	}
	if sec.Secrets.Total != 1 || sec.Secrets.Images != 1 || sec.Services.WithSecrets != 1 || sec.TopServices[0].AppName == "worker" {
		t.Fatalf("secrets: %+v %+v", sec.Secrets, sec.Services)
	}
	if len(sec.TopServices) != 3 || sec.TopServices[2].AppName != "worker" || sec.TopServices[0].ProjectName != "Shop" {
		t.Fatalf("top services: %+v", sec.TopServices)
	}
	if len(sec.TopFindings) != 3 || sec.TopFindings[0].RuleID != "CVE-1" || sec.TopFindings[0].Services != 2 ||
		sec.TopFindings[1].RuleID != "CVE-2" || sec.TopFindings[1].Services != 3 || !sec.TopFindings[1].Fixable {
		t.Fatalf("top findings: %+v", sec.TopFindings)
	}
	for _, f := range sec.TopFindings {
		if f.RuleID == "CVE-9" || f.RuleID == "CVE-OLD" {
			t.Fatalf("dev sees %s", f.RuleID)
		}
	}

	admin.must(200, "GET", "/analytics/security", nil).json(t, &sec)
	if sec.Services.Deployed != 5 || sec.Services.WithCritical != 3 || sec.Vulnerabilities.Images != 3 {
		t.Fatalf("admin: %+v %+v", sec.Services, sec.Vulnerabilities)
	}
	otherID := strings.Split(otherEnv, "/")[2]
	admin.must(200, "GET", "/analytics/security?project="+otherID, nil).json(t, &sec)
	if sec.Services.Deployed != 1 || len(sec.TopServices) != 1 || sec.TopServices[0].AppName != "hidden" {
		t.Fatalf("project filter: %+v", sec.TopServices)
	}
	dev.must(404, "GET", "/analytics/security?project="+otherID, nil)
}
