package config

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestRoleGroups(t *testing.T) {
	got, errs := roleGroups([]string{
		"ADUANA_ROLE_ADMIN_SG=SG-Aduana-Admin",
		"ADUANA_ROLE_RELEASE_MANAGER_SG= releases , SG-Release,releases",
		"ADUANA_ROLE_SOMETHING=ignored",
		"ADUANA_OIDC_ISSUER=http://idp",
	})
	want := map[string][]string{"admin": {"SG-Aduana-Admin"}, "release-manager": {"releases", "SG-Release"}}
	if len(errs) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v %v", got, errs)
	}
	if _, errs := roleGroups([]string{"ADUANA_ROLE_ADMIN_SG= , "}); len(errs) != 1 {
		t.Fatal("empty group list accepted")
	}
	if _, errs := roleGroups([]string{"ADUANA_ROLE__SG=x"}); len(errs) != 1 {
		t.Fatal("unnamed role accepted")
	}
	if RoleEnv("release-manager") != "ADUANA_ROLE_RELEASE_MANAGER_SG" {
		t.Fatal(RoleEnv("release-manager"))
	}
	o := OIDC{RoleGroups: want}
	if r := o.RolesFor([]string{"SG-Release", "SG-Aduana-Admin", "other"}); !reflect.DeepEqual(r, []string{"admin", "release-manager"}) {
		t.Fatalf("RolesFor: %v", r)
	}
}

func TestLoadNeedsOIDCAndAdminGroup(t *testing.T) {
	t.Setenv("ADUANA_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_MIGRATE_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_PUBLIC_URL", "https://aduana.example")
	t.Setenv("ADUANA_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if _, err := Load(); err == nil {
		t.Fatal("loaded without an IdP")
	}
	t.Setenv("ADUANA_OIDC_ISSUER", "https://idp.example")
	t.Setenv("ADUANA_OIDC_CLIENT_ID", "aduana")
	if _, err := Load(); err == nil {
		t.Fatal("loaded without ADUANA_ROLE_ADMIN_SG")
	}
	t.Setenv("ADUANA_ROLE_ADMIN_SG", "SG-Aduana-Admin")
	t.Setenv("ADUANA_TRIVY_SERVER", "http://trivy:4954/")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Scan.ServerURL != "http://trivy:4954" {
		t.Fatalf("server URL: %q", c.Scan.ServerURL)
	}
	if c.OIDC.RoleGroups["admin"][0] != "SG-Aduana-Admin" {
		t.Fatalf("%v", c.OIDC.RoleGroups)
	}
}

func TestScanningNeedsATrivyServer(t *testing.T) {
	t.Setenv("ADUANA_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_MIGRATE_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_PUBLIC_URL", "https://aduana.example")
	t.Setenv("ADUANA_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ADUANA_OIDC_ISSUER", "https://idp.example")
	t.Setenv("ADUANA_OIDC_CLIENT_ID", "aduana")
	t.Setenv("ADUANA_ROLE_ADMIN_SG", "SG-Aduana-Admin")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ADUANA_TRIVY_SERVER") {
		t.Fatalf("loaded with scanning on and no Trivy server: %v", err)
	}
	t.Setenv("ADUANA_SCANNING", "off")
	if _, err := Load(); err != nil {
		t.Fatalf("scanning off should need no server: %v", err)
	}
}

func TestPeerDefaults(t *testing.T) {
	cases := []struct{ addr, url, ip, wantAddr, wantURL string }{
		{"", "", "", "", ""},
		{"", "", "10.0.0.7", ":8091", "http://10.0.0.7:8091"},
		{":9000", "", "10.0.0.7", ":9000", "http://10.0.0.7:9000"},
		{"", "http://b:1/", "", ":8091", "http://b:1"},
	}
	for _, c := range cases {
		addr, u := peer(c.addr, c.url, c.ip)
		if addr != c.wantAddr || u != c.wantURL {
			t.Errorf("peer(%q, %q, %q) = %q, %q", c.addr, c.url, c.ip, addr, u)
		}
	}
}

