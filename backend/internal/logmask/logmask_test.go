package logmask

import (
	"regexp"
	"strings"
	"testing"
)

func TestBuiltinsMaskTheirExamples(t *testing.T) {
	m := New(nil)
	for _, b := range Builtins {
		if err := Validate(b.Pattern); err != nil {
			t.Errorf("%s: %v", b.Name, err)
			continue
		}
		got := m.Mask(b.Example)
		if !strings.Contains(got, "***") || got == b.Example {
			t.Errorf("%s: %q was not masked: %q", b.Name, b.Example, got)
		}
	}
}

func TestMask(t *testing.T) {
	m := New([]Rule{{Name: "test tokens", Pattern: `gh_token_\w+`}})
	cases := map[string]string{
		"token gh_token_12345 used":                            "token gh_t*** used",
		"cloning with ghp_R2d2C3poL8x9Wq7Zk4Yt6Uv1Ab5Cd3Ef0Gh": "cloning with ghp_***",
		`{"user":"ana","password":"correct-horse-battery"}`:    `{"user":"ana","password":"corr***"}`,
		"password=abc":                                       "password=***",
		"DB_PASSWORD: hunter2hunter2":                        "DB_PASSWORD: hunt***",
		"Authorization: Bearer 9f8e7d6c5b4a3210":             "Authorization: Bearer 9f8e***",
		"sent Bearer 9f8e7d6c5b4a3210 upstream":              "sent Bearer 9f8e*** upstream",
		"connecting to postgres://app:hunter2hunter2@db/app": "connecting to postgres://app:hunt***@db/app",
		"GET /cb?code=1&access_token=abcdefghijkl&x=1":       "GET /cb?code=1&access_token=abcd***&x=1",
		"max_tokens=100 used 42 tokens":                      "max_tokens=100 used 42 tokens",
		"nothing to see here\n":                              "nothing to see here\n",
		"session eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI0MiJ9.sig":  "session eyJh***",
		"marker   left":                                    "marker   left",
	}
	for in, want := range cases {
		if got := m.Mask(in); got != want {
			t.Errorf("Mask(%q) = %q, want %q", in, got, want)
		}
	}
}

// Lines masked when stored are masked again when shown: that must change nothing.
func TestMaskIsIdempotent(t *testing.T) {
	m := New([]Rule{{Name: "test tokens", Pattern: `gh_token_\w+`}})
	lines := []string{"gh_token_12345", "Authorization: Bearer 9f8e7d6c5b4a3210", `"password": "hunter2hunter2", "token": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI0MiJ9.sig"`, "password=abc", "sk_live_4eC39HqLyjWDarjtT1zdp7dc"}
	for _, l := range append(lines, func() []string {
		var ex []string
		for _, b := range Builtins {
			ex = append(ex, b.Example)
		}
		return ex
	}()...) {
		once := m.Mask(l)
		if twice := m.Mask(once); twice != once {
			t.Errorf("masking %q again changed %q to %q", l, once, twice)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := []string{`gh_token_\w+`, `api=(?P<secret>\w+)`, `(?i)key:\s*(?P<secret>\S+)\s`, `(?P<secret>\d{6})`}
	for _, p := range ok {
		if err := Validate(p); err != nil {
			t.Errorf("Validate(%q) = %v", p, err)
		}
	}
	bad := []string{"", "  ", `(`, `a*`, `x|y*`, `(a(?P<secret>b))`, `a(?P<secret>b)|c`, `(?P<secret>a)+`, `(?P<aduana_pre>a)`, "a\nb", strings.Repeat("a", MaxPatternLength+1)}
	for _, p := range bad {
		if err := Validate(p); err == nil {
			t.Errorf("Validate(%q) passed", p)
		}
	}
}

func TestSecretGroupKeepsItsSurroundings(t *testing.T) {
	m := New([]Rule{{Name: "pin", Pattern: `(?i)pin\s+(?P<secret>\d+)(?P<rest>\s+ok)`}})
	if got, want := m.Mask("PIN 1234 ok"), "PIN *** ok"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := m.Mask("pin 123456789 ok"), "pin 1234*** ok"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The collector runs each step with OTTL's replace_pattern, which reads the pattern and the
// replacement from string literals and runs Go's ReplaceAllString with them. Decoding the
// literals and doing the same must give what Mask gives.
func TestOTTLMatchesMask(t *testing.T) {
	extra := []Rule{{Name: "test tokens", Pattern: `gh_token_\w+`}, {Name: "pin", Pattern: `pin=(?P<secret>\d+)`}}
	statement := regexp.MustCompile(`^replace_pattern\(log\.body, ("(?:\\.|[^\\"])*"), ("(?:\\.|[^\\"])*")\)$`)
	unquote := func(s string) string {
		return strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(s[1 : len(s)-1])
	}
	type step struct {
		re   *regexp.Regexp
		repl string
	}
	var steps []step
	for _, s := range OTTL(extra) {
		m := statement.FindStringSubmatch(s)
		if m == nil {
			t.Fatalf("not a replace_pattern statement: %s", s)
		}
		steps = append(steps, step{regexp.MustCompile(unquote(m[1])), unquote(m[2])})
	}
	masker := New(extra)
	lines := []string{"gh_token_12345 and pin=4321 and pin=123456789", `{"password":"a\"b"}`, "x"}
	for _, b := range Builtins {
		lines = append(lines, b.Example)
	}
	for _, l := range lines {
		got := l
		for _, s := range steps {
			got = s.re.ReplaceAllString(got, s.repl)
		}
		if want := masker.Mask(l); got != want {
			t.Errorf("%q: collector gives %q, Mask gives %q", l, got, want)
		}
	}
}

func TestNilMaskerMasksNothing(t *testing.T) {
	var m *Masker
	if got := m.Mask("password=hunter2"); got != "password=hunter2" {
		t.Errorf("got %q", got)
	}
}
