// Package logmask hides secrets that apps print in their logs. A rule is a regular
// expression; what it matches, or only its group named "secret", is the secret. A secret of
// 8 characters or more keeps its first 4 and ends in "***" (gh_token_12345 shows as
// gh_t***); a shorter one becomes "***".
//
// The same masking runs in two places: here, on lines aduana shows, and in each cluster's
// telemetry collector, on lines before they are stored or sent on. Both use RE2, so the
// masking is written once as a list of regular-expression replacements (Steps) that Go's
// regexp runs and that become OTTL replace_pattern statements, which run them the same way.
package logmask

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
)

// Rule is one pattern to mask.
type Rule struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
}

// Builtin is a rule every line goes through, whatever operators add.
type Builtin struct {
	Rule
	Example string `json:"example"` // A line it masks, to show people what it does
}

// Builtins are the common secrets, always masked. Values that only look secret by their
// key (password=…) keep the key and lose the value.
var Builtins = []Builtin{
	{Rule{"GitHub tokens", `\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{22,})`}, "cloning with ghp_R2d2C3poL8x9Wq7Zk4Yt6Uv1Ab5Cd3Ef0Gh"},
	{Rule{"GitLab tokens", `\bglpat-[A-Za-z0-9_-]{20,}`}, "using glpat-xR4n9Qe2Lm7Tz1Vb8Kc3W"},
	{Rule{"Slack tokens", `\bxox[abeprs]-[A-Za-z0-9-]{10,}`}, "posting with xoxb-1234567890-abcdefghij"},
	{Rule{"AWS access key IDs", `\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`}, "signing as AKIAIOSFODNN7EXAMPLE"},
	{Rule{"Google API keys", `\bAIza[0-9A-Za-z_-]{35}`}, "maps key AIzaSyA1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q"},
	{Rule{"Stripe keys", `\b(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{16,}`}, "charging with sk_live_4eC39HqLyjWDarjtT1zdp7dc"},
	{Rule{"AI API keys", `\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}`}, "calling the model with sk-ant-api03-Xy7Lm2Qr9Tz4Vb8Nc1Wd"},
	{Rule{"JSON Web Tokens", `\beyJ[A-Za-z0-9_-]{5,}\.eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`}, "session eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI0MiJ9.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
	{Rule{"Authorization headers", `(?i)\bauthorization["']?\s*[:=]\s*["']?(?:(?:bearer|basic|token)\s+)?(?P<secret>[^\s"',;]+)`}, "Authorization: Bearer 9f8e7d6c5b4a3210"},
	{Rule{"Bearer tokens", `\bBearer\s+(?P<secret>[A-Za-z0-9._~+/-]+=*)`}, "sent Bearer 9f8e7d6c5b4a3210 upstream"},
	{Rule{"Passwords in URLs", `\b[A-Za-z][A-Za-z0-9+.-]*://[^\s:/@]+:(?P<secret>[^\s/@]+)@`}, "connecting to postgres://app:hunter2hunter2@db:5432/app"},
	{Rule{"Secret-looking keys", `(?i)\b[\w.-]*?(?:password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)["']?\s*[:=]\s*["']?(?P<secret>[^\s"'&,;}\]]+)`}, `{"user":"ana","password":"correct-horse-battery"}`},
	{Rule{"Private key blocks", `(?m)^\s*[A-Za-z0-9+/]{64}\s*$`}, "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"},
}

// The marker characters wrap a secret between a rule finding it and its masking. They are
// in Unicode's private use area: nothing prints them, and YAML and OTTL take them as text.
const (
	openMark  = "\uE000"
	closeMark = "\uE001"
	// In patterns, written as escapes.
	openRe  = `\x{E000}`
	closeRe = `\x{E001}`
	inside  = `[^\x{E000}\x{E001}]`
)

const (
	// MaxRules is how many rules operators may add.
	MaxRules = 50
	// MaxPatternLength is the longest pattern, in bytes.
	MaxPatternLength = 300
	// MaxNameLength is the longest name, in characters.
	MaxNameLength = 80

	secretGroup = "secret"
	preGroup    = "aduana_pre"
	postGroup   = "aduana_post"
)

// Step is one regular-expression replacement, with Go's expansion of $name in Replacement.
type Step struct {
	Pattern     string
	Replacement string
}

// collapse turns a wrapped secret into its masked form. A secret already masked, as a line
// that was masked when stored and is shown again, stays as it is, as does what is left of
// one when a rule stopped at its "***".
var collapse = []Step{
	{openRe + `(` + inside + `{0,4})` + closeRe + `(\*\*\*)`, "${1}${2}"},
	{openRe + `(` + inside + `{0,4}\*\*\*)` + closeRe, "${1}"},
	{openRe + `(` + inside + `{4})` + inside + `{4,}` + closeRe, "${1}***"},
	{openRe + inside + `*` + closeRe, "***"},
}

// Validate checks a pattern an operator wrote. The error is written for them, in lower case
// like the API's other errors.
func Validate(pattern string) error {
	_, err := wrap(pattern)
	return err
}

// wrap is the step that marks what a rule matches as a secret.
func wrap(pattern string) (Step, error) {
	if strings.TrimSpace(pattern) == "" || len(pattern) > MaxPatternLength || strings.ContainsAny(pattern, "\r\n") {
		return Step{}, fmt.Errorf("the pattern must be one line of at most %d characters", MaxPatternLength)
	}
	if strings.ContainsAny(pattern, openMark+closeMark) {
		return Step{}, errors.New("the pattern can't contain the characters U+E000 or U+E001")
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return Step{}, errors.New("the pattern isn't a valid regular expression")
	}
	if re.MatchString("") {
		return Step{}, errors.New("the pattern matches empty text, so it would mask between every character. Make it match at least one character")
	}
	for _, n := range re.SubexpNames() {
		if n == preGroup || n == postGroup {
			return Step{}, fmt.Errorf("the group name %q is reserved", n)
		}
	}
	if re.SubexpIndex(secretGroup) < 0 {
		return Step{Pattern: pattern, Replacement: openMark + "${0}" + closeMark}, nil
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return Step{}, errors.New("the pattern isn't a valid regular expression")
	}
	subs := []*syntax.Regexp{parsed}
	if parsed.Op == syntax.OpConcat {
		subs = parsed.Sub
	}
	at := -1
	for i, s := range subs {
		if s.Op == syntax.OpCapture && s.Name == secretGroup {
			at = i
		}
	}
	if at < 0 {
		return Step{}, errors.New(`the "secret" group can't be inside another group, a repetition or a choice (|). Put it at the top level of the pattern`)
	}
	part := func(rs []*syntax.Regexp) string {
		switch len(rs) {
		case 0:
			return ""
		case 1:
			return rs[0].String()
		}
		return (&syntax.Regexp{Op: syntax.OpConcat, Sub: rs}).String()
	}
	rewritten := `(?P<` + preGroup + `>` + part(subs[:at]) + `)` + subs[at].String() + `(?P<` + postGroup + `>` + part(subs[at+1:]) + `)`
	if _, err := regexp.Compile(rewritten); err != nil {
		return Step{}, errors.New("the pattern isn't a valid regular expression")
	}
	return Step{Pattern: rewritten, Replacement: "${" + preGroup + "}" + openMark + "${" + secretGroup + "}" + closeMark + "${" + postGroup + "}"}, nil
}

// Steps is the masking for the built-in rules and then extra, in order. A rule that
// doesn't validate is left out: it was checked when it was saved.
func Steps(extra []Rule) []Step {
	out := []Step{{`[` + openRe + closeRe + `]`, ""}}
	rules := make([]Rule, 0, len(Builtins)+len(extra))
	for _, b := range Builtins {
		rules = append(rules, b.Rule)
	}
	rules = append(rules, extra...)
	for _, r := range rules {
		w, err := wrap(r.Pattern)
		if err != nil {
			continue
		}
		// Each rule's secrets are masked before the next rule looks, so no secret is
		// ever inside another.
		out = append(out, w)
		out = append(out, collapse...)
	}
	return out
}

// Masker masks lines with a fixed set of rules. The zero value and nil mask nothing.
type Masker struct {
	steps []compiled
}

type compiled struct {
	re          *regexp.Regexp
	replacement string
	literal     string // A literal the pattern needs, to skip it on lines without one
}

// New compiles the built-in rules and extra.
func New(extra []Rule) *Masker {
	m := &Masker{}
	for _, s := range Steps(extra) {
		re := regexp.MustCompile(s.Pattern)
		prefix, _ := re.LiteralPrefix()
		m.steps = append(m.steps, compiled{re: re, replacement: s.Replacement, literal: prefix})
	}
	return m
}

// Mask returns line with its secrets masked.
func (m *Masker) Mask(line string) string {
	if m == nil {
		return line
	}
	for _, s := range m.steps {
		if s.literal != "" && !strings.Contains(line, s.literal) {
			continue
		}
		line = s.re.ReplaceAllString(line, s.replacement)
	}
	return line
}

// OTTL is the masking as OTTL statements for the log context of a collector's transform
// processor.
func OTTL(extra []Rule) []string {
	steps := Steps(extra)
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = `replace_pattern(log.body, ` + ottlString(s.Pattern) + `, ` + ottlString(s.Replacement) + `)`
	}
	return out
}

// ottlString writes s as an OTTL string literal.
func ottlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
