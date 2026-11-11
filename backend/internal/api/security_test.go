package api

import (
	"testing"

	"aduana/backend/internal/render"
)

func TestSecurityAndNetworkHaveTheirOwnPermissions(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{"message": "first"})
	dev, _ := e.addUser("dev@test.local", "Developer")

	// Developers can open network paths but not loosen workload security.
	if r := dev.do("PUT", path+"/security", render.SecuritySpec{ReadOnlyRootFilesystem: true}); r.Status != 403 {
		t.Fatalf("developer changed security: %d", r.Status)
	}
	dev.must(204, "PUT", path+"/network", render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerCIDR, CIDR: "10.0.0.0/8", Ports: []render.PolicyPort{{Protocol: "TCP", Port: 5432}}}}}}})
	dev.must(400, "PUT", path+"/network", render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerCIDR, CIDR: "nope"}}}}})

	// app:write can't change security through the whole spec.
	dev.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "nginx:1", Security: render.SecuritySpec{ReadOnlyRootFilesystem: true}}})

	admin.must(400, "PUT", path+"/security", render.SecuritySpec{RunAsRoot: true})
	admin.must(204, "PUT", path+"/security", render.SecuritySpec{ReadOnlyRootFilesystem: true})

	var list changesView
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	keys := map[string]changeItem{}
	for _, it := range list.Apps[0].Items {
		keys[it.Key] = it
	}
	if keys["setting:security"].To != "read-only root filesystem" || keys["setting:network"].To == "" {
		t.Fatalf("items: %+v", keys)
	}
	// The network setting survived the developer's whole-spec update and the admin's security update.
	if keys["setting:network"].To != "egress restricted, out: 10.0.0.0/8 on 5432/TCP" {
		t.Fatalf("network: %+v", keys["setting:network"])
	}

	if r := dev.do("POST", path+"/discard", discardRequest{Keys: []string{"setting:security"}}); r.Status != 403 {
		t.Fatalf("developer discarded a security change: %d", r.Status)
	}
	dev.must(204, "POST", path+"/discard", discardRequest{Keys: []string{"setting:network"}})
	if !hasEvent(admin.audit(""), "app.security_update", "success") {
		t.Fatal("security update not audited")
	}
}
