package api

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	agentv1 "aduana/proto/agent/v1"

	"aduana/backend/internal/audit"
)

// Purging is what finally deletes an app's data, so it must wait for the retention to end
// and touch nothing else.
func TestDeletedAppsArePurgedOnlyAfterRetention(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	next := func() *agentv1.BundlePayload {
		t.Helper()
		nudge := agent.mustRead().GetRevisionAvailable()
		payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
		return payload
	}
	purge := func() { e.srv.purgeDeletedApps(audit.WithActor(context.Background(), audit.System)) }
	bundles := func() int { return e.count("SELECT count(*) FROM bundles") }
	age := func(app string, by string) {
		t.Helper()
		if _, err := e.owner.Exec(context.Background(), "UPDATE deleted_apps SET deleted_at = now() - $2::interval WHERE name = $1", app, by); err != nil {
			t.Fatal(err)
		}
	}

	old := e.createApp(admin, c, "old", volumeSpec("/data", 5))
	recent := e.createApp(admin, c, "recent", volumeSpec("/data", 5))
	live := e.createApp(admin, c, "live", volumeSpec("/data", 5))
	admin.must(204, "PUT", c.envPath()+"/apps/"+old.ID.String()+"/secrets/KEY", secretRequest{"value"})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	next()
	admin.must(204, "DELETE", c.envPath()+"/apps/"+old.ID.String(), nil)
	next()
	admin.must(204, "DELETE", c.envPath()+"/apps/"+recent.ID.String(), nil)
	oldClaims, recentClaims := old.ID.String()+"/*", recent.ID.String()+"/*"
	if p := next(); !slices.Contains(p.KeepClaims, oldClaims) || !slices.Contains(p.KeepClaims, recentClaims) {
		t.Fatalf("volumes of restorable apps aren't kept: %v", p.KeepClaims)
	}

	// Just inside the retention, nothing happens.
	age("old", "6 days 23 hours")
	before := bundles()
	purge()
	if n := e.count("SELECT count(*) FROM deleted_apps"); n != 2 || bundles() != before {
		t.Fatalf("purged early: %d deleted apps left, %d new bundles", n, bundles()-before)
	}

	// Past it, only the expired app goes, and its volumes with it.
	age("old", "7 days 1 hour")
	purge()
	p := next()
	if slices.Contains(p.KeepClaims, oldClaims) {
		t.Fatalf("the purged app's volumes are still kept: %v", p.KeepClaims)
	}
	if !slices.Contains(p.KeepClaims, recentClaims) || len(p.KeepClaims) != 2 {
		t.Fatalf("other apps' volumes would be deleted: %v", p.KeepClaims)
	}
	if e.deployedRevision(live.ID) == nil {
		t.Fatal("the live app was touched")
	}
	restore := func(app string) int {
		return admin.do("POST", c.envPath()+"/deleted-apps/"+app+"/restore", nil).Status
	}
	if got := restore(old.ID.String()); got != 409 {
		t.Fatalf("restored a purged app: %d", got)
	}
	if !hasEvent(admin.audit("&action=environment."), "environment.volumes_release", "success") {
		t.Fatal("releasing the volumes was not audited")
	}

	// With nothing expired, another run ships nothing.
	before = bundles()
	purge()
	if bundles() != before {
		t.Fatal("a purge with nothing to do shipped a bundle")
	}
	if got := restore(recent.ID.String()); got != 200 {
		t.Fatalf("the other deleted app can't be restored: %d", got)
	}
}

// The environment may be gone by the time its apps expire.
func TestPurgeWithoutTheEnvironment(t *testing.T) {
	e := newEnv(t)
	if err := e.srv.releaseVolumes(context.Background(), uuid.New(), []string{"gone"}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM bundles"); n != 0 {
		t.Fatalf("%d bundles for a missing environment", n)
	}
}
