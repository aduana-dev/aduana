package render

import (
	"encoding/json"
	"strings"
	"testing"
)

func named(name string, n NetworkSpec) App {
	return app(func(a *App) { a.ID, a.Name, a.Spec.Network = "id-"+name, name, n })
}

func TestPoliciesRenderLikeKubernetes(t *testing.T) {
	e := env
	e.Destinations = map[string]Destination{"11111111-1111-1111-1111-111111111111": {CIDRs: []string{"10.9.0.10/32", "10.9.0.11/32"}}}
	a := named("checkout", NetworkSpec{
		Ingress: []PolicyRule{{
			Peers: []Peer{{Kind: PeerApp, App: "web", Ports: []PolicyPort{{Protocol: "TCP", Port: 8080}, {Protocol: "TCP", Port: 9000, EndPort: 9100}}}, {Kind: PeerSelector, NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"team": "ops"}},
				PodSelector: &LabelSelector{MatchExpressions: []LabelExpression{{Key: "tier", Operator: "In", Values: []string{"monitoring"}}}}}},
		}},
		EgressRestricted: true,
		Egress: []PolicyRule{
			{Peers: []Peer{{Kind: PeerCIDR, CIDR: "10.0.0.0/8", Except: []string{"10.1.0.0/16"}}}},
			{Peers: []Peer{{Kind: PeerDestination, Destination: "11111111-1111-1111-1111-111111111111", Ports: []PolicyPort{{Protocol: "TCP", Port: 8081}}}}},
		},
	})
	p, err := EnvironmentBundle(e, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	objs := decodeAll(t, p.Manifests)
	in, _ := json.Marshal(objs["NetworkPolicy/checkout-ingress"]["spec"])
	for _, want := range []string{`"app.kubernetes.io/name":"web"`, `"team":"ops"`, `"operator":"In"`, `"endPort":9100`} {
		if !strings.Contains(string(in), strings.ReplaceAll(want, "app.kubernetes.io/name", labelApp)) {
			t.Errorf("ingress is missing %s: %s", want, in)
		}
	}
	out, _ := json.Marshal(objs["NetworkPolicy/checkout-egress"]["spec"])
	for _, want := range []string{"kube-dns", `"except":["10.1.0.0/16"]`, "10.9.0.10/32", "10.9.0.11/32", `"port":8081`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("egress is missing %s: %s", want, out)
		}
	}

	// A destination that's gone fails the render instead of silently opening nothing.
	e.Destinations = nil
	if _, err := EnvironmentBundle(e, []App{a}, "c1", 1); err == nil {
		t.Fatal("rendered a missing destination")
	}
}

func TestLinksFollowWhatTheClusterEnforces(t *testing.T) {
	toDB := []PolicyRule{{Peers: []Peer{{Kind: PeerApp, App: "db"}}}}
	web := named("web", NetworkSpec{Egress: []PolicyRule{{Peers: []Peer{{Kind: PeerApp, App: "api"}, {Kind: PeerApp, App: "db"}}}}})
	api := named("api", NetworkSpec{Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerApp, App: "web"}}}}, Egress: toDB})
	// Every pod in the namespace, by an empty pod selector.
	db := named("db", NetworkSpec{Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector, PodSelector: &LabelSelector{}}}}}})
	// Restricted egress that doesn't name db.
	worker := named("worker", NetworkSpec{EgressRestricted: true, Egress: []PolicyRule{{Peers: []Peer{{Kind: PeerApp, App: "api"}}}}})
	// A selector for another namespace doesn't match apps here.
	cache := named("cache", NetworkSpec{Egress: toDB, Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector, NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "other"}}}}}}})

	got := map[string]string{}
	for _, l := range Links(env, []App{web, api, db, worker, cache}) {
		got[l.From+">"+l.To] = l.State
	}
	want := map[string]string{
		"web>api": "open", "web>db": "open", "api>db": "open", "cache>db": "open",
		"worker>db": "ingress-only", "worker>api": "egress-only",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("links: %v", got)
	}
}

