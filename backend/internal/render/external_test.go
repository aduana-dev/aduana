package render

import "testing"

func observedPolicy(t *testing.T, ns, name string, labels map[string]string, spec string) ObservedPolicy {
	t.Helper()
	s, err := ParseObservedSpec([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	return ObservedPolicy{Namespace: ns, Name: name, NamespaceLabels: labels, Spec: s}
}

func TestExternalTraffic(t *testing.T) {
	const dest = "11111111-1111-1111-1111-111111111111"
	web := named("web", NetworkSpec{
		// Our ingress lets the monitoring namespace in.
		Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector, NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"team": "ops"}}}}}},
		// Our egress goes to a named destination and to an unknown namespace.
		EgressRestricted: true,
		Egress: []PolicyRule{{Peers: []Peer{
			{Kind: PeerDestination, Destination: dest},
			{Kind: PeerSelector, NamespaceSelector: &LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "billing"}}},
		}}},
	})
	api := named("api", NetworkSpec{})
	observed := []ObservedPolicy{
		// monitoring may send to every pod in our namespace.
		observedPolicy(t, "monitoring", "scrape", map[string]string{"team": "ops"},
			`{"podSelector":{},"egress":[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"shop-staging"}}}]}]}`),
		// partners accepts traffic from our api pods only.
		observedPolicy(t, "partners", "allow-shop", nil,
			`{"podSelector":{},"ingress":[{"from":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"shop-staging"}},"podSelector":{"matchLabels":{"`+labelApp+`":"api"}}}]}]}`),
		// A policy that doesn't mention us.
		observedPolicy(t, "other", "own", nil, `{"podSelector":{},"egress":[{"to":[{"namespaceSelector":{"matchLabels":{"x":"y"}}}]}]}`),
	}
	nodes, links := ExternalLinks(env, []App{web, api}, observed, map[string]string{dest: "nexus.local"})

	byID := map[string]ExternalNode{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	for _, id := range []string{"ns:monitoring", "dest:" + dest} {
		if _, ok := byID[id]; !ok {
			t.Errorf("missing node %s: %+v", id, nodes)
		}
	}
	if byID["dest:"+dest].Label != "nexus.local" {
		t.Errorf("destination label: %+v", byID["dest:"+dest])
	}
	for _, id := range []string{"ns:other", "ns:partners"} {
		if _, ok := byID[id]; ok {
			t.Errorf("%s has no configured traffic, but made a node", id)
		}
	}

	got := map[string]ExternalLink{}
	for _, l := range links {
		got[l.Node+"|"+l.App+"|"+l.Direction] = l
	}
	check := func(k, state string, ours bool, theirs int) {
		t.Helper()
		l, ok := got[k]
		if !ok {
			t.Errorf("missing link %s", k)
			return
		}
		if l.State != state || l.Ours != ours || len(l.Theirs) != theirs {
			t.Errorf("%s: %+v", k, l)
		}
	}
	check("ns:monitoring|web|in", "open", true, 1)     // Both sides allow it
	check("ns:monitoring|api|in", "blocked", false, 1) // They send, api's ingress doesn't allow it
	// partners accepts api, but api never asked to call it and its egress is open: no link.
	if _, ok := got["ns:partners|api|out"]; ok {
		t.Error("a link for traffic nobody configured")
	}
	check("dest:"+dest+"|web|out", "open", true, 0) // Our own rule
	check("sel:namespaces kubernetes.io/metadata.name=billing|web|out", "open", true, 0)
	if _, ok := got["ns:partners|web|out"]; ok {
		t.Error("partners only accepts api")
	}

	// Restricted egress that leaves partners out is a policy that exists but is blocked.
	api.Spec.Network.EgressRestricted = true
	_, links = ExternalLinks(env, []App{web, api}, observed, nil)
	found := false
	for _, l := range links {
		if l.Node == "ns:partners" && l.App == "api" && l.Direction == "out" && l.State == "blocked" {
			found = true
		}
	}
	if !found {
		t.Errorf("restricted egress to an accepting namespace should be blocked: %+v", links)
	}

	// A policy that lets every namespace in isn't traffic configured with us.
	everyone := []ObservedPolicy{observedPolicy(t, "open", "all", nil, `{"podSelector":{},"ingress":[{"from":[{"namespaceSelector":{}}]}]}`)}
	if nodes, links := ExternalLinks(env, []App{web, api}, everyone, nil); len(nodes) != 3 || len(links) != 3 { // Only web's own rules
		t.Errorf("an allow-everyone policy made links: %+v %+v", nodes, links)
	}
}

func TestBroadRulesCoverNamedNamespaces(t *testing.T) {
	web := named("web", NetworkSpec{Ingress: []PolicyRule{{Peers: []Peer{{Kind: PeerSelector, NamespaceSelector: &LabelSelector{}, PodSelector: &LabelSelector{}}}}}})
	observed := []ObservedPolicy{observedPolicy(t, "other", "out", nil,
		`{"podSelector":{},"egress":[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"shop-staging"}}}]}]}`)}
	nodes, links := ExternalLinks(env, []App{web}, observed, nil)
	for _, l := range links {
		if l.Node == "ns:other" && (l.State != "open" || !l.Ours) {
			t.Fatalf("an all-namespaces rule should let other in: %+v", l)
		}
	}
	for _, n := range nodes {
		if n.ID == "sel:all namespaces" && n.Detail != "all pods" {
			t.Fatalf("detail: %q", n.Detail)
		}
	}
}
