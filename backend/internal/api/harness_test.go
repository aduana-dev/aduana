package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/config"
	"aduana/backend/internal/secretstore"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
	"aduana/backend/migrations"
)

const adminEmail = "admin@test.local"

// testRoleGroups is the role mapping every test server starts with.
var testRoleGroups = map[string][]string{"admin": {"admins"}, "platform": {"sre"}, "user": {"everyone"}}

type env struct {
	t      *testing.T
	srv    *Server
	http   *httptest.Server
	rec    *audit.Recorder
	jobs   *audit.Jobs
	app    *pgxpool.Pool
	owner  *pgxpool.Pool
	super  *pgx.Conn
	dbName string
}

// templateDatabase is the migrated database that every test's database is cloned from.
// Running the migrations takes much longer than cloning their result, so they run once
// per test binary, not once per test.
var templateDatabase struct {
	once sync.Once
	name string
	err  error
}

// templateDB returns the name of the template database, creating and migrating it as the
// owner role on first use. Nothing stays connected to it afterwards: Postgres only clones
// a database that has no sessions.
func templateDB(ctx context.Context, admin *pgx.Conn, ownerURL func(db string) string) (string, error) {
	templateDatabase.once.Do(func() {
		suffix := make([]byte, 6)
		_, _ = rand.Read(suffix)
		name := "aduana_test_tmpl_" + hex.EncodeToString(suffix)
		if _, templateDatabase.err = admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER aduana_owner"); templateDatabase.err != nil {
			return
		}
		templateDatabase.name = name
		db, err := sql.Open("pgx", ownerURL(name))
		if err != nil {
			templateDatabase.err = err
			return
		}
		defer db.Close()
		provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
		if err != nil {
			templateDatabase.err = err
			return
		}
		_, templateDatabase.err = provider.Up(ctx)
	})
	return templateDatabase.name, templateDatabase.err
}

// TestMain drops the template database once the tests have run.
func TestMain(m *testing.M) {
	code := m.Run()
	if templateDatabase.name != "" {
		ctx := context.Background()
		if admin, err := pgx.Connect(ctx, os.Getenv("ADUANA_TEST_ADMIN_URL")); err == nil {
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+templateDatabase.name+" WITH (FORCE)")
			admin.Close(ctx)
		}
	}
	os.Exit(code)
}

// newEnv clones the template into a private database, which the owner role migrated, and
// connects as the app role, exactly as production does.
func newEnv(t *testing.T, mutate ...func(*config.Config)) *env {
	t.Helper()
	adminURL := os.Getenv("ADUANA_TEST_ADMIN_URL")
	if adminURL == "" {
		t.Skip("ADUANA_TEST_ADMIN_URL is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatal(err)
	}
	// Test databases live on the same server as the admin URL, so the host, port and
	// TLS settings follow it. Hardcoding a port here would point tests at a dev server.
	adminParsed, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	dsn := func(user, pass, db string) string {
		u := *adminParsed
		u.User = url.UserPassword(user, pass)
		u.Path = "/" + db
		return u.String()
	}
	templateName, err := templateDB(ctx, admin, func(db string) string { return dsn("aduana_owner", "aduana_owner_dev", db) })
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	name := "aduana_test_" + hex.EncodeToString(suffix)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+templateName+" OWNER aduana_owner"); err != nil {
		t.Fatal(err)
	}
	ownerURL, appURL := dsn("aduana_owner", "aduana_owner_dev", name), dsn("aduana_app", "aduana_app_dev", name)

	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := pgxpool.New(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(adminURL)
	u.Path = "/" + name
	super, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}

	key := make([]byte, 32)
	_, _ = rand.Read(key)
	keys, err := secure.NewKeys(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{PublicURL: "http://aduana.test", AuditRetentionMonths: 12,
		// Test webhook receivers listen on loopback, so allow internal targets here. The
		// strict default is covered by TestWebhookURLBlocksInternalTargets and TestInternalIP.
		AllowInternalWebhooks: true,
		OIDC:                  config.OIDC{Issuer: "http://idp.invalid", ClientID: "aduana", GroupsClaim: "groups", Label: "SSO", RoleGroups: testRoleGroups}}
	for _, m := range mutate {
		m(&cfg)
	}
	rec := audit.NewRecorder(app)
	jobs := &audit.Jobs{Recorder: rec, Owner: owner, RetentionMonths: cfg.AuditRetentionMonths}
	srv := New(cfg, app, rec, jobs, keys)
	runCtx, stopRun := context.WithCancel(ctx)
	go srv.hub.listen(runCtx, app)
	ts := httptest.NewServer(srv.Handler())
	e := &env{t: t, srv: srv, http: ts, rec: rec, jobs: jobs, app: app, owner: owner, super: super, dbName: name}
	t.Cleanup(func() {
		stopRun()
		close(srv.done)
		ts.CloseClientConnections()
		ts.Close()
		app.Close()
		owner.Close()
		super.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close(ctx)
	})
	return e
}

// client is a browser: it keeps cookies and sends the CSRF token.
type client struct {
	e    *env
	http *http.Client
	csrf string
}

func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, http: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type resp struct {
	Status int
	Body   []byte
}

func (r resp) json(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decoding %s: %v", r.Body, err)
	}
}

