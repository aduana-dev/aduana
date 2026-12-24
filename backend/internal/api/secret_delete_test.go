package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

func TestDeletingASecret(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + app.ID.String()
	admin.must(204, "PUT", path+"/secrets/KEEP", secretRequest{"keep-value"})
	admin.must(204, "PUT", path+"/secrets/GONE", secretRequest{"gone-value"})

	latest := func() int {
		return e.count("SELECT latest_revision FROM apps WHERE id = $1", app.ID)
	}
	before := latest()
	if r := admin.do("DELETE", path+"/secrets/MISSING", nil); r.Status != 404 {
		t.Fatalf("deleted a secret that doesn't exist: %d", r.Status)
	}
	if latest() != before {
		t.Fatal("a failed deletion made a revision")
	}

	admin.must(204, "DELETE", path+"/secrets/GONE", nil)
	if latest() != before+1 {
		t.Fatal("the deletion isn't a change to deploy")
	}
	if v := e.secretValues(app.ID); len(v) != 1 || v["KEEP"] != "keep-value" {
		t.Fatalf("secrets left: %v", v)
	}
	var listed struct {
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	admin.must(200, "GET", path+"/secrets", nil).json(t, &listed)
	if len(listed.Secrets) != 1 || listed.Secrets[0].Name != "KEEP" {
		t.Fatalf("listed after the deletion: %+v", listed.Secrets)
	}
	if r := admin.do("DELETE", path+"/secrets/GONE", nil); r.Status != 404 {
		t.Fatalf("deleted a secret twice: %d", r.Status)
	}

	admin.must(202, "POST", path+"/deploy", map[string]any{})
	nudge := agent.mustRead().GetRevisionAvailable()
	_, b := agent.fetch(nudge.Scope, nudge.Revision)
	values := agent.openSecrets(b)
	if len(values) != 1 {
		t.Fatalf("%d values delivered, want 1", len(values))
	}
	for _, v := range values {
		if string(v) != "keep-value" {
			t.Fatal("the wrong secret was delivered")
		}
	}

	events := admin.audit("&action=secret.delete")
	if !hasEvent(events, "secret.delete", "success") || !hasEvent(events, "secret.delete", "failed") {
		t.Fatalf("deletions not audited: %+v", events)
	}
	for _, ev := range events {
		if strings.Contains(string(ev.Changes), "gone-value") {
			t.Fatal("audit leaks the secret's value")
		}
	}
}

func TestDeletingASecretNeedsPermission(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + app.ID.String() + "/secrets/KEY"
	admin.must(204, "PUT", path, secretRequest{"value"})
	writer, id := e.addUser("writer@test.local")
	e.addTeam(admin, "Writers", []uuid.UUID{c.Project.ID}, id, "app:read", "app:write", "secret:write@production")
	if r := writer.do("DELETE", path, nil); r.Status != 403 {
		t.Fatalf("deleted a secret without secret:write here: %d", r.Status)
	}
	if v := e.secretValues(app.ID); v["KEY"] != "value" {
		t.Fatalf("secret changed: %v", v)
	}
}

// deletedSecretSetup has one deployed app with the secret KEY, and an agent. delivered
// reads the next bundle and returns the secret values that came with it.
func deletedSecretSetup(t *testing.T) (e *env, admin *client, c *cluster, app uuid.UUID, path string, delivered func() string) {
	e = newEnv(t)
	admin, _ = e.signInAdmin()
	c = e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	app = e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"}).ID
	path = c.envPath() + "/apps/" + app.String()
	delivered = func() string {
		t.Helper()
		var nudge *agentv1.RevisionAvailable
		for nudge == nil {
			nudge = agent.mustRead().GetRevisionAvailable()
		}
		payload, b := agent.fetch(nudge.Scope, nudge.Revision)
		keys := 0
		for _, ref := range payload.SecretRefs {
			keys += len(ref.Entries)
		}
		if keys == 0 {
			return ""
		}
		var values []string
		for _, v := range agent.openSecrets(b) {
			values = append(values, string(v))
		}
		if len(values) != keys {
			t.Fatalf("%d secrets referenced, %d delivered", keys, len(values))
		}
		slices.Sort(values)
		return strings.Join(values, " ")
	}
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"old"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	if got := delivered(); got != "old" {
		t.Fatalf("first deploy delivered %q", got)
	}
	return e, admin, c, app, path, delivered
}

// Deleting a secret is a change like any other: until it's deployed, the running app keeps
// its value, also when something else in the environment deploys.
func TestADeletedSecretStaysWithTheRunningApp(t *testing.T) {
	e, admin, c, _, path, delivered := deletedSecretSetup(t)
	other := e.createApp(admin, c, "other", render.AppSpec{Image: "nginx:1"})
	// Both ways to delete one behave the same.
	admin.must(204, "PUT", path+"/secrets/SECOND", secretRequest{"second"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	delivered()
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(204, "PATCH", path+"/variables", variablesRequest{Delete: []string{"SECOND"}})

	admin.must(202, "POST", c.envPath()+"/apps/"+other.ID.String()+"/deploy", map[string]any{})
	if got := delivered(); got != "old second" {
		t.Fatalf("another app's deploy delivered %q to the running app", got)
	}
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	if got := delivered(); got != "" {
		t.Fatalf("still delivered after deploying the deletion: %q", got)
	}
}

func TestRollingBackBringsADeletedSecretBack(t *testing.T) {
	e, admin, _, app, path, delivered := deletedSecretSetup(t)
	good := *e.deployedRevision(app)
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"newer"})
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	delivered()

	admin.must(202, "POST", path+"/rollback", rollbackRequest{Revision: good})
	if got := delivered(); got != "old" {
		t.Fatalf("rollback delivered %q", got)
	}
	// It belongs to the app again, so an unrelated change doesn't drop it.
	if v := e.secretValues(app); v["KEY"] != "old" {
		t.Fatalf("secrets after the rollback: %v", v)
	}
	admin.must(204, "PUT", path, updateAppRequest{render.AppSpec{Image: "nginx:2"}})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	if got := delivered(); got != "old" {
		t.Fatalf("the next deploy delivered %q", got)
	}
}

// A new secret may take a deleted one's name. Each revision keeps its own.
func TestASecretCanBeSetAgainAfterDeletingIt(t *testing.T) {
	e, admin, _, app, path, delivered := deletedSecretSetup(t)
	good := *e.deployedRevision(app)
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"new"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	if got := delivered(); got != "new" {
		t.Fatalf("delivered %q", got)
	}
	admin.must(202, "POST", path+"/rollback", rollbackRequest{Revision: good})
	if got := delivered(); got != "old" {
		t.Fatalf("rollback delivered %q", got)
	}
}

func TestDiscardingASecretsDeletionRestoresIt(t *testing.T) {
	e, admin, _, app, path, _ := deletedSecretSetup(t)
	stored := func() int { return e.count("SELECT count(*) FROM secret_versions") }
	restored := func(what string) {
		t.Helper()
		admin.must(204, "POST", path+"/discard", nil)
		if v := e.secretValues(app); len(v) != 1 || v["KEY"] != "old" {
			t.Fatalf("%s: secrets after discarding: %v", what, v)
		}
		if n := stored(); n != 1 {
			t.Fatalf("%s: %d stored values, want only the deployed one", what, n)
		}
	}
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	restored("deleted")

	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"new"})
	restored("set again")

	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(204, "PATCH", path+"/variables", variablesRequest{Set: []variableChange{{Name: "KEY", Value: "plain"}}})
	restored("turned into a variable")

	// A secret that never deployed is erased with the change that added it.
	admin.must(204, "PUT", path+"/secrets/EXTRA", secretRequest{"extra"})
	restored("added")
}

