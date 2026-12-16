package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"

	"aduana/backend/migrations"

	"aduana/backend/internal/render"
	agentv1 "aduana/proto/agent/v1"
)

var awsKey = []*agentv1.SecretFinding{{RuleId: "aws-access-key-id", Category: "AWS", Severity: "critical", Title: "AWS Access Key ID", File: "/app/.env", Line: 3}}

func ignoreBody(kind, rule, pkg string, until time.Duration) map[string]any {
	return map[string]any{"kind": kind, "ruleId": rule, "package": pkg, "reason": "Reviewed: not reachable", "expiresAt": time.Now().Add(until)}
}

func TestEachAppHasItsOwnGate(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	image := "ghcr.io/acme/api@sha256:" + strings.Repeat("a", 64)
	c, agent, appPath := gateSetup(t, e, admin, image)
	other := e.createApp(admin, c, "worker", render.AppSpec{Image: image})
	otherPath := c.envPath() + "/apps/" + other.ID.String()
	e.trivyReports(testReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, nil)

	gateOff(admin, appPath)
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	if msg := gateError(t, admin.do("POST", otherPath+"/deploy", map[string]any{})); !strings.Contains(msg, "worker can't deploy") {
		t.Fatalf("message: %s", msg)
	}
}

func TestIgnoredFindingsDontBlockUntilTheyExpire(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	_, agent, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("b", 64))
	e.trivyReports(testReport)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	e.scanAs(agent, awsKey)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))

	ignore := func(kind, rule, pkg string) string {
		var out struct {
			ID string `json:"id"`
		}
		admin.must(201, "POST", appPath+"/security/ignores", ignoreBody(kind, rule, pkg, 7*24*time.Hour)).json(t, &out)
		return out.ID
	}
	vuln := ignore("vulnerability", "CVE-2021-23337", "lodash")
	// The secret still blocks: ignoring a vulnerability doesn't cover it.
	if msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{})); !strings.Contains(msg, "secret") || strings.Contains(msg, "vulnerabilit") {
		t.Fatalf("message: %s", msg)
	}
	secret := ignore("secret", "aws-access-key-id", "/app/.env")

	// The tab marks what's ignored, and the counts leave it out.
	var sec struct {
		Next *struct {
			Scan struct {
				Counts  map[string]int64 `json:"counts"`
				Secrets int64            `json:"secrets"`
				Ignored int64            `json:"ignored"`
			} `json:"scan"`
			Findings []struct {
				Ignore *struct {
					Reason string `json:"reason"`
				} `json:"ignore"`
			} `json:"findings"`
		} `json:"next"`
	}
	admin.must(200, "GET", appPath+"/security", nil).json(t, &sec)
	if sec.Next == nil || sec.Next.Scan.Counts["critical"] != 0 || sec.Next.Scan.Secrets != 0 || sec.Next.Scan.Ignored != 2 {
		t.Fatalf("security: %+v", sec.Next)
	}
	marked := 0
	for _, f := range sec.Next.Findings {
		if f.Ignore != nil && f.Ignore.Reason == "Reviewed: not reachable" {
			marked++
		}
	}
	if marked != 2 {
		t.Fatalf("ignored findings marked: %d", marked)
	}

	// Removing an ignore puts the finding back in front of the gate.
	admin.must(204, "DELETE", appPath+"/security/ignores/"+secret, nil)
	gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{}))
	ignore("secret", "aws-access-key-id", "/app/.env")

	// Ignoring again replaces the active ignore and keeps the old one on record.
	ignore("vulnerability", "CVE-2021-23337", "lodash")
	if n := e.count("SELECT count(*) FROM app_finding_ignores WHERE rule_id = 'CVE-2021-23337' AND ended_at IS NULL"); n != 1 {
		t.Fatalf("active ignores of one finding: %d", n)
	}
	if n := e.count("SELECT count(*) FROM app_finding_ignores WHERE id = $1 AND ended_at IS NOT NULL", vuln); n != 1 {
		t.Fatal("the replaced ignore wasn't ended")
	}

	// Once an ignore expires, the gate counts the finding again, with no one acting.
	if _, err := e.owner.Exec(context.Background(), "UPDATE app_finding_ignores SET expires_at = now() - interval '1 minute' WHERE kind = 'vulnerability' AND ended_at IS NULL"); err != nil {
		t.Fatal(err)
	}
	if msg := gateError(t, admin.do("POST", appPath+"/deploy", map[string]any{})); !strings.Contains(msg, "CVE-2021-23337") {
		t.Fatalf("message: %s", msg)
	}
	var history struct {
		Ignores []struct{ Status string } `json:"ignores"`
	}
	admin.must(200, "GET", appPath+"/security/ignores", nil).json(t, &history)
	statuses := map[string]int{}
	for _, i := range history.Ignores {
		statuses[i.Status]++
	}
	// Removed: the secret's first, and the vulnerability's first, which the second replaced.
	if statuses["active"] != 1 || statuses["expired"] != 1 || statuses["removed"] != 2 {
		t.Fatalf("history: %v", statuses)
	}
	// An expired ignore can't be removed again; it's just on record.
	var expiredID uuid.UUID
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM app_finding_ignores WHERE expires_at < now()").Scan(&expiredID); err != nil {
		t.Fatal(err)
	}
	admin.must(204, "DELETE", appPath+"/security/ignores/"+expiredID.String(), nil)

	ignore("vulnerability", "CVE-2021-23337", "lodash")
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'app.finding.ignore'"); n != 5 {
		t.Fatalf("ignores audited: %d", n)
	}
	if n := e.count("SELECT count(*) FROM audit_events WHERE action = 'app.finding.unignore'"); n != 1 {
		t.Fatalf("removals audited: %d", n)
	}
}

