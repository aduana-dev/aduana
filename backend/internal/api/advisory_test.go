package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/advisory"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

type advisoryResponse struct {
	Apps []struct {
		AppID   uuid.UUID         `json:"appId"`
		AppName string            `json:"appName"`
		Advice  []advisory.Advice `json:"advice"`
	} `json:"apps"`
}

func (r advisoryResponse) advice(t *testing.T, app, id string) advisory.Advice {
	t.Helper()
	for _, a := range r.Apps {
		if a.AppName != app {
			continue
		}
		for _, adv := range a.Advice {
			if adv.ID == id {
				return adv
			}
		}
	}
	t.Fatalf("no %s advice for %s in %+v", id, app, r)
	return advisory.Advice{}
}

// The advisory reads each deployed app's image from its SBOM and its registry size, and
// says why it can't tell when either is missing.
func TestAdvisory(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	e.allowRegistry(admin, "reg.test")
	d := func(ch string) string { return "sha256:" + strings.Repeat(ch, 64) }
	debian := e.createApp(admin, c, "debian", render.AppSpec{Image: "reg.test/debian@" + d("1")})
	distroless := e.createApp(admin, c, "distroless", render.AppSpec{Image: "reg.test/distroless@" + d("2")})
	fresh := e.createApp(admin, c, "fresh", render.AppSpec{Image: "reg.test/fresh@" + d("3")})
	e.createApp(admin, c, "draft", render.AppSpec{Image: "reg.test/draft@" + d("4")}) // Never deployed

	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []uuid.UUID{debian.ID, distroless.ID, fresh.ID} {
		exec(`UPDATE apps SET deployed_revision = 1 WHERE id = $1`, id)
	}
	sbom := func(os string, pkgs ...string) []byte {
		comps := []string{}
		if os != "" {
			comps = append(comps, `{"type":"operating-system","name":"`+os+`","version":"12.8"}`)
		}
		for _, p := range pkgs {
			comps = append(comps, `{"type":"library","name":"`+p+`","purl":"pkg:deb/debian/`+p+`@1"}`)
		}
		return gzipped(t, `{"bomFormat":"CycloneDX","components":[`+strings.Join(comps, ",")+`]}`)
	}
	exec(`INSERT INTO sboms (digest, sbom, package_count) VALUES ($1, $2, 3), ($3, $4, 1)`,
		d("1"), sbom("debian", "bash", "dash", "sudo"), d("2"), sbom("", "tzdata"))
	exec(`INSERT INTO scans (id, kind, subject, status) VALUES (gen_random_uuid(), 'image', $1, 'scanning')`, d("3"))
	exec(`INSERT INTO image_sizes (image, size_bytes, layers, platform, error) VALUES
		($1, 400 << 20, 9, 'linux/amd64', ''), ($2, 12 << 20, 2, 'linux/amd64', ''), ($3, NULL, 0, '', 'unauthorized')`,
		"reg.test/debian@"+d("1"), "reg.test/distroless@"+d("2"), "reg.test/fresh@"+d("3"))

	var got advisoryResponse
	admin.must(200, "GET", c.envPath()+"/advisory", nil).json(t, &got)
	if len(got.Apps) != 3 {
		t.Fatalf("apps: %+v", got.Apps)
	}
	for _, want := range []struct {
		app, id  string
		status   advisory.Status
		severity string
	}{
		{"debian", "no-shell", advisory.Fail, advisory.High},
		{"debian", "no-sudo", advisory.Fail, advisory.Medium},
		{"debian", "image-size", advisory.Fail, advisory.Medium},
		{"distroless", "no-shell", advisory.Pass, ""},
		{"distroless", "no-sudo", advisory.Pass, ""},
		{"distroless", "image-size", advisory.Pass, ""},
		{"fresh", "no-shell", advisory.Unknown, ""},
		{"fresh", "image-size", advisory.Unknown, ""},
		{"debian", "json-logs", advisory.Unknown, ""},
	} {
		a := got.advice(t, want.app, want.id)
		if a.Status != want.status || a.Severity != want.severity {
			t.Errorf("%s %s: %s/%s, want %s/%s (%s)", want.app, want.id, a.Status, a.Severity, want.status, want.severity, a.Summary)
		}
	}
	if s := got.advice(t, "fresh", "no-shell").Summary; !strings.Contains(s, "being checked") {
		t.Errorf("fresh: %q", s)
	}
	if s := got.advice(t, "fresh", "image-size").Summary; !strings.Contains(s, "can't be shown right now") {
		t.Errorf("fresh size: %q", s)
	}
	if s := got.advice(t, "debian", "json-logs").Summary; !strings.Contains(s, "Log collection is off") {
		t.Errorf("logs: %q", s)
	}

	// One app.
	admin.must(200, "GET", c.envPath()+"/advisory?app="+distroless.ID.String(), nil).json(t, &got)
	if len(got.Apps) != 1 || got.Apps[0].AppID != distroless.ID {
		t.Fatalf("one app: %+v", got.Apps)
	}
	admin.must(400, "GET", c.envPath()+"/advisory?app=nope", nil)
	admin.must(404, "GET", c.envPath()+"/advisory?app="+uuid.NewString(), nil)

	// Reading apps is enough to see the advisory, but not to learn how an app logs.
	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Shop team", []uuid.UUID{c.Project.ID}, devID, "app:read")
	dev.must(200, "GET", c.envPath()+"/advisory", nil).json(t, &got)
	if s := got.advice(t, "debian", "json-logs").Summary; !strings.Contains(s, "needs permission") {
		t.Errorf("dev logs: %q", s)
	}
	stranger, _ := e.addUser("stranger@test.local")
	stranger.must(404, "GET", c.envPath()+"/advisory", nil)

	// Analytics runs the same checks over every deployed app the caller can see.
	var all struct {
		Apps []struct {
			ProjectID   uuid.UUID         `json:"projectId"`
			ProjectName string            `json:"projectName"`
			AppName     string            `json:"appName"`
			Advice      []advisory.Advice `json:"advice"`
		} `json:"apps"`
	}
	admin.must(200, "GET", "/analytics/advisory", nil).json(t, &all)
	if len(all.Apps) != 3 || all.Apps[0].AppName != "debian" || all.Apps[0].ProjectID != c.Project.ID || len(all.Apps[0].Advice) == 0 {
		t.Fatalf("analytics: %+v", all.Apps)
	}
	admin.must(200, "GET", "/analytics/advisory?project="+c.Project.ID.String(), nil).json(t, &all)
	if len(all.Apps) != 3 {
		t.Fatalf("analytics for the project: %+v", all.Apps)
	}
	admin.must(404, "GET", "/analytics/advisory?project="+uuid.NewString(), nil)
	dev.must(200, "GET", "/analytics/advisory", nil).json(t, &all)
	if len(all.Apps) != 3 {
		t.Fatalf("dev analytics: %+v", all.Apps)
	}
	stranger.must(200, "GET", "/analytics/advisory", nil).json(t, &all)
	if len(all.Apps) != 0 {
		t.Fatalf("stranger analytics: %+v", all.Apps)
	}
}