func TestARestoredAppCanStillRollBackToADeletedSecret(t *testing.T) {
	e, admin, c, app, path, delivered := deletedSecretSetup(t)
	good := *e.deployedRevision(app)
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	delivered()
	admin.must(204, "DELETE", path, nil)
	delivered()
	admin.must(200, "POST", c.envPath()+"/deleted-apps/"+app.String()+"/restore", nil)
	if got := delivered(); got != "" {
		t.Fatalf("restoring the app brought the deleted secret back: %q", got)
	}
	if v := e.secretValues(app); len(v) != 0 {
		t.Fatalf("secrets after restoring: %v", v)
	}
	admin.must(202, "POST", path+"/rollback", rollbackRequest{Revision: good})
	if got := delivered(); got != "old" {
		t.Fatalf("rollback delivered %q", got)
	}
}

// Discarding erases what only the discarded revisions used, never what a rollback needs.
func TestDiscardingKeepsSecretsOlderRevisionsUse(t *testing.T) {
	e, admin, _, app, path, delivered := deletedSecretSetup(t)
	good := *e.deployedRevision(app)
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	delivered()
	admin.must(204, "PUT", path+"/secrets/EXTRA", secretRequest{"extra"})
	admin.must(204, "POST", path+"/discard", nil)
	if n := e.count("SELECT count(*) FROM secret_versions"); n != 1 {
		t.Fatalf("%d stored values after discarding, want only KEY's", n)
	}
	admin.must(202, "POST", path+"/rollback", rollbackRequest{Revision: good})
	if got := delivered(); got != "old" {
		t.Fatalf("rollback delivered %q", got)
	}
}

