package packages

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"math/big"
	"strings"
	"testing"
	"time"
)

const secret = `p<a>&"s$`

func testCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Internal"}, NotAfter: time.Now().Add(time.Hour), IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestFilesForEachTool(t *testing.T) {
	cert := testCert(t)
	regs := []Registry{
		{Kind: NPM, Address: "https://nexus.corp/npm", Username: "ci", Secret: secret},
		{Kind: NPM, Address: "https://npm.acme.dev", Scope: "@acme", Secret: "tok"},
		{Kind: Maven, Address: "https://nexus.corp/maven", Username: "ci", Secret: secret},
		{Kind: NuGet, Address: "https://nexus.corp/nuget/index.json", Username: "ci", Secret: secret},
		{Kind: Go, Address: "https://nexus.corp:8443/go", Username: "ci", Secret: "plain"},
		{Kind: PyPI, Address: "https://nexus.corp:8443/pypi/simple", Username: "ci", Secret: "plain"},
		{Kind: Cargo, Address: "https://nexus.corp/cargo", Scope: "acme-crates", Username: "ci", Secret: "plain"},
		{Kind: Certificate, Certificate: cert + cert},
	}
	for i := range regs {
		if err := regs[i].Validate(); err != nil {
			t.Fatalf("%+v: %v", regs[i], err)
		}
	}
	sealed, env, err := Files(regs)
	if err != nil {
		t.Fatal(err)
	}
	npmrc := string(sealed["binding/aduana-npm/.npmrc"])
	for _, want := range []string{
		"registry=https://nexus.corp/npm/\n//nexus.corp/npm/:_auth=" + base64.StdEncoding.EncodeToString([]byte("ci:"+secret)) + "\n",
		"@acme:registry=https://npm.acme.dev/\n//npm.acme.dev/:_authToken=tok\n",
	} {
		if !strings.Contains(npmrc, want) {
			t.Errorf(".npmrc lacks %q:\n%s", want, npmrc)
		}
	}
	var settings struct {
		Password string `xml:"servers>server>password"`
		Mirror   string `xml:"mirrors>mirror>url"`
	}
	if err := xml.Unmarshal(sealed["binding/aduana-maven/settings.xml"], &settings); err != nil || settings.Password != secret || settings.Mirror != "https://nexus.corp/maven" {
		t.Errorf("settings.xml: %+v, %v", settings, err)
	}
	if err := xml.Unmarshal(sealed["binding/aduana-nuget/nuget.config"], new(struct{ XMLName xml.Name })); err != nil {
		t.Errorf("nuget.config: %v", err)
	}
	if got := string(sealed["netrc"]); got != "machine nexus.corp login ci password plain\n" {
		t.Errorf("netrc: %q", got)
	}
	if got := string(sealed["env/CARGO_REGISTRIES_ACME_CRATES_TOKEN"]); !strings.HasPrefix(got, "Basic ") {
		t.Errorf("Cargo token: %q", got)
	}
	if string(sealed["binding/aduana-ca/type"]) != "ca-certificates" || sealed["binding/aduana-ca/ca-2.pem"] == nil || strings.Count(string(sealed["ca.pem"]), "BEGIN") != 2 {
		t.Error("the certificates aren't one per file, and together in ca.pem")
	}
	if env["GOPROXY"] != "https://nexus.corp:8443/go" || env["CARGO_REGISTRIES_ACME_CRATES_INDEX"] != "sparse+https://nexus.corp/cargo/" || env["PIP_INDEX_URL"] == "" {
		t.Errorf("env: %v", env)
	}
	// What isn't sealed can be read in the cluster, and ends up in images and logs.
	for k, v := range env {
		for _, login := range []string{secret, "plain", "tok", "ci"} {
			if v == login || strings.Contains(v, ":"+login+"@") || strings.Contains(v, base64.StdEncoding.EncodeToString([]byte("ci:"+login))) {
				t.Errorf("%s holds a login: %s", k, v)
			}
		}
	}
}

func TestValidate(t *testing.T) {
	ok := Registry{Kind: PyPI, Address: " https://nexus.corp/simple/ ", Username: "ci", Secret: "s", Scope: "dropped"}
	if err := ok.Validate(); err != nil || ok.Address != "https://nexus.corp/simple" || ok.Scope != "" {
		t.Fatalf("%+v, %v", ok, err)
	}
	for name, bad := range map[string]Registry{
		"a login in the address": {Kind: Go, Address: "https://ci:pw@nexus.corp/go", Username: "ci", Secret: "s"},
		"no TLS":                 {Kind: NPM, Address: "http://nexus.corp/npm", Secret: "s"},
		"no username":            {Kind: Maven, Address: "https://nexus.corp/maven", Secret: "s"},
		"a line break":           {Kind: NPM, Address: "https://nexus.corp/npm", Secret: "a\nregistry=https://evil"},
		"a space in a netrc":     {Kind: Go, Address: "https://nexus.corp/go", Username: "ci", Secret: "a machine evil"},
		"a bad scope":            {Kind: NPM, Address: "https://nexus.corp/npm", Scope: "acme", Secret: "s"},
		"an unnamed Cargo one":   {Kind: Cargo, Address: "https://nexus.corp/cargo", Secret: "s"},
		"an unknown kind":        {Kind: "gem", Address: "https://nexus.corp/gem", Secret: "s"},
		"a private key":          {Kind: Certificate, Certificate: "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"},
		"not a certificate":      {Kind: Certificate, Certificate: "hello"},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOneLoginPerHostForNetrc(t *testing.T) {
	a := Registry{Kind: Go, Address: "https://nexus.corp/go", Username: "ci", Secret: "one"}
	b := Registry{Kind: PyPI, Address: "https://NEXUS.corp:8443/simple", Username: "ci", Secret: "two"}
	if Conflict(a, b) == "" {
		t.Error("one of the logins would be lost")
	}
	b.Secret = "one"
	if Conflict(a, b) != "" || Conflict(a, Registry{Kind: NPM, Address: "https://nexus.corp/npm", Username: "x", Secret: "y"}) != "" {
		t.Error("refused logins that can live together")
	}
}
