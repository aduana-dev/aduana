package api

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"

	"github.com/google/uuid"
)

func TestAdminDestinationsCanBePickedByDevelopers(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	dev, _ := e.addUser("dev@test.local", "Developer")
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})

	nexus := destinationRequest{Name: "nexus.local", CIDRs: []string{"10.20.0.5", "10.21.0.0/24"}}
	if r := dev.do("POST", "/network-destinations", nexus); r.Status != 403 {
		t.Fatalf("developer created a destination: %d", r.Status)
	}
	admin.must(400, "POST", "/network-destinations", destinationRequest{Name: "bad", CIDRs: []string{"nope"}})
	var d store.NetworkDestination
	admin.must(201, "POST", "/network-destinations", nexus).json(t, &d)
	if d.Cidrs[0] != "10.20.0.5/32" {
		t.Fatalf("a bare IP wasn't turned into a CIDR: %v", d.Cidrs)
	}
	admin.must(409, "POST", "/network-destinations", nexus)

	// Developers see the list and use it in a rule.
	var list struct {
		Destinations []store.NetworkDestination `json:"destinations"`
	}
	dev.must(200, "GET", "/network-destinations", nil).json(t, &list)
	if len(list.Destinations) != 1 {
		t.Fatalf("list: %+v", list)
	}
	path := c.envPath() + "/apps/" + web.ID.String() + "/network"
	dev.must(400, "PUT", path, render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerDestination, Destination: "00000000-0000-0000-0000-000000000000"}}}}})
	dev.must(204, "PUT", path, render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{
		Peers: []render.Peer{{Kind: render.PeerDestination, Destination: d.ID.String(), Ports: []render.PolicyPort{{Protocol: "TCP", Port: 8081}}}},
	}}})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]any{})
	nudge := agent.mustRead().GetRevisionAvailable()
	payload, _ := agent.fetch(nudge.Scope, nudge.Revision)
	if !strings.Contains(string(joined(payload)), "10.21.0.0/24") {
		t.Fatal("the destination's addresses weren't rendered")
	}

	// In use, so it can't be deleted.
	if r := admin.do("DELETE", "/network-destinations/"+d.ID.String(), nil); r.Status != 409 || !strings.Contains(string(r.Body), "web") {
		t.Fatalf("deleted a destination in use: %d", r.Status)
	}
	if !hasEvent(admin.audit(""), "network_destination.create", "success") {
		t.Fatal("not audited")
	}
}

func TestOtherNamespacesPoliciesShowOnTheCanvas(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	spec := `{"podSelector":{},"egress":[{"to":[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"` + c.Env.Namespace + `"}}}]}]}`
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_NetworkPolicies{NetworkPolicies: &agentv1.NetworkPolicyReport{
		Policies: []*agentv1.ObservedNetworkPolicy{{Namespace: "monitoring", Name: "scrape", SpecJson: spec}},
	}}})

	var v struct {
		External externalView `json:"external"`
	}
	e.eventually("external node", func() bool {
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &v)
		return len(v.External.Nodes) == 1
	})
	l := v.External.Links
	if v.External.Nodes[0].ID != "ns:monitoring" || len(l) != 1 || l[0].App != web.ID.String() || l[0].Direction != "in" ||
		l[0].State != "blocked" || l[0].Theirs[0] != "monitoring/scrape" || len(v.External.Policies) != 1 || v.External.Policies[0].Name != "scrape" {
		t.Fatalf("external: %+v", v.External)
	}

	// Once web lets that namespace in, the path is open. Nothing is deployed yet, so nothing is live.
	admin.must(204, "PUT", c.envPath()+"/apps/"+web.ID.String()+"/network", render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{
		Kind: render.PeerSelector, NamespaceSelector: &render.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": "monitoring"}},
	}}}}})
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &v)
	if l := v.External.Links; len(l) != 1 || l[0].State != "open" || l[0].LiveState != "" || !l[0].Ours {
		t.Fatalf("after the rule: %+v", v.External)
	}
}