func TestIgnoringNeedsAReasonAShortEndAndItsPermission(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("c", 64))
	ok := ignoreBody("vulnerability", "CVE-1", "openssl", 24*time.Hour)
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for key, val := range ok {
			m[key] = val
		}
		m[k] = v
		return m
	}
	for name, body := range map[string]map[string]any{
		"no reason":   with("reason", "  "),
		"too long":    with("expiresAt", time.Now().Add(32*24*time.Hour)),
		"in the past": with("expiresAt", time.Now().Add(-time.Hour)),
		"bad kind":    with("kind", "license"),
		"no package":  with("package", ""),
	} {
		if r := admin.do("POST", appPath+"/security/ignores", body); r.Status != 400 {
			t.Fatalf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	admin.must(201, "POST", appPath+"/security/ignores", with("expiresAt", time.Now().Add(30*24*time.Hour)))
	dev, devID := e.addUser("dev@test.local")
	e.addTeam(admin, "Devs", []uuid.UUID{c.Project.ID}, devID, "app:read", "app:write", "app:deploy")
	if r := dev.do("POST", appPath+"/security/ignores", ok); r.Status != 403 {
		t.Fatalf("ignored a finding without environment:security: %d", r.Status)
	}
	if r := dev.do("PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": false, "minSeverity": "high", "blockSecrets": false}); r.Status != 403 {
		t.Fatalf("changed the gate without environment:security: %d", r.Status)
	}
	dev.must(200, "GET", appPath+"/security/ignores", nil)

	// The security team reviews ignores across projects on the Analytics page.
	var review struct {
		Ignores []struct{ AppName, Reason, Status string } `json:"ignores"`
	}
	admin.must(200, "GET", "/analytics/security/ignores?status=active", nil).json(t, &review)
	if len(review.Ignores) != 1 || review.Ignores[0].AppName != "api" || review.Ignores[0].Reason != "Reviewed: not reachable" {
		t.Fatalf("review: %+v", review.Ignores)
	}
	admin.must(200, "GET", "/analytics/security/ignores?status=expired", nil).json(t, &review)
	if len(review.Ignores) != 0 {
		t.Fatalf("expired: %+v", review.Ignores)
	}
	if r := admin.do("GET", "/analytics/security/ignores?status=later", nil); r.Status != 400 {
		t.Fatalf("unknown status: %d", r.Status)
	}
	outsider, _ := e.addUser("outsider@test.local")
	outsider.must(200, "GET", "/analytics/security/ignores", nil).json(t, &review)
	if len(review.Ignores) != 0 {
		t.Fatalf("an outsider sees ignores: %+v", review.Ignores)
	}
}

