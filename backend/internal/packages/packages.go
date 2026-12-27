// Package packages turns the private package registries an installation lists into what a
// buildpack build needs to install from them: the files each tool reads its login from, and
// the variables that point to a registry.
//
// A login only ever travels in a file or a sealed variable, never inside an address. Build
// tools copy addresses into what they make: Go records its proxy's address in the package
// list it leaves in the image.
package packages

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Kinds of registry.
const (
	NPM         = "npm"
	Maven       = "maven"
	NuGet       = "nuget"
	Go          = "go"
	PyPI        = "pypi"
	Cargo       = "cargo"
	Certificate = "certificate" // Not a registry: an internal authority to trust
)

var kinds = map[string]bool{NPM: true, Maven: true, NuGet: true, Go: true, PyPI: true, Cargo: true, Certificate: true}

// Registry is one entry, with its login in the clear.
type Registry struct {
	Kind    string
	Address string
	// Scope is an npm scope, such as @acme, whose packages come from here while the rest
	// come from elsewhere. For Cargo, it's the name repos give the registry.
	Scope       string
	Username    string // Empty signs in with Secret alone, as a token
	Secret      string
	Certificate string // PEM, for Certificate
}

var (
	npmScope  = regexp.MustCompile(`^@[a-z0-9~-][a-z0-9._~-]*$`)
	cargoName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
)

// Validate checks an entry and tidies it. It doesn't ask for a missing secret, since an
// edit may keep the saved one.
func (r *Registry) Validate() error {
	if !kinds[r.Kind] {
		return errors.New("choose what the registry holds")
	}
	if r.Kind == Certificate {
		r.Address, r.Scope, r.Username, r.Secret = "", "", "", ""
		if _, err := certificates(r.Certificate); err != nil {
			return err
		}
		r.Certificate = strings.TrimSpace(r.Certificate) + "\n"
		return nil
	}
	r.Certificate = ""
	r.Address = strings.TrimRight(strings.TrimPrefix(strings.TrimSpace(r.Address), "sparse+"), "/")
	u, err := url.Parse(r.Address)
	if err != nil || u.Host == "" || u.Scheme != "https" {
		return errors.New("enter the registry's address, starting with https://")
	}
	if u.User != nil {
		return errors.New("leave the login out of the address: build tools copy addresses into images. Enter it as the username and password")
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.ContainsFunc(r.Address, unicode.IsSpace) {
		return errors.New("enter the registry's address without a query, such as https://nexus.example.com/repository/npm")
	}
	r.Scope = strings.TrimSpace(r.Scope)
	switch r.Kind {
	case NPM:
		if r.Scope != "" && !npmScope.MatchString(r.Scope) {
			return errors.New("enter the npm scope with its @, such as @acme")
		}
	case Cargo:
		if !cargoName.MatchString(r.Scope) {
			return errors.New("enter the name your repos give this registry in .cargo/config.toml, such as acme")
		}
	default:
		r.Scope = ""
	}
	r.Username = strings.TrimSpace(r.Username)
	if r.Username == "" && r.Kind != NPM && r.Kind != Cargo {
		return errors.New("enter the username")
	}
	if len(r.Username) > 256 || len(r.Secret) > 8<<10 {
		return errors.New("the username or password is too long")
	}
	// Every file here is read line by line, so a line break would end the login early.
	if strings.ContainsFunc(r.Username+r.Secret, unicode.IsControl) {
		return errors.New("the username and password can't hold line breaks")
	}
	if r.netrc() && strings.ContainsFunc(r.Username+r.Secret, unicode.IsSpace) {
		return errors.New("the username and password can't hold spaces for this kind of registry")
	}
	return nil
}

// netrc says whether tools read this kind's login from a netrc file, which holds one login
// per host.
func (r Registry) netrc() bool { return r.Kind == Go || r.Kind == PyPI }

// Conflict says why two entries can't both be used, or "". Tools that share a netrc file
// find a login by host alone.
func Conflict(a, b Registry) string {
	if a.netrc() && b.netrc() && a.host() == b.host() && (a.Username != b.Username || a.Secret != b.Secret) {
		return fmt.Sprintf("Go and Python find their login by host, so both registries on %s need the same one", a.host())
	}
	return ""
}

func (r Registry) host() string {
	u, err := url.Parse(r.Address)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname()) // netrc names a machine, without its port
}

func (r Registry) basic() string {
	return base64.StdEncoding.EncodeToString([]byte(r.Username + ":" + r.Secret))
}