func (r resp) Code() string {
	var v struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &v)
	return v.Error.Code
}

func (c *client) do(method, path string, body any) resp {
	c.e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.e.http.URL+"/api/v1"+path, rd)
	if err != nil {
		c.e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	res, err := c.http.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{res.StatusCode, b}
}

// refresh reads the CSRF token for the current session, as the UI does after sign-in.
func (c *client) refresh() {
	c.e.t.Helper()
	var me struct {
		CSRFToken string `json:"csrfToken"`
	}
	r := c.do("GET", "/auth/me", nil)
	if r.Status != 200 {
		c.e.t.Fatalf("/auth/me: %d %s", r.Status, r.Body)
	}
	r.json(c.e.t, &me)
	c.csrf = me.CSRFToken
}

func (c *client) must(status int, method, path string, body any) resp {
	c.e.t.Helper()
	r := c.do(method, path, body)
	if r.Status != status {
		c.e.t.Fatalf("%s %s: want %d, got %d: %s", method, path, status, r.Status, r.Body)
	}
	return r
}

// signInAdmin returns a full session for the Admin, created on first use. The second
// result is unused and kept so callers read the same.
func (e *env) signInAdmin() (*client, []string) {
	e.t.Helper()
	c, _ := e.signIn(adminEmail, "admin")
	return c, nil
}

type auditEntry struct {
	Action     string          `json:"action"`
	Outcome    string          `json:"outcome"`
	ActorLabel string          `json:"actorLabel"`
	ActorID    *string         `json:"actorId"`
	TargetID   string          `json:"targetId"`
	Changes    json.RawMessage `json:"changes"`
}

func (c *client) audit(query string) []auditEntry {
	c.e.t.Helper()
	var out struct {
		Events []auditEntry `json:"events"`
	}
	c.must(200, "GET", "/audit?limit=200"+query, nil).json(c.e.t, &out)
	return out.Events
}

func hasEvent(events []auditEntry, action, outcome string) bool {
	for _, e := range events {
		if e.Action == action && e.Outcome == outcome {
			return true
		}
	}
	return false
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// setCookie gives a client an existing session, as if it had just signed in.
func (e *env) setCookie(c *client, token string, expires int64) {
	u, _ := url.Parse(e.http.URL)
	c.http.Jar.SetCookies(u, []*http.Cookie{{Name: sessionCookie, Value: token, Path: "/", Expires: time.Unix(expires, 0)}})
}

// secretValues reads an app's current secret values straight from the store. The API
// never shows them.
func (e *env) secretValues(appID uuid.UUID) map[string]string {
	e.t.Helper()
	ctx := context.Background()
	q := store.New(e.app)
	rows, err := q.ListAppSecrets(ctx, appID)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		v, err := q.GetSecretVersion(ctx, store.GetSecretVersionParams{SecretID: row.ID, Version: row.CurrentVersion})
		if err != nil {
			e.t.Fatal(err)
		}
		plain, err := e.srv.secrets.Get(ctx, row.ID, v.Version, secretstore.Ref{Ciphertext: v.Ciphertext, WrappedDEK: v.WrappedDek, KEKID: v.KekID})
		if err != nil {
			e.t.Fatal(err)
		}
		out[row.Name] = string(plain)
	}
	return out
}
