package tmpl

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func rabbit() Doc {
	d := Doc{Services: []Service{
		{Key: "s1", Name: "rabbitmq", Source: SourceImage, Image: "rabbitmq:4-management", TagInput: true,
			Spec: render.AppSpec{Port: 5672, Instances: render.Instances{Min: 3}, Deploy: render.DeploySpec{Workload: render.WorkloadStateful},
				Volume: &render.Volume{MountPath: "/var/lib/rabbitmq", SizeGi: 10},
				Network: render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "worker"}}}}}},
			Variables: []Variable{
				{Name: "RABBITMQ_ERLANG_COOKIE", Value: `${{ secret(32, "abcdef") }}`, Secret: true},
				{Name: "RABBITMQ_DEFAULT_USER", Description: "The admin user"},
				{Name: "RABBITMQ_DEFAULT_PASS", Value: "${{ secret(24) }}", Secret: true},
			}},
		{Key: "s2", Name: "worker", Source: SourceRepo, Repo: &Repo{URL: "https://git.example.com/acme/worker.git"},
			Spec: render.AppSpec{Port: 0},
			Variables: []Variable{
				{Name: "AMQP_HOST", Value: "${{ rabbitmq.E_PRIVATE_DOMAIN }}"},
				{Name: "AMQP_USER", Value: "${{ rabbitmq.RABBITMQ_DEFAULT_USER }}"},
				{Name: "DEBUG", Optional: true},
			}},
	}}
	d.Normalize()
	return d
}

func TestAValidTemplateHasNoProblems(t *testing.T) {
	d := rabbit()
	if p := d.Validate(); len(p) != 0 {
		t.Fatalf("problems: %+v", p)
	}
	if d.Services[0].Spec.Image != "" || d.Services[1].Repo.Dockerfile != "Dockerfile" {
		t.Fatalf("normalized: %+v", d.Services)
	}
	vars := d.Services[0].Variables
	if !vars[1].Required() || vars[0].Required() || d.Services[1].Variables[2].Required() {
		t.Fatal("required inputs")
	}
	if g := Generators(vars[0].Value); len(g) != 1 || g[0].Length != 32 || g[0].Charset != "abcdef" {
		t.Fatalf("generator: %+v", g)
	}
	if g := Generators(vars[2].Value); len(g) != 1 || g[0].Charset != DefaultCharset {
		t.Fatalf("default charset: %+v", g)
	}
}

func TestTemplateProblems(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*Doc)
		want   string
	}{
		{"no services", func(d *Doc) { d.Services = nil }, "at least one service"},
		{"duplicate names", func(d *Doc) { d.Services[1].Name = "rabbitmq" }, "two services are called rabbitmq"},
		{"bad name", func(d *Doc) { d.Services[0].Name = "Rabbit MQ" }, "service name"},
		{"no image", func(d *Doc) { d.Services[0].Image = "" }, "enter an image"},
		{"no repo", func(d *Doc) { d.Services[1].Repo.URL = "" }, "clone URL"},
		{"unknown service", func(d *Doc) { d.Services[1].Variables[0].Value = "${{ redis.E_PRIVATE_DOMAIN }}" }, "no service called redis"},
		{"unknown variable", func(d *Doc) { d.Services[1].Variables[0].Value = "${{ rabbitmq.NOPE }}" }, "has no variable called NOPE"},
		{"system variable it lacks", func(d *Doc) { d.Services[0].Variables[0].Value = "${{ worker.E_PRIVATE_DOMAIN }}" }, "doesn't have"},
		{"huge secret", func(d *Doc) { d.Services[0].Variables[0].Value = "${{ secret(999) }}" }, "1 to 256"},
		{"reserved name", func(d *Doc) { d.Services[0].Variables[1].Name = "E_APP_NAME" }, "set automatically"},
		{"peer elsewhere", func(d *Doc) {
			d.Services[0].Spec.Network.Ingress = []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: "e1", App: "x"}}}}
		}, "not a workload"},
		{"peer unknown", func(d *Doc) {
			d.Services[0].Spec.Network.Ingress = []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerApp, App: "nope"}}}}
		}, "isn't a service"},
		{"volume on stateless", func(d *Doc) { d.Services[0].Spec.Deploy = render.DeploySpec{} }, "runs as stateful"},
	} {
		d := rabbit()
		c.change(&d)
		d.Normalize()
		var all []string
		for _, p := range d.Validate() {
			all = append(all, p.Message)
		}
		if !strings.Contains(strings.Join(all, "\n"), c.want) {
			t.Errorf("%s: got %q, want %q", c.name, all, c.want)
		}
	}
}

func TestAServiceReferencesItsOwnSystemVariables(t *testing.T) {
	d := rabbit()
	d.Services[0].Variables = append(d.Services[0].Variables, Variable{Name: "RABBITMQ_NODENAME",
		Value: "rabbit@rabbitmq-0.rabbitmq-headless.${{ rabbitmq.E_APP_NAMESPACE }}.svc.cluster.local"})
	if p := d.Validate(); len(p) != 0 {
		t.Fatalf("problems: %+v", p)
	}
}

func TestShortFormFollowsTheServiceName(t *testing.T) {
	d := rabbit()
	d.Services[0].Variables = append(d.Services[0].Variables, Variable{Name: "NODES", Value: "rabbit@${{ E_APP_NAME }}-0.${{ E_APP_NAMESPACE }}"})
	d.Normalize()
	if p := d.Validate(); len(p) != 0 {
		t.Fatalf("problems: %+v", p)
	}
	d = Rename(d, map[string]string{"s1": "queue"})
	if got := d.Services[0].Variables[3].Value; got != "rabbit@${{ queue.E_APP_NAME }}-0.${{ queue.E_APP_NAMESPACE }}" {
		t.Fatalf("renamed: %s", got)
	}
}

func TestKeepKeysKeepsAServicesIdentity(t *testing.T) {
	prev := Doc{Services: []Service{{Key: "redis", Name: "redis-cluster"}, {Key: "w", Name: "worker"}}}
	next := Doc{Services: []Service{{Key: "redis-cluster", Name: "redis-cluster"}, {Key: "w", Name: "worker"}, {Key: "m", Name: "monitor"}}}
	got := KeepKeys(prev, next)
	if got.Services[0].Key != "redis" || got.Services[1].Key != "w" || got.Services[2].Key != "m" {
		t.Fatalf("keys: %+v", got.Services)
	}
	if next.Services[0].Key != "redis-cluster" {
		t.Fatal("the draft passed in was changed")
	}
	// A name that two services share can't be matched, and a key in use isn't taken twice.
	dup := Doc{Services: []Service{{Key: "a", Name: "x"}, {Key: "b", Name: "x"}}}
	if got := KeepKeys(dup, Doc{Services: []Service{{Key: "c", Name: "x"}}}); got.Services[0].Key != "c" {
		t.Fatalf("ambiguous: %+v", got.Services)
	}
}
