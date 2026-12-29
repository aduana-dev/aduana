package scan

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// component is the part of a CycloneDX component that tells what an image runs.
type component struct {
	Type       string `json:"type"`
	Group      string `json:"group"`
	Name       string `json:"name"`
	Purl       string `json:"purl"`
	Properties []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"properties"`
}

// library is a component's ecosystem, such as npm, and its full package name there.
func (c component) library() (ecosystem, name string) {
	ecosystem, _, _ = strings.Cut(strings.TrimPrefix(c.Purl, "pkg:"), "/")
	if name = c.Name; c.Group != "" {
		name = c.Group + "/" + c.Name
	}
	return ecosystem, name
}

func (c component) property(name string) string {
	for _, p := range c.Properties {
		if p.Name == "aquasecurity:trivy:"+name {
			return p.Value
		}
	}
	return ""
}

// frameworks are the packages that name an app's framework, the most telling first. An app
// often carries another ecosystem's packages too, such as a Laravel app's npm build tools,
// so server-side frameworks come before the JavaScript ones, and a framework built on
// another, such as NestJS on Express, comes before it.
var frameworks = []struct{ ecosystem, name, tech string }{
	{"composer", "laravel/framework", "laravel"},
	{"composer", "drupal/core", "drupal"},
	{"composer", "symfony/framework-bundle", "symfony"},
	{"gem", "rails", "rails"},
	{"gem", "railties", "rails"},
	{"pypi", "django", "django"},
	{"pypi", "fastapi", "fastapi"},
	{"pypi", "flask", "flask"},
	{"maven", "org.keycloak/keycloak-services", "keycloak"}, // Built on Quarkus
	{"maven", "org.springframework.boot/spring-boot", "spring"},
	{"maven", "org.springframework/spring-core", "spring"},
	{"maven", "io.quarkus/quarkus-core", "quarkus"},
	{"npm", "next", "nextjs"},
	{"npm", "nuxt", "nuxt"},
	{"npm", "@remix-run/node", "remix"},
	{"npm", "@sveltejs/kit", "svelte"},
	{"npm", "astro", "astro"},
	{"npm", "@strapi/strapi", "strapi"},
	{"npm", "@nestjs/core", "nestjs"},
	{"npm", "express", "express"},
}

// languages are the ecosystems of an app's own packages, in the order they're trusted. Go
// and Rust come last: images carry helpers written in them more often than the reverse.
var languages = []struct{ ecosystem, tech string }{
	{"composer", "php"}, {"gem", "ruby"}, {"pypi", "python"}, {"maven", "java"}, {"nuget", "dotnet"},
	{"npm", "nodejs"}, {"golang", "go"}, {"cargo", "rust"},
}

// binaries are servers that ship as one Go binary, by its file name.
var binaries = map[string]string{
	"caddy": "caddy", "traefik": "traefik", "grafana": "grafana", "prometheus": "prometheus", "minio": "minio", "nats-server": "nats",
}

// helpers are Go binaries that base images and entrypoints use. They say nothing about the app.
var helpers = map[string]bool{"gosu": true, "esbuild": true, "dockerize": true, "envsubst": true, "supercronic": true}

// osSoftware is what the OS's own packages install, the most telling first.
var osSoftware = []struct {
	name *regexp.Regexp
	tech string
}{
	{regexp.MustCompile(`^php[0-9.]*(-common|-fpm|-cli)?$`), "php"},
	{regexp.MustCompile(`^(openjdk-?[0-9]+-(jre|jdk).*|temurin-[0-9]+-(jre|jdk))$`), "java"},
	{regexp.MustCompile(`^nodejs(-current)?$`), "nodejs"},
	{regexp.MustCompile(`^postgresql-?[0-9]+$`), "postgresql"},
	{regexp.MustCompile(`^mariadb-server$`), "mariadb"},
	{regexp.MustCompile(`^mysql-(community-)?server$`), "mysql"},
	{regexp.MustCompile(`^mongodb-org-server$`), "mongodb"},
	{regexp.MustCompile(`^redis(-server)?$`), "redis"},
	{regexp.MustCompile(`^rabbitmq-server$`), "rabbitmq"},
	{regexp.MustCompile(`^nginx$`), "nginx"},
	{regexp.MustCompile(`^(apache2|httpd)$`), "apache"},
	{regexp.MustCompile(`^haproxy$`), "haproxy"},
	{regexp.MustCompile(`^caddy$`), "caddy"},
}

// Tech guesses the technology an image runs, such as "laravel" or "nginx", from its SBOM.
// It's empty when nothing in the image tells. The names are the frontend's icon names
// (frontend/src/lib/tech.ts).
//
// The most specific evidence wins: the app's framework, then the language of its own
// packages, then the servers and runtimes installed around it. A server that is one Go
// binary comes before Go and Rust, but after every other language.
func Tech(raw []byte) (string, error) {
	var bom struct {
		BOMFormat  string      `json:"bomFormat"`
		Components []component `json:"components"`
	}
	if err := json.Unmarshal(raw, &bom); err != nil {
		return "", fmt.Errorf("the SBOM isn't valid JSON: %w", err)
	}
	if bom.BOMFormat != "CycloneDX" {
		return "", fmt.Errorf("the SBOM isn't CycloneDX (got %q)", bom.BOMFormat)
	}

	libs := map[string]bool{}    // The app's own packages, as "ecosystem name"
	langs := map[string]bool{}   // The ecosystems they come from
	bundled := map[string]bool{} // Languages whose runtime's own packages are there
	osPkgs := map[string]bool{}
	server := ""
	for _, c := range bom.Components {
		if c.Type == "application" && c.property("Type") == "gobinary" {
			if helperPath.MatchString(c.Name) {
				continue // Buildpacks add small Go programs to every image
			}
			file := path.Base(c.Name)
			if tech := binaries[file]; tech != "" {
				server = tech
			} else if !helpers[file] && !strings.Contains(c.Name, "node_modules/") {
				langs["golang"] = true
			}
			continue
		}
		eco, name := c.library()
		switch eco {
		case "apk", "deb", "rpm":
			osPkgs[c.Name] = true
		case "golang", "": // Told by the binary they're in, above.
		default:
			file := c.property("FilePath")
			if strings.HasPrefix(file, "usr/src/wordpress/") || strings.Contains("/"+file, "/wp-content/") {
				return "wordpress", nil
			}
			if tech, ok := runtimePackage(eco, name, file); ok {
				bundled[tech] = true
				continue
			}
			langs[eco] = true
			libs[eco+" "+strings.ToLower(name)] = true
		}
	}

	for _, f := range frameworks {
		if libs[f.ecosystem+" "+f.name] {
			return f.tech, nil
		}
	}
	for _, l := range languages {
		// A server's image often has other Go tools beside it, such as Prometheus's promtool,
		// so the server is told before Go. Any other language is the app the server is for.
		if l.ecosystem == "golang" && server != "" {
			return server, nil
		}
		if langs[l.ecosystem] {
			return l.tech, nil
		}
	}
	for _, s := range osSoftware {
		for name := range osPkgs {
			if s.name.MatchString(name) {
				return s.tech, nil
			}
		}
	}
	// An app with no packages of its own, such as one bundled into a single file.
	for _, tech := range []string{"nodejs", "ruby", "python"} {
		if bundled[tech] {
			return tech, nil
		}
	}
	return "", nil
}

// envTechs are variables that base images set, and what they are images for. They're asked
// only when an image's packages tell nothing. That happens to a .NET app published as a
// single file: its libraries are packed inside the one executable, where no scanner reads
// them, and the image holds little else. Every .NET base image Microsoft publishes sets the
// first of these, down to the smallest, which holds only the system libraries .NET needs.
var envTechs = []struct{ name, tech string }{
	{"DOTNET_RUNNING_IN_CONTAINER", "dotnet"},
	{"DOTNET_VERSION", "dotnet"},
	{"ASPNET_VERSION", "dotnet"},
}

// EnvTech guesses what an image runs from the names of the environment variables its
// configuration sets. It's empty when they don't tell. See Tech, which is asked first.
func EnvTech(names []string) string {
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	for _, e := range envTechs {
		if set[e.name] {
			return e.tech
		}
	}
	return ""
}

// runtimePackage says whether a package came with its language's runtime rather than with
// the app: npm itself, Ruby's default gems, or pip and what's packed inside it. tech is
// empty when the package only came along with the OS.
func runtimePackage(ecosystem, name, file string) (tech string, ok bool) {
	switch ecosystem {
	case "npm":
		return "nodejs", strings.HasPrefix(file, "usr/local/lib/node_modules/") || strings.HasPrefix(file, "usr/lib/node_modules/") || strings.HasPrefix(file, "opt/yarn-")
	case "gem":
		if strings.HasPrefix(file, "usr/share/") {
			return "", true
		}
		// Without Bundler, an app's gems sit among the default ones.
		return "ruby", strings.Contains(file, "lib/ruby/gems/") && name != "rails" && name != "railties"
	case "pypi":
		if strings.HasPrefix(file, "usr/lib/python3") {
			return "", true
		}
		switch strings.ToLower(name) {
		case "pip", "setuptools", "wheel":
			return "python", true
		}
		// What pip packs inside itself is listed with no file of its own.
		return "", file == "" || strings.Contains(file, "/_vendor/")
	}
	return "", false
}
