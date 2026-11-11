package api

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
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
