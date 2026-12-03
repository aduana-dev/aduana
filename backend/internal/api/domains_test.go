package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	"aduana/backend/migrations"
	agentv1 "aduana/proto/agent/v1"
)

type domainsPage struct {
	Domains []baseDomainView `json:"domains"`
}

func (c *client) domain(name string) baseDomainView {
	c.e.t.Helper()
	var out domainsPage
	c.must(200, "GET", "/domains", nil).json(c.e.t, &out)
	for _, d := range out.Domains {
		if d.Name == name {
			return d
		}
	}
	c.e.t.Fatalf("no domain called %s in %+v", name, out.Domains)
	return baseDomainView{}
}

// createDomain adds a domain and returns its ID.
func (c *client) createDomain(req saveDomainRequest) uuid.UUID {
	c.e.t.Helper()
	var d store.Domain
	c.must(201, "POST", "/domains", req).json(c.e.t, &d)
	return d.ID
}

// routedHosts are the hostnames the environment's latest bundle has routes for.
func (e *env) routedHosts(envID uuid.UUID) []string {
	e.t.Helper()
	var raw []byte
	err := e.app.QueryRow(context.Background(), `SELECT payload FROM bundles WHERE scope = $1 ORDER BY revision DESC LIMIT 1`, envID.String()).Scan(&raw)
	if err != nil {
		e.t.Fatal(err)
	}
	var payload agentv1.BundlePayload
	if err := proto.Unmarshal(raw, &payload); err != nil {
		e.t.Fatal(err)
	}
	var hosts []string
	for _, m := range payload.Manifests {
		var o struct {
			Kind string `json:"kind"`
			Spec struct {
				Hostnames []string `json:"hostnames"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(m, &o); err != nil {
			e.t.Fatal(err)
		}
		if o.Kind == "HTTPRoute" {
			hosts = append(hosts, o.Spec.Hostnames...)
		}
	}
	slices.Sort(hosts)
	return hosts
}

func (c *client) notices(envPath string) []endpointNotice {
	c.e.t.Helper()
	var out struct {
		Endpoints []endpointNotice `json:"endpoints"`
	}
	c.must(200, "GET", envPath+"/apps", nil).json(c.e.t, &out)
	return out.Endpoints
}

func (c *client) endpointRequests() (rows []store.ListEndpointRequestsRow, pending int64) {
	c.e.t.Helper()
	var out struct {
		Requests []store.ListEndpointRequestsRow `json:"requests"`
		Pending  int64                           `json:"pending"`
	}
	c.must(200, "GET", "/domains/requests", nil).json(c.e.t, &out)
	return out.Requests, out.Pending
}

func webSpec(routes ...render.Route) render.AppSpec {
	return render.AppSpec{Image: "nginx:1", Port: 8080, Routes: routes}
}

// A cluster's base domain becomes a platform domain, open to everyone, and only people
// who manage domains reach the domains API.
func TestRegisteringAClusterCreatesItsDomain(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	platform, _ := e.addUser("platform@test.local", "Platform")

	d := admin.domain("apps.test")
	if !d.AllProjects || d.RequiresApproval || len(d.Clusters) != 1 || d.Clusters[0].ID != c.ID || !d.Clusters[0].IsDefault {
		t.Fatalf("domain: %+v", d)
	}
	if r := dev.do("GET", "/domains", nil); r.Status != 403 {
		t.Fatalf("developer listed domains: %d", r.Status)
	}
	if r := dev.do("POST", "/domains", saveDomainRequest{Name: "example.com", AllProjects: true}); r.Status != 403 {
		t.Fatalf("developer created a domain: %d", r.Status)
	}
	platform.must(200, "GET", "/domains", nil)

	// The cluster page still adds domains by name; the same name is the same domain.
	admin.must(204, "POST", "/clusters/"+c.ID.String()+"/domains", domainRequest{Domain: "Internal.Test"})
	if got := admin.domain("internal.test"); len(got.Clusters) != 1 || got.Clusters[0].IsDefault {
		t.Fatalf("added domain: %+v", got)
	}
	if r := admin.do("POST", "/clusters/"+c.ID.String()+"/domains", domainRequest{Domain: "internal.test"}); r.Status != 409 {
		t.Fatalf("added twice: %d %s", r.Status, r.Body)
	}
}

// A domain limited to some projects can't be used by the others, and their environments
// don't offer it.
func TestDomainsCanBeLimitedToProjects(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	otherEnv := e.createProjectEnv(admin, c, "Billing")

	id := admin.createDomain(saveDomainRequest{Name: "example.com", ProjectIDs: []uuid.UUID{c.Project.ID}, ClusterIDs: []uuid.UUID{c.ID}})
	if !hasEvent(admin.audit("&action=base_domain."), "base_domain.create", "success") {
		t.Fatal("creating a domain was not audited")
	}

	envDomains := func(projectPath string) []string {
		var out struct {
			Environments []environmentView `json:"environments"`
		}
		admin.must(200, "GET", projectPath+"/environments", nil).json(t, &out)
		return out.Environments[0].Domains
	}
	if got := envDomains("/projects/" + c.Project.ID.String()); !slices.Equal(got, []string{"apps.test", "example.com"}) {
		t.Fatalf("allowed project sees %v", got)
	}
	if got := envDomains(otherEnv[:strings.Index(otherEnv, "/environments")]); !slices.Equal(got, []string{"apps.test"}) {
		t.Fatalf("other project sees %v", got)
	}

	shop := webSpec(render.Route{Host: "www.example.com", Path: "/"})
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: shop})
	r := admin.do("POST", otherEnv+"/apps", createAppRequest{Name: "web", Spec: webSpec(render.Route{Host: "billing.example.com", Path: "/"})})
	if r.Status != 403 || !strings.Contains(string(r.Body), "isn't allowed to use example.com") {
		t.Fatalf("other project used the domain: %d %s", r.Status, r.Body)
	}

	// The project that uses it can't be taken off the list, and the cluster keeps serving it.
	limited := saveDomainRequest{ProjectIDs: []uuid.UUID{}, ClusterIDs: []uuid.UUID{c.ID}}
	if r := admin.do("PUT", "/domains/"+id.String(), limited); r.Status != 409 || !strings.Contains(string(r.Body), "Shop") {
		t.Fatalf("removed a project that uses the domain: %d %s", r.Status, r.Body)
	}
	detached := saveDomainRequest{ProjectIDs: []uuid.UUID{c.Project.ID}}
	if r := admin.do("PUT", "/domains/"+id.String(), detached); r.Status != 409 || !strings.Contains(string(r.Body), "1 endpoint") {
		t.Fatalf("detached a domain in use: %d %s", r.Status, r.Body)
	}
	if r := admin.do("DELETE", "/domains/"+id.String(), nil); r.Status != 409 {
		t.Fatalf("deleted a domain in use: %d %s", r.Status, r.Body)
	}

	// Opening it to everyone lets the other project in.
	admin.must(204, "PUT", "/domains/"+id.String(), saveDomainRequest{AllProjects: true, ClusterIDs: []uuid.UUID{c.ID}})
	admin.must(201, "POST", otherEnv+"/apps", createAppRequest{Name: "web", Spec: webSpec(render.Route{Host: "billing.example.com", Path: "/"})})
	if d := admin.domain("example.com"); d.Endpoints != 2 || d.Hostnames != 2 {
		t.Fatalf("usage: %+v", d)
	}
}

// Under a domain that needs approval, an endpoint is saved and deployed like any other
// setting, but serves only once someone who manages domains approves it.
func TestEndpointsWaitForApproval(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, devID := e.addUser("dev@test.local", "Developer")
	platform, _ := e.addUser("platform@test.local", "Platform")
	id := admin.createDomain(saveDomainRequest{Name: "example.com", AllProjects: true, RequiresApproval: true, ClusterIDs: []uuid.UUID{c.ID}})

	spec := webSpec(render.Route{Host: "web.apps.test", Path: "/"}, render.Route{Host: "www.example.com", Path: "/shop"})
	var app store.App
	dev.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: spec}).json(t, &app)
	appPath := c.envPath() + "/apps/" + app.ID.String()

	notices := dev.notices(c.envPath())
	if len(notices) != 1 || notices[0].Host != "www.example.com" || notices[0].Path != "/shop" || notices[0].Status != endpointPending {
		t.Fatalf("notices: %+v", notices)
	}
	reqs, pending := platform.endpointRequests()
	if pending != 1 || len(reqs) != 1 || reqs[0].AppName != "web" || reqs[0].ProjectName != "Shop" || reqs[0].RequestedByEmail != "dev@test.local" {
		t.Fatalf("requests: %d %+v", pending, reqs)
	}
	var by *uuid.UUID
	if err := e.app.QueryRow(context.Background(), `SELECT requested_by FROM endpoints WHERE host = 'www.example.com'`).Scan(&by); err != nil || by == nil || *by != devID {
		t.Fatalf("requested by %v: %v", by, err)
	}

	// The deploy goes through; only the unapproved endpoint is held back.
	dev.must(202, "POST", appPath+"/deploy", map[string]any{})
	if got := e.routedHosts(c.Env.ID); !slices.Equal(got, []string{"web.apps.test"}) {
		t.Fatalf("served before approval: %v", got)
	}

	decide := "/domains/requests/" + reqs[0].ID.String()
	if r := dev.do("POST", decide+"/approve", map[string]any{}); r.Status != 403 {
		t.Fatalf("developer approved: %d", r.Status)
	}
	platform.must(204, "POST", decide+"/approve", map[string]any{})
	if got := e.routedHosts(c.Env.ID); !slices.Equal(got, []string{"web.apps.test", "www.example.com"}) {
		t.Fatalf("served after approval: %v", got)
	}
	if n := dev.notices(c.envPath()); len(n) != 0 {
		t.Fatalf("notices after approval: %+v", n)
	}
	if r := platform.do("POST", decide+"/approve", map[string]any{}); r.Status != 409 {
		t.Fatalf("approved twice: %d", r.Status)
	}
	if events := admin.audit("&action=endpoint."); !hasEvent(events, "endpoint.approve", "success") {
		t.Fatalf("approval was not audited: %+v", events)
	}

	// Taking the approval back stops it serving, and the app's panel says why.
	platform.must(204, "POST", decide+"/reject", decideEndpointRequest{Reason: "use shop.example.com"})
	if got := e.routedHosts(c.Env.ID); !slices.Equal(got, []string{"web.apps.test"}) {
		t.Fatalf("served after rejection: %v", got)
	}
	if n := dev.notices(c.envPath()); len(n) != 1 || n[0].Status != endpointRejected || n[0].Reason != "use shop.example.com" {
		t.Fatalf("notices after rejection: %+v", n)
	}

	// Removing the endpoint closes the request; adding it again asks again.
	dev.must(204, "PUT", appPath, updateAppRequest{webSpec(render.Route{Host: "web.apps.test", Path: "/"})})
	dev.must(202, "POST", appPath+"/deploy", map[string]any{})
	if reqs, _ := platform.endpointRequests(); len(reqs) != 0 {
		t.Fatalf("request outlived its endpoint: %+v", reqs)
	}
	dev.must(204, "PUT", appPath, updateAppRequest{spec})
	if _, pending := platform.endpointRequests(); pending != 1 {
		t.Fatalf("pending after adding it again: %d", pending)
	}
	dev.must(202, "POST", appPath+"/deploy", map[string]any{})
	if got := e.routedHosts(c.Env.ID); !slices.Equal(got, []string{"web.apps.test"}) {
		t.Fatalf("served on an old approval: %v", got)
	}

	// Turning approval off lets what waited serve, without a deploy.
	admin.must(204, "PUT", "/domains/"+id.String(), saveDomainRequest{AllProjects: true, ClusterIDs: []uuid.UUID{c.ID}})
	if got := e.routedHosts(c.Env.ID); !slices.Equal(got, []string{"web.apps.test", "www.example.com"}) {
		t.Fatalf("served after approval was turned off: %v", got)
	}
	if _, pending := platform.endpointRequests(); pending != 0 {
		t.Fatalf("still pending: %d", pending)
	}
}

// Turning approval on later leaves what already serves alone; only new endpoints wait.
func TestTurningApprovalOnKeepsExistingEndpoints(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	app := e.createApp(admin, c, "web", webSpec(render.Route{Host: "web.apps.test", Path: "/"}))
	appPath := c.envPath() + "/apps/" + app.ID.String()
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})

	d := admin.domain("apps.test")
	admin.must(204, "PUT", "/domains/"+d.ID.String(), saveDomainRequest{AllProjects: true, RequiresApproval: true, ClusterIDs: []uuid.UUID{c.ID}})
	admin.must(204, "PUT", appPath, updateAppRequest{webSpec(render.Route{Host: "web.apps.test", Path: "/"}, render.Route{Host: "web.apps.test", Path: "/api"})})
	admin.must(202, "POST", appPath+"/deploy", map[string]any{})

	notices := admin.notices(c.envPath())
	if len(notices) != 1 || notices[0].Path != "/api" {
		t.Fatalf("notices: %+v", notices)
	}
	if got := e.routedHosts(c.Env.ID); !slices.Equal(got, []string{"web.apps.test"}) {
		t.Fatalf("hosts: %v", got)
	}
}

// A domain can be on two clusters, and a hostname under it belongs to whichever claimed
// it first.
func TestAHostnameBelongsToOneCluster(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	var second struct {
		Cluster clusterView `json:"cluster"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{
		Name: "prod", BaseDomain: "prod.test", GatewayClass: "gc", GatewayNamespace: "gw-system", ClusterIssuer: "issuer",
	}).json(t, &second)
	var prodEnv store.Environment
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments", createEnvironmentRequest{Name: "production", ClusterID: second.Cluster.ID}).json(t, &prodEnv)
	prodPath := "/projects/" + c.Project.ID.String() + "/environments/" + prodEnv.ID.String()
	admin.createDomain(saveDomainRequest{Name: "example.com", AllProjects: true, ClusterIDs: []uuid.UUID{c.ID, second.Cluster.ID}})
	if d := admin.domain("example.com"); len(d.Clusters) != 2 {
		t.Fatalf("clusters: %+v", d.Clusters)
	}

	admin.must(201, "POST", prodPath+"/apps", createAppRequest{Name: "web", Spec: webSpec(render.Route{Host: "www.example.com", Path: "/"})})
	r := admin.do("POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: webSpec(render.Route{Host: "www.example.com", Path: "/shop"})})
	if r.Status != 409 || !strings.Contains(string(r.Body), "already used on the prod cluster") {
		t.Fatalf("same host on two clusters: %d %s", r.Status, r.Body)
	}
	admin.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: webSpec(render.Route{Host: "ppd.example.com", Path: "/"})})
	// On the same cluster, another path on the host is still fine.
	admin.must(201, "POST", prodPath+"/apps", createAppRequest{Name: "shop", Spec: webSpec(render.Route{Host: "www.example.com", Path: "/shop"})})
}

func TestDomainAnalyticsShowsWhoUsesWhat(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	dev, _ := e.addUser("dev@test.local", "Developer")
	admin.createDomain(saveDomainRequest{Name: "example.com", AllProjects: true, RequiresApproval: true, ClusterIDs: []uuid.UUID{c.ID}})

	var live store.App
	dev.must(201, "POST", c.envPath()+"/apps", createAppRequest{Name: "web", Spec: webSpec(render.Route{Host: "web.apps.test", Path: "/"})}).json(t, &live)
	dev.must(202, "POST", c.envPath()+"/apps/"+live.ID.String()+"/deploy", map[string]any{})
	api := webSpec(render.Route{Host: "api.apps.test", Path: "/v1", StripPrefix: true, Port: "grpc"}, render.Route{Host: "www.example.com", Path: "/"})
	api.Ports = []render.AppPort{{Name: "grpc", Port: 9090, Protocol: "TCP"}}
	e.createApp(admin, c, "api", api)

	if r := dev.do("GET", "/domains/analytics", nil); r.Status != 403 {
		t.Fatalf("developer read domain analytics: %d", r.Status)
	}
	var out struct {
		Domains   []domainUse   `json:"domains"`
		Endpoints []endpointUse `json:"endpoints"`
	}
	admin.must(200, "GET", "/domains/analytics", nil).json(t, &out)
	if len(out.Domains) != 2 || len(out.Endpoints) != 3 {
		t.Fatalf("analytics: %+v", out)
	}
	got := map[string]endpointUse{}
	for _, u := range out.Endpoints {
		got[u.Host] = u
	}
	if u := got["web.apps.test"]; u.State != "live" || u.AddedBy != "dev@test.local" || u.ProjectName != "Shop" || u.ClusterName != "dev" || u.Domain != "apps.test" {
		t.Fatalf("live endpoint: %+v", u)
	}
	if u := got["web.apps.test"]; u.Protocol != "HTTPS" || u.ListenPort != 443 || u.Port != 8080 || u.PortName != "" || u.StripPrefix {
		t.Fatalf("live endpoint's setup: %+v", u)
	}
	if u := got["api.apps.test"]; u.State != "not_deployed" || u.AppName != "api" || u.Path != "/v1" || !u.StripPrefix || u.Port != 9090 || u.PortName != "grpc" {
		t.Fatalf("undeployed endpoint: %+v", u)
	}
	if u := got["www.example.com"]; u.State != endpointPending || u.Domain != "example.com" {
		t.Fatalf("pending endpoint: %+v", u)
	}
}

// Migration 00044 moves each cluster's domain names into the platform's domains, and
// records the endpoints apps already have, credited to whoever first saved them.
func TestClusterDomainsMigrateToPlatformDomains(t *testing.T) {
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
	if _, err := provider.UpTo(ctx, 43); err != nil {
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
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user := func(email string) string {
		return one(`INSERT INTO users (email, display_name, oidc_issuer, oidc_subject) VALUES ($1, $1, 'http://idp.test', $1) RETURNING id`, email)
	}
	first, second := user("first@t"), user("second@t")
	cluster := func(name string) string {
		return one(`INSERT INTO clusters (name, gateway_class, cluster_issuer) VALUES ($1, 'gc', 'issuer') RETURNING id`, name)
	}
	ppd, prod := cluster("ppd"), cluster("prod")
	exec(`INSERT INTO cluster_domains (cluster_id, domain, is_default) VALUES
		($1, 'ppd.test', true), ($1, 'example.com', false), ($2, 'prod.test', true), ($2, 'example.com', false)`, ppd, prod)
	project := one(`INSERT INTO projects (name, slug) VALUES ('Shop', 'shop') RETURNING id`)
	env := one(`INSERT INTO environments (project_id, cluster_id, name, namespace) VALUES ($1, $2, 'ppd', 'shop-ppd') RETURNING id`, project, ppd)
	app := one(`INSERT INTO apps (environment_id, name, latest_revision, deployed_revision) VALUES ($1, 'web', 3, 2) RETURNING id`, env)
	rev := func(n int, by, spec string) {
		exec(`INSERT INTO app_revisions (app_id, number, spec, created_by, created_at) VALUES ($1, $2, $3, $4, now() - make_interval(days => 10 - $2))`, app, n, spec, by)
	}
	// Revision 1 is from before routes. /old is in no revision that counts anymore; /api
	// is only in the running one; the custom host isn't under any domain.
	rev(1, first, `{"image": "nginx:1", "publicUrls": ["web.ppd.test"]}`)
	rev(2, second, `{"image": "nginx:1", "routes": [{"host": "web.ppd.test", "path": "/"}, {"host": "ppd.example.com", "path": "/api"}]}`)
	rev(3, second, `{"image": "nginx:1", "routes": [{"host": "web.ppd.test", "path": "/"}, {"host": "ppd.example.com", "path": "/"}, {"host": "shop.other.org", "path": "/"}]}`)
	legacy := one(`INSERT INTO apps (environment_id, name, latest_revision) VALUES ($1, 'legacy', 1) RETURNING id`, env)
	exec(`INSERT INTO app_revisions (app_id, number, spec, created_by) VALUES ($1, 1, '{"image": "nginx:1", "publicUrls": ["legacy.ppd.test"]}', $2)`, legacy, first)

	if _, err := provider.UpTo(ctx, 44); err != nil {
		t.Fatal(err)
	}
	if n := one(`SELECT count(*) FROM domains`); n != "3" {
		t.Fatalf("domains: %s", n)
	}
	if got := one(`SELECT string_agg(c.name || (CASE WHEN cd.is_default THEN '*' ELSE '' END), ',' ORDER BY c.name)
		FROM cluster_domains cd JOIN clusters c ON c.id = cd.cluster_id JOIN domains d ON d.id = cd.domain_id WHERE d.name = 'example.com'`); got != "ppd,prod" {
		t.Fatalf("example.com is on %s", got)
	}
	if got := one(`SELECT string_agg(d.name, ',' ORDER BY d.name) FROM cluster_domains cd JOIN domains d ON d.id = cd.domain_id WHERE cd.is_default`); got != "ppd.test,prod.test" {
		t.Fatalf("defaults: %s", got)
	}
	got := one(`SELECT string_agg(en.host || en.path || ' ' || d.name || ' ' || en.status || ' ' || u.email, '; ' ORDER BY en.host, en.path)
		FROM endpoints en JOIN domains d ON d.id = en.domain_id JOIN users u ON u.id = en.requested_by`)
	want := "legacy.ppd.test/ ppd.test approved first@t; ppd.example.com/ example.com approved second@t; " +
		"ppd.example.com/api example.com approved second@t; web.ppd.test/ ppd.test approved first@t"
	if got != want {
		t.Fatalf("endpoints:\n got %s\nwant %s", got, want)
	}
	if n := one(`SELECT count(*) FROM domains WHERE NOT all_projects OR requires_approval`); n != "0" {
		t.Fatalf("migrated domains changed who may use them: %s", n)
	}

	// And back: clusters get their names again.
	if _, err := provider.Down(ctx); err != nil {
		t.Fatal(err)
	}
	if got := one(`SELECT string_agg(domain, ',' ORDER BY domain) FROM cluster_domains WHERE cluster_id = $1`, ppd); got != "example.com,ppd.test" {
		t.Fatalf("after down: %s", got)
	}
}

// The Gateway status an agent reports shows on each domain the cluster serves, so people
// know where to point DNS. Nothing shows until the agent reports.
func TestDomainsShowWhereToPointDNS(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	if g := admin.domain("apps.test").Clusters[0].Gateway; g != nil {
		t.Fatalf("gateway before any report: %+v", g)
	}

	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_GatewayStatus{GatewayStatus: &agentv1.GatewayStatus{
		Found: true, Reason: "AddressNotAssigned", Message: "No addresses have been assigned",
	}}})
	e.eventually("pending gateway stored", func() bool {
		return admin.domain("apps.test").Clusters[0].Gateway != nil
	})
	if g := admin.domain("apps.test").Clusters[0].Gateway; !g.Found || g.Programmed || g.Reason != "AddressNotAssigned" || g.Addresses == nil || len(g.Addresses) != 0 || g.Stale {
		t.Fatalf("pending gateway: %+v", g)
	}

	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_GatewayStatus{GatewayStatus: &agentv1.GatewayStatus{
		Found: true, Programmed: true, Addresses: []*agentv1.GatewayAddress{{Type: "IPAddress", Value: "203.0.113.10"}},
	}}})
	e.eventually("programmed gateway stored", func() bool {
		g := admin.domain("apps.test").Clusters[0].Gateway
		return g != nil && g.Programmed
	})
	if g := admin.domain("apps.test").Clusters[0].Gateway; len(g.Addresses) != 1 || g.Addresses[0] != (gatewayAddress{"IPAddress", "203.0.113.10"}) {
		t.Fatalf("programmed gateway: %+v", g)
	}

	// The cluster page has it too, without the raw column.
	r := admin.must(200, "GET", "/clusters", nil)
	if !strings.Contains(string(r.Body), `"value":"203.0.113.10"`) || !strings.Contains(string(r.Body), `"gatewayStatus":null`) {
		t.Fatalf("cluster: %s", r.Body)
	}
}