func certificates(text string) ([][]byte, error) {
	var out [][]byte
	rest := []byte(text)
	for {
		var b *pem.Block
		if b, rest = pem.Decode(rest); b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			return nil, errors.New("paste only certificates. A private key doesn't belong here")
		}
		if _, err := x509.ParseCertificate(b.Bytes); err != nil {
			return nil, errors.New("that certificate can't be read")
		}
		out = append(out, pem.EncodeToMemory(b))
	}
	if len(out) == 0 {
		return nil, errors.New("paste the certificate in PEM, starting with -----BEGIN CERTIFICATE-----")
	}
	return out, nil
}

// Files is what a build gets for the registries. sealed holds the logins, by the names the
// agent knows: "binding/<name>/<file>" for what a buildpack reads by its type, "env/<NAME>"
// for a variable that is itself a secret, "netrc", and "ca.pem". env holds variables that
// are safe to read.
func Files(regs []Registry) (sealed map[string][]byte, env map[string]string, err error) {
	sealed, env = map[string][]byte{}, map[string]string{}
	bind := func(name, kind, file string, body []byte) {
		sealed["binding/"+name+"/type"] = []byte(kind)
		sealed["binding/"+name+"/"+file] = body
	}
	var npmrc, yarnrc, netrc, ca bytes.Buffer
	seen := map[string]bool{}
	n := 0
	for _, r := range regs {
		switch r.Kind {
		case NPM:
			_, path, _ := strings.Cut(r.Address, "://")
			auth, value := "_auth", r.basic()
			if r.Username == "" {
				auth, value = "_authToken", r.Secret
			}
			key := "registry"
			if r.Scope != "" {
				key = r.Scope + ":registry"
			}
			fmt.Fprintf(&npmrc, "%s=%s/\n//%s/:%s=%s\n", key, r.Address, path, auth, value)
			fmt.Fprintf(&yarnrc, "%q %q\n%q %q\n%q true\n", key, r.Address+"/", "//"+path+"/:"+auth, value, "//"+path+"/:always-auth")
		case Maven:
			bind("aduana-maven", "maven", "settings.xml", mavenSettings(r))
		case NuGet:
			bind("aduana-nuget", "nugetconfig", "nuget.config", nugetConfig(r))
		case Go:
			env["GOPROXY"] = r.Address
		case PyPI:
			env["PIP_INDEX_URL"], env["UV_DEFAULT_INDEX"] = r.Address, r.Address
		case Cargo:
			name := "CARGO_REGISTRIES_" + strings.ToUpper(strings.ReplaceAll(r.Scope, "-", "_"))
			env[name+"_INDEX"] = "sparse+" + r.Address + "/"
			token := r.Secret
			if r.Username != "" {
				token = "Basic " + r.basic()
			}
			sealed["env/"+name+"_TOKEN"] = []byte(token)
		case Certificate:
			certs, err := certificates(r.Certificate)
			if err != nil {
				return nil, nil, err
			}
			for _, c := range certs {
				n++
				// Buildpacks want one certificate per file.
				bind("aduana-ca", "ca-certificates", fmt.Sprintf("ca-%d.pem", n), c)
				ca.Write(c)
			}
		}
		if r.netrc() && !seen[r.host()] {
			seen[r.host()] = true
			fmt.Fprintf(&netrc, "machine %s login %s password %s\n", r.host(), r.Username, r.Secret)
		}
	}
	if npmrc.Len() > 0 {
		bind("aduana-npm", "npmrc", ".npmrc", npmrc.Bytes())
		bind("aduana-yarn", "yarnrc", ".yarnrc", yarnrc.Bytes())
	}
	if netrc.Len() > 0 {
		sealed["netrc"] = netrc.Bytes()
	}
	if ca.Len() > 0 {
		sealed["ca.pem"] = ca.Bytes()
	}
	return sealed, env, nil
}

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// mavenSettings sends every download to the registry, which is how Nexus and Artifactory
// expect to be used: they fetch public packages themselves.
func mavenSettings(r Registry) []byte {
	return []byte(`<settings>
  <servers><server><id>aduana</id><username>` + escape(r.Username) + `</username><password>` + escape(r.Secret) + `</password></server></servers>
  <mirrors><mirror><id>aduana</id><mirrorOf>*</mirrorOf><url>` + escape(r.Address) + `</url></mirror></mirrors>
</settings>
`)
}

func nugetConfig(r Registry) []byte {
	return []byte(`<?xml version="1.0" encoding="utf-8"?>
<configuration>
  <packageSources><clear /><add key="aduana" value="` + escape(r.Address) + `" /></packageSources>
  <packageSourceCredentials><aduana><add key="Username" value="` + escape(r.Username) + `" /><add key="ClearTextPassword" value="` + escape(r.Secret) + `" /></aduana></packageSourceCredentials>
</configuration>
`)
}