func TestAlternateURLs(t *testing.T) {
	t.Setenv("ADUANA_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_MIGRATE_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_PUBLIC_URL", "https://aduana.example.com/")
	t.Setenv("ADUANA_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ADUANA_OIDC_ISSUER", "https://idp.example")
	t.Setenv("ADUANA_OIDC_CLIENT_ID", "aduana")
	t.Setenv("ADUANA_ROLE_ADMIN_SG", "admins")
	t.Setenv("ADUANA_SCANNING", "off")
	t.Setenv("ADUANA_ALTERNATE_URLS", " http://localhost:5173/ ,, http://127.0.0.1:5173")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.AlternateURLs, []string{"http://localhost:5173", "http://127.0.0.1:5173"}) {
		t.Fatalf("alternate URLs: %q", c.AlternateURLs)
	}
	for host, want := range map[string]string{
		"localhost:5173":     "http://localhost:5173",
		"LOCALHOST:5173":     "http://localhost:5173",
		"localhost:9999":     "https://aduana.example.com", // Another port is another address
		"aduana.example.com": "https://aduana.example.com",
		"evil.example":       "https://aduana.example.com",
	} {
		if got := c.URLFor(host); got != want {
			t.Errorf("URLFor(%q) = %q, want %q", host, got, want)
		}
	}
	for _, bad := range []string{"localhost:5173", "ftp://x", "http://x/path"} {
		t.Setenv("ADUANA_ALTERNATE_URLS", bad)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ADUANA_ALTERNATE_URLS") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

func TestTrustedProxyCount(t *testing.T) {
	t.Setenv("ADUANA_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_MIGRATE_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_PUBLIC_URL", "https://aduana.example")
	t.Setenv("ADUANA_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ADUANA_OIDC_ISSUER", "https://idp.example")
	t.Setenv("ADUANA_OIDC_CLIENT_ID", "aduana")
	t.Setenv("ADUANA_ROLE_ADMIN_SG", "SG-Aduana-Admin")
	t.Setenv("ADUANA_SCANNING", "off")
	for v, want := range map[string]int{"": 1, "2": 2} {
		t.Setenv("ADUANA_TRUSTED_PROXY_COUNT", v)
		if c, err := Load(); err != nil || c.TrustedProxyCount != want {
			t.Errorf("%q: got %d, %v; want %d", v, c.TrustedProxyCount, err, want)
		}
	}
	for _, v := range []string{"0", "-1", "two"} {
		t.Setenv("ADUANA_TRUSTED_PROXY_COUNT", v)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ADUANA_TRUSTED_PROXY_COUNT") {
			t.Errorf("%q was accepted: %v", v, err)
		}
	}
}

func TestScanConcurrency(t *testing.T) {
	t.Setenv("ADUANA_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_MIGRATE_DATABASE_URL", "postgres://x")
	t.Setenv("ADUANA_PUBLIC_URL", "https://aduana.example")
	t.Setenv("ADUANA_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("ADUANA_OIDC_ISSUER", "https://idp.example")
	t.Setenv("ADUANA_OIDC_CLIENT_ID", "aduana")
	t.Setenv("ADUANA_ROLE_ADMIN_SG", "SG-Aduana-Admin")
	t.Setenv("ADUANA_TRIVY_SERVER", "http://trivy:4954")
	for v, want := range map[string]int{"": 3, "1": 1, "8": 8} {
		t.Setenv("ADUANA_SCAN_CONCURRENCY", v)
		if c, err := Load(); err != nil || c.Scan.Concurrency != want {
			t.Errorf("%q: got %d, %v; want %d", v, c.Scan.Concurrency, err, want)
		}
	}
	// Zero would leave every scan queued for good.
	for _, v := range []string{"0", "-1", "many"} {
		t.Setenv("ADUANA_SCAN_CONCURRENCY", v)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ADUANA_SCAN_CONCURRENCY") {
			t.Errorf("%q was accepted: %v", v, err)
		}
	}
}

