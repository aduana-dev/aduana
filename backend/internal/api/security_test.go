package api

import (
	"context"
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func TestNetworkHasItsOwnPermission(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{"message": "first"})
	dev, _ := e.addUser("dev@test.local", "Developer")

	dev.must(204, "PUT", path+"/network", render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: c.Env.ID.String(), App: render.AllApps, Ports: []render.PolicyPort{{Protocol: "TCP", Port: 5432}}}}}}})
	// IP blocks are only for admins, through named destinations, and label selectors are gone.
	dev.must(400, "PUT", path+"/network", render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerSelector, PodSelector: &render.LabelSelector{MatchLabels: map[string]string{"tier": "db"}}}}}}})
	dev.must(400, "PUT", path+"/network", render.NetworkSpec{EgressRestricted: true, Egress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerCIDR, CIDR: "10.0.0.0/8"}}}}})
	// The whole-spec update keeps the network settings.
	dev.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "nginx:1"}})

	var list changesView
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	keys := map[string]changeItem{}
	for _, it := range list.Apps[0].Items {
		keys[it.Key] = it
	}
	if !strings.HasPrefix(keys["setting:network"].To, "egress restricted, out: environment") || !strings.HasSuffix(keys["setting:network"].To, "on 5432/TCP") {
		t.Fatalf("network: %+v", keys["setting:network"])
	}
	dev.must(204, "POST", path+"/discard", discardRequest{Keys: []string{"setting:network"}})
}

func TestAppSecurityOverridesAreSettings(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{"message": "first"})
	dev, _ := e.addUser("dev@test.local", "Developer")

	low, uid := int64(99), int64(1000)
	dev.must(400, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "nginx:1", AppSecurity: render.AppSecurity{User: &low}}})
	dev.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "nginx:1", AppSecurity: render.AppSecurity{User: &uid, ReadOnlyRootFilesystem: true}}})

	var list changesView
	admin.must(200, "GET", c.envPath()+"/changes", nil).json(t, &list)
	keys := map[string]changeItem{}
	for _, it := range list.Apps[0].Items {
		keys[it.Key] = it
	}
	if keys["setting:appSecurity"].To != "user 1000, read-only root filesystem" {
		t.Fatalf("items: %+v", keys)
	}
}

func TestSavingTheSameNetworkRulesMakesNoRevision(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1"})
	path := c.envPath() + "/apps/" + web.ID.String()
	rules := render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: c.Env.ID.String(), App: render.AllApps}}}}}
	admin.must(204, "PUT", path+"/network", rules)
	latest := func() (n int32) {
		if err := e.app.QueryRow(context.Background(), "SELECT latest_revision FROM apps WHERE id = $1", web.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := latest()
	admin.must(204, "PUT", path+"/network", rules)
	admin.must(204, "PUT", path+"/network", rules)
	if after := latest(); after != before {
		t.Fatalf("identical saves made revisions %d -> %d", before, after)
	}
}