func TestACopiedEnvironmentKeepsItsAppsGatesAndIgnores(t *testing.T) {
	e := newEnv(t, withScanning)
	admin, _ := e.signInAdmin()
	c, _, appPath := gateSetup(t, e, admin, "ghcr.io/acme/api@sha256:"+strings.Repeat("9", 64))
	admin.must(200, "PUT", appPath+"/security-gate", map[string]any{"blockVulnerabilities": true, "minSeverity": "medium", "blockSecrets": false})
	admin.must(201, "POST", appPath+"/security/ignores", ignoreBody("vulnerability", "CVE-1", "openssl", 48*time.Hour))
	var created struct {
		ID uuid.UUID `json:"id"`
	}
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments",
		map[string]any{"name": "qa", "clusterId": c.ID, "copyFrom": c.Env.ID}).json(t, &created)
	var copyID uuid.UUID
	if err := e.app.QueryRow(context.Background(), "SELECT id FROM apps WHERE environment_id = $1", created.ID).Scan(&copyID); err != nil {
		t.Fatal(err)
	}
	var g securityGateView
	copyPath := "/projects/" + c.Project.ID.String() + "/environments/" + created.ID.String() + "/apps/" + copyID.String()
	admin.must(200, "GET", copyPath+"/security-gate", nil).json(t, &g)
	if g.MinSeverity != "medium" || g.BlockSecrets {
		t.Fatalf("copied gate: %+v", g)
	}
	if n := e.count("SELECT count(*) FROM app_finding_ignores WHERE app_id = $1 AND reason = 'Reviewed: not reachable'", copyID); n != 1 {
		t.Fatalf("copied ignores: %d", n)
	}
}

// Each app keeps its environment's gate when the gate moves to apps, with critical raised
// to high. Apps in an environment without settings get the defaults.
func TestEnvironmentGatesMoveToApps(t *testing.T) {
	adminURL := os.Getenv("ADUANA_TEST_ADMIN_URL")
	if adminURL == "" {
		t.Skip("ADUANA_TEST_ADMIN_URL is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "aduana_test_" + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER aduana_owner"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") }()
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("aduana_owner", "aduana_owner_dev")
	u.Path = "/" + name
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 72); err != nil {
		t.Fatal(err)
	}
	one := func(q string, args ...any) string {
		t.Helper()
		var v string
		if err := db.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return v
	}
	cluster := one(`INSERT INTO clusters (name, gateway_class, cluster_issuer) VALUES ('c', 'gc', 'issuer') RETURNING id`)
	project := one(`INSERT INTO projects (name, slug) VALUES ('Shop', 'shop') RETURNING id`)
	env := func(name string) string {
		return one(`INSERT INTO environments (project_id, cluster_id, name, namespace) VALUES ($1, $2, $3, 'shop-' || $3) RETURNING id`, project, cluster, name)
	}
	ppd, prod, dev := env("ppd"), env("prod"), env("dev")
	app := func(env, name string) string {
		return one(`INSERT INTO apps (environment_id, name, latest_revision) VALUES ($1, $2, 1) RETURNING id`, env, name)
	}
	web, api, worker := app(ppd, "web"), app(prod, "api"), app(dev, "worker")
	if _, err := db.ExecContext(ctx, `INSERT INTO environment_security_gates (environment_id, block_vulnerabilities, min_severity, block_secrets)
		VALUES ($1, true, 'critical', true), ($2, false, 'medium', false)`, ppd, prod); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 74); err != nil {
		t.Fatal(err)
	}
	gate := func(app string) string {
		var vulns, secrets bool
		var sev string
		err := db.QueryRowContext(ctx, `SELECT block_vulnerabilities, min_severity, block_secrets FROM app_security_gates WHERE app_id = $1`, app).Scan(&vulns, &sev, &secrets)
		if errors.Is(err, sql.ErrNoRows) {
			return "none"
		} else if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%v %s %v", vulns, sev, secrets)
	}
	if g := gate(web); g != "true high true" {
		t.Fatalf("web: %s", g)
	}
	if g := gate(api); g != "false medium false" {
		t.Fatalf("api: %s", g)
	}
	if g := gate(worker); g != "none" {
		t.Fatalf("worker: %s", g)
	}
}