// The version the backend expects is the one its agent reports. Otherwise every cluster shows
// Update available, even right after the update.
// An install that names no images builds with ones that can't change under it.
func TestDefaultBuildpackImagesArePinned(t *testing.T) {
	t.Setenv("ADUANA_BUILDPACK_BUILDER", "")
	t.Setenv("ADUANA_BUILDPACK_ADDONS", "") // Restored after the test
	os.Unsetenv("ADUANA_BUILDPACK_ADDONS")
	c, _ := Load() // The settings that are missing don't matter here
	images := append([]string{c.Buildpacks.Builder}, c.Buildpacks.Addons...)
	if len(images) != 2 {
		t.Fatalf("images: %v", images)
	}
	pinned := regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	for _, image := range images {
		if !pinned.MatchString(image) {
			t.Errorf("%s isn't pinned by digest", image)
		}
	}
}

func TestTheExpectedAgentIsTheOneInTheRepo(t *testing.T) {
	source, err := os.ReadFile("../../../agent/cmd/aduana-agent/main.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*version\s*=\s*"([0-9.]+)"`).FindSubmatch(source)
	if m == nil {
		t.Fatal("the agent's version wasn't found in its source")
	}
	t.Setenv("ADUANA_AGENT_VERSION", "")
	if c, _ := Load(); c.AgentVersion != string(m[1]) {
		t.Errorf("the backend expects agent %s, and the agent is %s", c.AgentVersion, m[1])
	}
}

// One setting tells every cluster's agent where to push its own telemetry.
func TestAgentOTLP(t *testing.T) {
	base := func(t *testing.T) {
		t.Setenv("ADUANA_DATABASE_URL", "postgres://x")
		t.Setenv("ADUANA_MIGRATE_DATABASE_URL", "postgres://x")
		t.Setenv("ADUANA_PUBLIC_URL", "https://aduana.example")
		t.Setenv("ADUANA_MASTER_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
		t.Setenv("ADUANA_OIDC_ISSUER", "https://idp.example")
		t.Setenv("ADUANA_OIDC_CLIENT_ID", "aduana")
		t.Setenv("ADUANA_ROLE_ADMIN_SG", "SG-Aduana-Admin")
		t.Setenv("ADUANA_SCANNING", "off")
	}
	t.Run("off by default", func(t *testing.T) {
		base(t)
		c, err := Load()
		if err != nil || c.AgentOTLP.Endpoint != "" || c.AgentOTLP.Protocol != "http/protobuf" {
			t.Fatalf("%+v, %v", c.AgentOTLP, err)
		}
	})
	t.Run("as set", func(t *testing.T) {
		base(t)
		t.Setenv("ADUANA_AGENT_OTLP_ENDPOINT", "https://otel.example.com:4317")
		t.Setenv("ADUANA_AGENT_OTLP_PROTOCOL", "grpc")
		t.Setenv("ADUANA_AGENT_OTLP_HEADERS", "Authorization=Bearer abc, X-Scope=aduana")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.AgentOTLP != (AgentOTLP{Endpoint: "https://otel.example.com:4317", Protocol: "grpc", Headers: "Authorization=Bearer abc, X-Scope=aduana"}) {
			t.Fatalf("%+v", c.AgentOTLP)
		}
	})
	for name, env := range map[string]map[string]string{
		"an address that isn't a URL":   {"ADUANA_AGENT_OTLP_ENDPOINT": "otel.example.com:4318"},
		"a protocol agents don't speak": {"ADUANA_AGENT_OTLP_ENDPOINT": "https://otel.example.com", "ADUANA_AGENT_OTLP_PROTOCOL": "http/json"},
		"headers that aren't pairs":     {"ADUANA_AGENT_OTLP_ENDPOINT": "https://otel.example.com", "ADUANA_AGENT_OTLP_HEADERS": "just-a-token"},
		"headers with nowhere to go":    {"ADUANA_AGENT_OTLP_HEADERS": "Authorization=Bearer abc"},
	} {
		t.Run(name, func(t *testing.T) {
			base(t)
			for k, v := range env {
				t.Setenv(k, v)
			}
			_, err := Load()
			if err == nil {
				t.Fatal("accepted")
			}
			// A header's value is usually a token, so a complaint never repeats it.
			if strings.Contains(err.Error(), "just-a-token") || strings.Contains(err.Error(), "Bearer") {
				t.Fatalf("the error repeats a header: %v", err)
			}
		})
	}
}
