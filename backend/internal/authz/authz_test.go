package authz

import "testing"

func TestPRBase(t *testing.T) {
	for name, want := range map[string]string{
		"staging-pr-12":        "staging",
		"staging-pr-12-2":      "staging",
		"eu-west-pr-3":         "eu-west",
		"staging":              "",
		"pr-12":                "",
		"staging-pr-":          "",
		"staging-pr-x":         "",
		"pre-prod-pr-4":        "pre-prod",
		"staging-print-pr-100": "staging-print",
	} {
		got, ok := PRBase(name)
		if got != want || ok != (want != "") {
			t.Errorf("%s: got %q %v", name, got, ok)
		}
	}
}

func TestEnvSetCoversPREnvironmentsOfItsEnvironments(t *testing.T) {
	s := &envSet{names: map[string]struct{}{}}
	s.add([]string{"staging"})
	if !s.covers("staging") || !s.covers("staging-pr-3") {
		t.Fatal("staging and its PR environments should be covered")
	}
	if s.covers("production-pr-3") || s.covers("staging2-pr-3") || s.covers("production") {
		t.Fatal("covers other environments")
	}
}