func TestLabelSuggestionsComeFromTheCluster(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	agent := e.newAgentKeys()
	agent.enroll(e.client(), c.Token)
	if err := agent.connect(); err != nil {
		t.Fatal(err)
	}
	e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	type suggestions struct {
		Namespaces []namespaceLabels `json:"namespaces"`
		PodLabels  []labelValues     `json:"podLabels"`
	}
	// Before the agent reports, the environment's own namespace and apps are there.
	var s suggestions
	admin.must(200, "GET", c.envPath()+"/label-suggestions", nil).json(t, &s)
	if len(s.Namespaces) != 1 || len(s.PodLabels) != 1 || s.PodLabels[0].Values[0] != "web" {
		t.Fatalf("before a report: %+v", s)
	}
	agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_NetworkPolicies{NetworkPolicies: &agentv1.NetworkPolicyReport{
		Namespaces: []*agentv1.NamespaceLabels{{Name: "monitoring", Labels: map[string]string{"team": "ops"}}},
		PodLabels:  []*agentv1.LabelValues{{Key: "tier", Values: []string{"db", "web"}}},
	}}})
	e.eventually("catalog", func() bool {
		admin.must(200, "GET", c.envPath()+"/label-suggestions", nil).json(t, &s)
		return len(s.Namespaces) == 2
	})
	if s.Namespaces[0].Name != "monitoring" || len(s.PodLabels) != 2 {
		t.Fatalf("after a report: %+v", s)
	}
}

func TestRulesNameEnvironmentsAndApps(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	otherPath := e.createProjectEnv(admin, c, "Billing")
	var otherApp store.App
	admin.must(201, "POST", otherPath+"/apps", createAppRequest{Name: "ledger", Spec: render.AppSpec{Image: "nginx:1"}}).json(t, &otherApp)
	otherEnv := otherApp.EnvironmentID.String()

	// A user who can only see the Shop project.
	var g store.Group
	admin.must(201, "POST", "/groups", nameRequest{"Shop team"}).json(t, &g)
	admin.must(204, "PUT", "/groups/"+g.ID.String()+"/permissions", permissionsRequest{[]string{"project:read", "app:read", "app:network_policies"}})
	admin.must(204, "PUT", "/groups/"+g.ID.String()+"/scope", scopeRequest{false, []uuid.UUID{c.Project.ID}})
	shop, _ := e.addUser("shop@test.local", "Shop team")

	type targets struct {
		Targets []networkTarget `json:"targets"`
	}
	var all, mine targets
	admin.must(200, "GET", c.envPath()+"/network-targets", nil).json(t, &all)
	shop.must(200, "GET", c.envPath()+"/network-targets", nil).json(t, &mine)
	if len(all.Targets) != 2 || len(mine.Targets) != 1 || mine.Targets[0].Apps[0] != "web" {
		t.Fatalf("targets: admin %+v, shop %+v", all.Targets, mine.Targets)
	}

	path := c.envPath() + "/apps/" + web.ID.String() + "/network"
	from := func(envID, app string) render.NetworkSpec {
		return render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: envID, App: app}}}}}
	}
	shop.must(400, "PUT", path, from(otherEnv, "ledger"))                // A project they can't see
	admin.must(400, "PUT", path, from(otherEnv, "nope"))                 // No such app
	admin.must(400, "PUT", path, from(c.Env.ID.String(), "web"))         // Itself
	shop.must(204, "PUT", path, from(c.Env.ID.String(), render.AllApps)) // Every app here
	admin.must(204, "PUT", path, from(otherEnv, "ledger"))

	var v struct {
		External externalView `json:"external"`
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &v)
	if len(v.External.Nodes) != 1 || v.External.Nodes[0].Label != "Billing / staging" {
		t.Fatalf("the other environment's node: %+v", v.External)
	}
}
