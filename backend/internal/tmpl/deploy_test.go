package tmpl

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func TestRenameRewritesReferencesAndRules(t *testing.T) {
	d := Rename(rabbit(), map[string]string{"s1": "queue"})
	if d.Services[0].Name != "queue" {
		t.Fatalf("name: %s", d.Services[0].Name)
	}
	if v := d.Services[1].Variables[0].Value; v != "${{ queue.E_PRIVATE_DOMAIN }}" {
		t.Fatalf("reference: %s", v)
	}
	if p := d.Services[0].Spec.Network.Ingress[0].Peers[0]; p.App != "worker" {
		t.Fatalf("unrelated peer changed: %+v", p)
	}
	d = Rename(d, map[string]string{"s2": "consumer"})
	if p := d.Services[0].Spec.Network.Ingress[0].Peers[0]; p.Kind != render.PeerApp || p.App != "consumer" {
		t.Fatalf("peer: %+v", p)
	}
	if p := Validate(d); len(p) != 0 {
		t.Fatalf("renamed template has problems: %+v", p)
	}
}

func Validate(d Doc) []Problem { return d.Validate() }

func TestResolveFillsInputsAndGeneratesSecrets(t *testing.T) {
	d := rabbit()
	r, missing := Resolve(d.Services[0], Inputs{Tag: "4.1-management"})
	if len(missing) != 1 || missing[0].Name != "RABBITMQ_DEFAULT_USER" {
		t.Fatalf("missing: %+v", missing)
	}
	if r.Image != "rabbitmq:4.1-management" {
		t.Fatalf("image: %s", r.Image)
	}
	cookie := r.Secrets["RABBITMQ_ERLANG_COOKIE"]
	if len(cookie) != 32 || strings.Trim(cookie, "abcdef") != "" {
		t.Fatalf("cookie: %q", cookie)
	}
	again, _ := Resolve(d.Services[0], Inputs{})
	if again.Secrets["RABBITMQ_ERLANG_COOKIE"] == cookie || again.Image != "rabbitmq:4-management" {
		t.Fatal("secrets must be generated fresh, and the tag defaults to the image's")
	}

	r, missing = Resolve(d.Services[0], Inputs{Variables: map[string]string{"RABBITMQ_DEFAULT_USER": "admin"}})
	if len(missing) != 0 || r.Variables["RABBITMQ_DEFAULT_USER"] != "admin" {
		t.Fatalf("typed: %+v %+v", r, missing)
	}

	// The worker's branch is asked for; its optional DEBUG is left out.
	w, missing := Resolve(d.Services[1], Inputs{})
	if len(missing) != 1 || missing[0].Name != "branch" {
		t.Fatalf("worker missing: %+v", missing)
	}
	if _, ok := w.Variables["DEBUG"]; ok {
		t.Fatal("an empty optional variable was set")
	}
	w, _ = Resolve(d.Services[1], Inputs{Branch: "main", Variables: map[string]string{"DEBUG": "1"}})
	if w.Branch != "main" || w.Variables["DEBUG"] != "1" || w.Variables["AMQP_HOST"] != "${{ rabbitmq.E_PRIVATE_DOMAIN }}" {
		t.Fatalf("worker: %+v", w)
	}
}

func TestWithTag(t *testing.T) {
	for in, want := range map[string]string{
		"rabbitmq:4":                     "rabbitmq:X",
		"rabbitmq":                       "rabbitmq:X",
		"registry:5000/acme/app:1.2":     "registry:5000/acme/app:X",
		"registry:5000/acme/app":         "registry:5000/acme/app:X",
		"ghcr.io/acme/app@sha256:abcdef": "ghcr.io/acme/app:X",
	} {
		if got := WithTag(in, "X"); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