// Discarding a change that replaced a secret with a variable changes a secret, so it needs
// the same permission.
func TestRestoringASecretByDiscardingNeedsPermission(t *testing.T) {
	e, admin, c, app, path, _ := deletedSecretSetup(t)
	writer, id := e.addUser("writer@test.local")
	e.addTeam(admin, "Writers", []uuid.UUID{c.Project.ID}, id, "app:read", "app:write")
	admin.must(204, "DELETE", path+"/secrets/KEY", nil)
	admin.must(204, "PATCH", path+"/variables", variablesRequest{Set: []variableChange{{Name: "KEY", Value: "plain"}}})
	if r := writer.do("POST", path+"/discard", nil); r.Status != 403 {
		t.Fatalf("restored a secret without secret:write: %d", r.Status)
	}
	if v := e.secretValues(app); len(v) != 0 {
		t.Fatalf("secrets after a refused discard: %v", v)
	}
}

// Before deleted secrets were kept, deleting one erased its values. A rollback that needs
// them is refused, and changes nothing.
func TestARollbackIsRefusedWhenItsSecretsAreGone(t *testing.T) {
	e, admin, _, app, path, delivered := deletedSecretSetup(t)
	withOne := *e.deployedRevision(app)
	admin.must(204, "PUT", path+"/secrets/ANOTHER", secretRequest{"another"})
	admin.must(204, "PUT", path+"/secrets/KEPT", secretRequest{"kept"})
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	delivered()
	withAll := *e.deployedRevision(app)
	if _, err := e.app.Exec(context.Background(), "DELETE FROM secrets WHERE app_id = $1 AND name <> 'KEPT'", app); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "DELETE", path+"/secrets/KEPT", nil)
	admin.must(202, "POST", path+"/deploy", map[string]any{})
	delivered()
	current := *e.deployedRevision(app)
	bundles := e.count("SELECT count(*) FROM bundles")

	refused := func(revision int32, names string) {
		t.Helper()
		r := admin.do("POST", path+"/rollback", rollbackRequest{Revision: revision})
		if r.Status != 409 || !strings.Contains(string(r.Body), "are gone ("+names+")") {
			t.Fatalf("rollback to %d: %d %s", revision, r.Status, r.Body)
		}
	}
	refused(withAll, "ANOTHER, KEY")
	refused(withOne, "KEY")
	// A new secret with the same name doesn't stand in for the old one.
	admin.must(204, "PUT", path+"/secrets/KEY", secretRequest{"new"})
	refused(withOne, "KEY")
	admin.must(204, "PUT", strings.TrimSuffix(path, "/apps/"+app.String())+"/approval", approvalSettings{RequireApproval: true})
	refused(withOne, "KEY")

	if *e.deployedRevision(app) != current || e.count("SELECT count(*) FROM bundles") != bundles {
		t.Fatal("a refused rollback deployed something")
	}
	if v := e.secretValues(app); len(v) != 1 || v["KEY"] != "new" {
		t.Fatalf("a refused rollback changed the secrets: %v", v)
	}
	if n := e.count("SELECT count(*) FROM deploy_requests"); n != 0 {
		t.Fatal("a refused rollback asked for approval")
	}
	if !hasEvent(admin.audit("&action=app.rollback"), "app.rollback", "failed") {
		t.Fatal("the refusal was not audited")
	}
}
