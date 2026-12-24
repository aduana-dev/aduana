package api

import (
	"context"
	"strings"
	"testing"

	agentv1 "aduana/proto/agent/v1"
)

// An app's tech comes from the scan of its deployed image, and stays while a newer image
// waits for its own scan.
func TestAppsShowWhatTheirImageRuns(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	ctx := context.Background()
	c, agent, _ := imageAppSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("d", 64))
	e.srv.runTrivy = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "version" {
			return []byte(`{"Version":"0.77.0"}`), nil
		}
		return []byte(`{"Results":[]}`), nil
	}
	check := func(when, want string) {
		t.Helper()
		var canvas struct {
			Apps []struct{ Tech string }
		}
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &canvas)
		if len(canvas.Apps) != 1 || canvas.Apps[0].Tech != want {
			t.Fatalf("%s: canvas apps %+v, want %q", when, canvas.Apps, want)
		}
		var list struct {
			Projects []struct {
				Environments []struct {
					Apps []struct{ Tech string }
				}
			}
		}
		admin.must(200, "GET", "/projects", nil).json(t, &list)
		found := false
		for _, p := range list.Projects {
			for _, env := range p.Environments {
				for _, a := range env.Apps {
					found = true
					if a.Tech != want {
						t.Fatalf("%s: projects page has %q, want %q", when, a.Tech, want)
					}
				}
			}
		}
		if !found {
			t.Fatalf("%s: no apps on the projects page", when)
		}
	}
	check("before a scan", "")

	e.srv.scanTick(ctx)
	p, _ := agent.readScan()
	sbom := `{"bomFormat":"CycloneDX","components":[{"type":"library","name":"laravel/framework","purl":"pkg:composer/laravel/framework@12.0.0"}]}`
	agent.reportScan(&agentv1.ScanResult{ScanId: p.ScanId, Kind: "image", Phase: "succeeded", Report: gzipped(t, sbom)})
	e.waitFor("the SBOM", "SELECT count(*) FROM scans WHERE status = 'pending'")
	e.srv.scanTick(ctx)
	check("after the scan", "laravel")

	// A revision that was saved but never deployed ran something else. It doesn't count, even
	// though its image was scanned for another app.
	if _, err := e.owner.Exec(ctx, `INSERT INTO app_revisions (app_id, number, spec)
		SELECT app_id, number + 1, jsonb_set(spec, '{image}', to_jsonb('ghcr.io/acme/api@sha256:'||repeat('f', 64))) FROM app_revisions`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.owner.Exec(ctx, "INSERT INTO sboms (digest, sbom, package_count, tech) VALUES ('sha256:'||repeat('f', 64), '', 0, 'django')"); err != nil {
		t.Fatal(err)
	}

	// The next deployed image hasn't been scanned: the app keeps its icon.
	if _, err := e.owner.Exec(ctx, `INSERT INTO app_revisions (app_id, number, spec)
		SELECT app_id, number + 1, jsonb_set(spec, '{image}', to_jsonb('ghcr.io/acme/api@sha256:'||repeat('e', 64))) FROM app_revisions ORDER BY number DESC LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.owner.Exec(ctx, "UPDATE apps SET latest_revision = latest_revision + 2, deployed_revision = deployed_revision + 2"); err != nil {
		t.Fatal(err)
	}
	check("while a new image waits", "laravel")

	// Its SBOM arrived but wasn't read yet, then turns out to tell nothing.
	if _, err := e.owner.Exec(ctx, "INSERT INTO sboms (digest, sbom, package_count) VALUES ('sha256:'||repeat('e', 64), '', 0)"); err != nil {
		t.Fatal(err)
	}
	check("before the new SBOM is read", "laravel")
	if _, err := e.owner.Exec(ctx, "UPDATE sboms SET tech = '' WHERE digest = 'sha256:'||repeat('e', 64)"); err != nil {
		t.Fatal(err)
	}
	check("when the new image tells nothing", "")
}