// The log check reads the shape of each app's newest lines from the cluster's ClickHouse,
// through its agent.
func TestAdvisoryReadsHowAppsLog(t *testing.T) {
	st := newTestStore(t)
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	structured := e.createApp(admin, c, "structured", render.AppSpec{Image: "nginx:1"})
	plain := e.createApp(admin, c, "plain", render.AppSpec{Image: "nginx:1"})
	levelless := e.createApp(admin, c, "levelless", render.AppSpec{Image: "nginx:1"})
	quiet := e.createApp(admin, c, "quiet", render.AppSpec{Image: "nginx:1"})
	for _, a := range []store.App{structured, plain, levelless, quiet} {
		if _, err := e.owner.Exec(context.Background(), `UPDATE apps SET deployed_revision = 1 WHERE id = $1`, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	admin.must(204, "PUT", "/clusters/"+c.ID.String()+"/telemetry", st.settings())

	// Without an agent the cluster can't be asked, and the advice says so.
	var got advisoryResponse
	admin.must(200, "GET", c.envPath()+"/advisory", nil).json(t, &got)
	if s := got.advice(t, "plain", "json-logs").Summary; !strings.Contains(s, "can't be checked right now") {
		t.Fatalf("without an agent: %q", s)
	}
	e.connectAgent(c).serveQueries(st)

	at := time.Now().Add(-time.Hour)
	rows := []map[string]any{
		logRow(structured.ID.String(), at, "info", `{"level":"info","msg":"started"}`),
		logRow(structured.ID.String(), at, "error", ` {"level":"error","msg":"failed"}`),
		logRow(plain.ID.String(), at, "info", "INFO started"),
		logRow(plain.ID.String(), at, "", `["an array isn't an object"]`),
		logRow(levelless.ID.String(), at, "", `{"msg":"started"}`),
		logRow(levelless.ID.String(), at, "", `{"msg":"stopped"}`),
		logRow(quiet.ID.String(), at.Add(-48*time.Hour), "info", `{"level":"info","msg":"old"}`), // Outside the window
	}
	st.insert("otel_logs", rows...)

	admin.must(200, "GET", c.envPath()+"/advisory", nil).json(t, &got)
	for _, want := range []struct {
		app      string
		status   advisory.Status
		severity string
	}{
		{"structured", advisory.Pass, ""},
		{"plain", advisory.Fail, advisory.Medium},
		{"levelless", advisory.Fail, advisory.Low},
		{"quiet", advisory.Unknown, ""},
	} {
		a := got.advice(t, want.app, "json-logs")
		if a.Status != want.status || a.Severity != want.severity {
			t.Errorf("%s: %s/%s (%s)", want.app, a.Status, a.Severity, a.Summary)
		}
	}
}