func TestOldNetworkSettingsStillRead(t *testing.T) {
	var n NetworkSpec
	if err := json.Unmarshal([]byte(`{"allowFromEnvironment":true,"restrictEgress":true,"egressAllow":[{"cidr":"10.0.0.0/8","port":5432}]}`), &n); err != nil {
		t.Fatal(err)
	}
	if len(n.Ingress) != 1 || !n.EgressRestricted || len(n.Egress) != 1 || n.Egress[0].Peers[0].Ports[0].Port != 5432 {
		t.Fatalf("converted: %+v", n)
	}
}

func TestNetworkValidation(t *testing.T) {
	bad := map[string]NetworkSpec{
		"no peers":          {Ingress: []PolicyRule{{}}},
		"bad cidr":          {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerCIDR, CIDR: "10.0.0.1"}}}}},
		"except outside":    {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerCIDR, CIDR: "10.0.0.0/8", Except: []string{"192.168.0.0/16"}}}}}},
		"except not small":  {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerCIDR, CIDR: "10.0.0.0/8", Except: []string{"10.0.0.0/8"}}}}}},
		"bad range":         {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerApp, App: "web", Ports: []PolicyPort{{Port: 9000, EndPort: 8000}}}}}}},
		"bad operator":      {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector, PodSelector: &LabelSelector{MatchExpressions: []LabelExpression{{Key: "a", Operator: "Is"}}}}}}}},
		"in without values": {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector, PodSelector: &LabelSelector{MatchExpressions: []LabelExpression{{Key: "a", Operator: "In"}}}}}}}},
		"empty selector":    {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector}}}}},
		"bad destination":   {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerDestination, Destination: "nexus"}}}}},
		"workload no app":   {Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerWorkload, Environment: "11111111-1111-1111-1111-111111111111"}}}}},
		"bad kind":          {Ingress: []PolicyRule{{Peers: []Peer{{Kind: "everyone"}}}}},
	}
	for name, n := range bad {
		s := AppSpec{Image: "nginx", Network: n}
		s.Normalize()
		if err := s.Validate(nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPortsArePerPeer(t *testing.T) {
	// Saved when ports belonged to the rule: they move onto each peer.
	var r PolicyRule
	if err := json.Unmarshal([]byte(`{"peers":[{"kind":"app","app":"a"},{"kind":"app","app":"b","ports":[{"protocol":"UDP","port":53}]}],"ports":[{"protocol":"TCP","port":80}]}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Peers[0].Ports[0].Port != 80 || r.Peers[1].Ports[0].Port != 53 {
		t.Fatalf("legacy ports: %+v", r)
	}

	// Peers with different ports become separate Kubernetes rules; equal ones share one.
	tcp := []PolicyPort{{Protocol: "TCP", Port: 5432}}
	a := named("checkout", NetworkSpec{Ingress: []PolicyRule{{Peers: []Peer{
		{Kind: PeerApp, App: "web", Ports: tcp},
		{Kind: PeerApp, App: "api"},
		{Kind: PeerApp, App: "jobs", Ports: tcp},
	}}}})
	p, err := EnvironmentBundle(env, []App{a}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	rules := decodeAll(t, p.Manifests)["NetworkPolicy/checkout-ingress"]["spec"].(map[string]any)["ingress"].([]any)
	if len(rules) != 2 {
		t.Fatalf("rules: %v", rules)
	}
	first := rules[0].(map[string]any)
	if len(first["from"].([]any)) != 2 || first["ports"] == nil || rules[1].(map[string]any)["ports"] != nil {
		t.Fatalf("grouping: %v", rules)
	}
}

func TestWorkloadPeersStayInTheEnvironment(t *testing.T) {
	const other = "22222222-2222-2222-2222-222222222222"
	e := env
	e.ID = "11111111-1111-1111-1111-111111111111"
	web := named("web", NetworkSpec{Egress: []PolicyRule{{Peers: []Peer{{Kind: PeerApp, App: "api"}}}}})
	api := named("api", NetworkSpec{Ingress: []PolicyRule{
		{Peers: []Peer{{Kind: PeerWorkload, Environment: e.ID, App: "web"}}},    // Same environment, one app
		{Peers: []Peer{{Kind: PeerWorkload, Environment: other, App: AllApps}}}, // Another environment, from an older rule
	}})
	p, err := EnvironmentBundle(e, []App{web, api}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	rules := decodeAll(t, p.Manifests)["NetworkPolicy/api-ingress"]["spec"].(map[string]any)["ingress"].([]any)
	if len(rules) != 1 {
		t.Fatalf("a rule naming another environment was rendered (it would allow everyone): %v", rules)
	}
	raw, _ := json.Marshal(rules)
	if want := `"podSelector":{"matchLabels":{"` + labelApp + `":"web"}}`; !strings.Contains(string(raw), want) {
		t.Errorf("missing %s in %s", want, raw)
	}
	if strings.Contains(string(raw), "namespaceSelector") {
		t.Errorf("a workload rule reached outside the namespace: %s", raw)
	}
	links := Links(e, []App{web, api})
	if len(links) != 1 || links[0].From != "web" || links[0].State != "open" {
		t.Fatalf("links: %+v", links)
	}
	if nodes, ext := ExternalLinks(e, []App{web, api}, nil, nil); len(nodes) != 0 || len(ext) != 0 {
		t.Fatalf("external: %+v %+v", nodes, ext)
	}
}

func TestNamespaceSelectorsSkipOtherEnvironments(t *testing.T) {
	all := Peer{Kind: PeerSelector, NamespaceSelector: &LabelSelector{}, PodSelector: &LabelSelector{MatchLabels: map[string]string{"tier": "web"}}}
	ops := Peer{Kind: PeerSelector, NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"team": "ops"}}}
	api := named("api", NetworkSpec{Ingress: []PolicyRule{{Peers: []Peer{all}}, {Peers: []Peer{ops}}}})
	p, err := EnvironmentBundle(env, []App{api}, "c1", 1)
	if err != nil {
		t.Fatal(err)
	}
	rules := decodeAll(t, p.Manifests)["NetworkPolicy/api-ingress"]["spec"].(map[string]any)["ingress"].([]any)
	raw, _ := json.Marshal(rules)
	// Every namespace but aduana's, plus this one, which every namespace includes.
	notAduana := `"namespaceSelector":{"matchExpressions":[{"key":"` + labelProject + `","operator":"DoesNotExist"}]}`
	if !strings.Contains(string(raw), notAduana+`,"podSelector":{"matchLabels":{"tier":"web"}}`) ||
		!strings.Contains(string(raw), `{"podSelector":{"matchLabels":{"tier":"web"}}}`) {
		t.Errorf("all namespaces: %s", raw)
	}
	// A selector that can't match this namespace gets no peer for it.
	if !strings.Contains(string(raw), `"namespaceSelector":{"matchExpressions":[{"key":"`+labelProject+`","operator":"DoesNotExist"}],"matchLabels":{"team":"ops"}}`) ||
		strings.Count(string(raw), `{"podSelector":`) != 1 {
		t.Errorf("team=ops: %s", raw)
	}
	// Another environment's policy naming this one is left off the canvas.
	other := ObservedPolicy{Namespace: "billing-prod", Name: "x", NamespaceLabels: map[string]string{labelProject: "billing"},
		Spec: observedSpec{Egress: []observedRule{{To: []observedPeer{{NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": env.Namespace}}}}}}}}
	if nodes, _ := ExternalLinks(env, []App{named("web", NetworkSpec{})}, []ObservedPolicy{other}, nil); len(nodes) != 0 {
		t.Fatalf("another environment showed: %+v", nodes)
	}
}

func TestWithDefaultEgress(t *testing.T) {
	// Egress is always restricted, so a spec without rules gets the defaults too.
	empty := NetworkSpec{}
	if got := empty.WithDefaultEgress([]string{"a"}); !got.EgressRestricted || len(got.Egress) != 1 {
		t.Fatalf("defaults not added: %+v", got)
	}
	own := Peer{Kind: PeerDestination, Destination: "a", Ports: []PolicyPort{{Protocol: "TCP", Port: 443}}}
	n := NetworkSpec{EgressRestricted: true, Egress: []PolicyRule{{Peers: []Peer{own}}}}
	got := n.WithDefaultEgress([]string{"a", "b"})
	if len(got.Egress) != 2 || len(got.Egress[1].Peers) != 1 || got.Egress[1].Peers[0].Destination != "b" || len(got.Egress[1].Peers[0].Ports) != 0 {
		t.Fatalf("defaults: %+v", got.Egress)
	}
	if len(n.Egress) != 1 {
		t.Fatal("the original spec was changed")
	}
}

func TestExceptsWithin(t *testing.T) {
	got := ExceptsWithin("10.0.0.0/8", []string{"10.1.0.0/16", "10.0.0.0/8", "192.168.0.0/16", "::1/128"})
	if len(got) != 1 || got[0] != "10.1.0.0/16" {
		t.Fatalf("got %v", got)
	}
}

func TestLinksCarryAddresses(t *testing.T) {
	e := env
	web := named("web", NetworkSpec{Egress: []PolicyRule{{Peers: []Peer{
		{Kind: PeerApp, App: "api"},
		{Kind: PeerDestination, Destination: "d1", Ports: []PolicyPort{{Protocol: "TCP", Port: 9000}}},
	}}}})
	api := named("api", NetworkSpec{Ingress: []PolicyRule{
		{Peers: []Peer{{Kind: PeerApp, App: "web", Ports: []PolicyPort{{Protocol: "TCP", Port: 8080}}}}},
		{Peers: []Peer{{Kind: PeerSelector, NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"team": "ops"}}}}},
	}})
	api.Spec.Port = 8080
	api.Spec.Ports = []AppPort{{Name: "grpc", Port: 9090, Protocol: "TCP"}}

	links := Links(e, []App{web, api})
	if len(links) != 1 || strings.Join(links[0].Addresses, ",") != "api:8080" {
		t.Fatalf("links: %+v", links)
	}
	_, ext := ExternalLinks(e, []App{web, api}, nil, map[string]string{"d1": "ledger.example.com"})
	got := map[string]string{}
	for _, l := range ext {
		got[l.App+"|"+l.Direction] = strings.Join(l.Addresses, ",")
	}
	if got["api|in"] != "api.shop-staging.svc.cluster.local:8080,api.shop-staging.svc.cluster.local:9090" {
		t.Errorf("inbound: %q", got["api|in"])
	}
	if got["web|out"] != "ledger.example.com:9000" {
		t.Errorf("outbound: %q", got["web|out"])
	}
}

func TestRepeatedPeersMerge(t *testing.T) {
	d := func(ports ...int32) Peer {
		p := Peer{Kind: PeerDestination, Destination: "d1"}
		for _, n := range ports {
			p.Ports = append(p.Ports, PolicyPort{Protocol: "TCP", Port: n})
		}
		return p
	}
	n := NetworkSpec{Egress: []PolicyRule{
		{Peers: []Peer{d(443)}},
		{Peers: []Peer{d(443), {Kind: PeerDestination, Destination: "d2"}}}, // The same again, plus another
		{Peers: []Peer{d(5432)}},
	}}
	n.normalize()
	if len(n.Egress) != 2 || len(n.Egress[0].Peers) != 1 || len(n.Egress[1].Peers) != 1 || n.Egress[1].Peers[0].Destination != "d2" {
		t.Fatalf("rules: %+v", n.Egress)
	}
	if got := n.Egress[0].Peers[0].Ports; len(got) != 2 || got[0].Port != 443 || got[1].Port != 5432 {
		t.Fatalf("ports: %+v", got)
	}
	// A repeat on every port makes the first allow every port.
	n.Egress = append(n.Egress, PolicyRule{Peers: []Peer{d()}})
	n.normalize()
	if len(n.Egress) != 2 || len(n.Egress[0].Peers[0].Ports) != 0 {
		t.Fatalf("all ports: %+v", n.Egress)
	}
}
