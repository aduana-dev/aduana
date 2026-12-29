package scan

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// comp is one SBOM component as Trivy writes it: "npm express app/node_modules/express/package.json",
// or "gobinary usr/bin/caddy" for a Go binary.
func comp(s string) map[string]any {
	f := append(strings.Fields(s), "", "")
	prop := func(name, value string) []map[string]string {
		return []map[string]string{{"name": "aquasecurity:trivy:" + name, "value": value}}
	}
	if f[0] == "gobinary" {
		return map[string]any{"type": "application", "name": f[1], "properties": prop("Type", "gobinary")}
	}
	c := map[string]any{"type": "library", "name": f[1], "purl": "pkg:" + f[0] + "/" + f[1] + "@1.0.0"}
	if f[0] == "maven" || f[0] == "npm" {
		if group, name, ok := strings.Cut(f[1], "/"); ok {
			c["group"], c["name"] = group, name
		}
	}
	if f[2] != "" {
		c["properties"] = prop("FilePath", f[2])
	}
	return c
}

func TestTech(t *testing.T) {
	const (
		npm       = "npm npm usr/local/lib/node_modules/npm/package.json"
		pip       = "pypi pip usr/local/lib/python3.13/site-packages/pip-26.2.dist-info/METADATA"
		pipVendor = "pypi requests"
		gosu      = "gobinary usr/local/bin/gosu"
	)
	for _, c := range []struct {
		name, want string
		comps      []string
	}{
		{"laravel with nginx and npm build tools", "laravel", []string{"apk nginx", "apk php85-fpm", "composer laravel/framework", "composer symfony/console", "npm express var/www/node_modules/express/package.json"}},
		{"composer without a framework", "php", []string{"deb apache2", "composer monolog/monolog"}},
		{"next", "nextjs", []string{npm, "npm next app/node_modules/next/package.json", "npm react app/node_modules/react/package.json"}},
		{"nest before express", "nestjs", []string{"npm express app/node_modules/express/package.json", "npm @nestjs/core app/node_modules/@nestjs/core/package.json"}},
		{"node app", "nodejs", []string{npm, "npm koa app/node_modules/koa/package.json"}},
		{"node app with a Go helper in its packages", "nodejs", []string{"npm koa app/node_modules/koa/package.json", "gobinary app/node_modules/@esbuild/linux-x64/bin/esbuild"}},
		{"node app bundled into one file", "nodejs", []string{npm}},
		{"django", "django", []string{pip, "pypi Django usr/local/lib/python3.13/site-packages/django-5.2.dist-info/METADATA"}},
		{"plain python", "python", []string{pip, pipVendor}},
		{"rails", "rails", []string{"gem rails usr/local/bundle/specifications/rails-8.0.0.gemspec"}},
		{"rails without bundler", "rails", []string{"gem rails usr/lib/ruby/gems/3.4.0/specifications/rails-8.0.0.gemspec"}},
		{"plain ruby", "ruby", []string{"gem json usr/local/lib/ruby/gems/3.4.0/specifications/default/json-2.9.1.gemspec"}},
		{"spring boot", "spring", []string{"maven org.springframework.boot/spring-boot app/app.jar"}},
		{"java", "java", []string{"maven com.google.guava/guava app/app.jar"}},
		{"dotnet", "dotnet", []string{"nuget Microsoft.NETCore.App.Runtime.linux-x64"}},
		{"go service", "go", []string{"gobinary app/server", "golang github.com/go-chi/chi/v5"}},
		{"caddy", "caddy", []string{"apk ca-certificates", "gobinary usr/bin/caddy"}},
		{"frankenphp's caddy under laravel", "laravel", []string{"gobinary usr/local/bin/caddy", "composer laravel/framework"}},
		{"caddy in front of a node app", "nodejs", []string{"gobinary usr/bin/caddy", "npm koa app/node_modules/koa/package.json"}},
		{"prometheus beside its Go tool", "prometheus", []string{"gobinary bin/prometheus", "gobinary bin/promtool"}},
		{"keycloak on quarkus", "keycloak", []string{"maven io.quarkus/quarkus-core opt/keycloak/lib/a.jar", "maven org.keycloak/keycloak-services opt/keycloak/lib/b.jar"}},
		{"nginx", "nginx", []string{"apk nginx", "apk busybox"}},
		{"wordpress", "wordpress", []string{"deb apache2", "npm twentytwentyfive usr/src/wordpress/wp-content/themes/twentytwentyfive/package.json"}},
		{"postgres with gosu", "postgresql", []string{gosu, "golang github.com/tianon/gosu", "deb postgresql-17"}},
		{"only a postgres client", "", []string{"deb postgresql-client-17"}},
		{"only gosu", "", []string{gosu}},
		{"python that came with the OS", "", []string{"deb python3", "pypi mercurial usr/lib/python3/dist-packages/mercurial-7.0.egg-info"}},
		{"an OS package named like a framework", "", []string{"deb express"}},
	} {
		comps := []map[string]any{}
		for _, s := range c.comps {
			comps = append(comps, comp(s))
		}
		raw, err := json.Marshal(map[string]any{"bomFormat": "CycloneDX", "components": comps})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Tech(raw); err != nil || got != c.want {
			t.Errorf("%s: got %q, want %q (%v)", c.name, got, c.want, err)
		}
	}
	if _, err := Tech([]byte(`{"spdxVersion":"SPDX-2.3"}`)); err == nil {
		t.Error("accepted SPDX")
	}
	raw, err := os.ReadFile("testdata/sbom-alpine-3.18.0.cdx.json")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Tech(raw); err != nil || got != "" {
		t.Errorf("plain alpine: got %q (%v)", got, err)
	}
}

// Every image built with buildpacks carries their launcher, which is written in Go.
func TestTechLooksPastBuildpackHelpers(t *testing.T) {
	launcher := `{"type":"application","name":"cnb/lifecycle/launcher","properties":[{"name":"aquasecurity:trivy:Type","value":"gobinary"}]},
		{"type":"application","name":"layers/sbom/launch/buildpacksio_lifecycle/launcher/sbom.cdx.json","properties":[{"name":"aquasecurity:trivy:Type","value":"gobinary"}]}`
	for want, own := range map[string]string{
		"rust": `{"type":"library","name":"axum","purl":"pkg:cargo/axum@0.8.0"}`,
		"go":   `{"type":"application","name":"layers/paketo-buildpacks_go-build/targets/bin/demo","properties":[{"name":"aquasecurity:trivy:Type","value":"gobinary"}]}`,
	} {
		got, err := Tech([]byte(`{"bomFormat":"CycloneDX","components":[` + launcher + "," + own + `]}`))
		if err != nil || got != want {
			t.Errorf("got %q, want %q (%v)", got, want, err)
		}
	}
}

// A .NET app published as one file lists no package of its own. The variables that
// Microsoft's base images set are what's left to tell it by.
func TestEnvTech(t *testing.T) {
	for _, c := range []struct {
		want  string
		names []string
	}{
		{"dotnet", []string{"PATH", "APP_UID", "ASPNETCORE_HTTP_PORTS", "DOTNET_RUNNING_IN_CONTAINER"}},
		{"dotnet", []string{"ASPNET_VERSION", "DOTNET_VERSION"}},
		{"", []string{"PATH", "HOME"}},
		{"", []string{"dotnet_running_in_container", "MY_DOTNET_VERSION"}},
		{"", nil},
	} {
		if got := EnvTech(c.names); got != c.want {
			t.Errorf("%v: got %q, want %q", c.names, got, c.want)
		}
	}
}
