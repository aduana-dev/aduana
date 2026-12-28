package api

import (
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

func TestAConnectionChangesBothApps(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1"})
	api := e.createApp(admin, c, "api", render.AppSpec{Image: "ghcr.io/acme/api:1", Port: 8080})
	batch := e.createApp(admin, c, "batch", render.AppSpec{Image: "ghcr.io/acme/batch:1"})
	path := c.envPath() + "/connections"
	tcp := func(n int32) []render.PolicyPort { return []render.PolicyPort{{Protocol: "TCP", Port: n}} }
	link := func(from, to store.App) *linkView {
		var list struct {
			Links []linkView `json:"links"`
		}
		admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &list)
		for _, l := range list.Links {
			if l.From == from.ID && l.To == to.ID {
				return &l
			}
		}
		return nil
	}

	admin.must(204, "PUT", path, connectionRequest{From: web.ID, To: api.ID, Ports: tcp(8080)})
	if l := link(web, api); l == nil || l.State != "open" || len(l.Egress) != 1 || l.Egress[0].Port != 8080 || len(l.Ingress) != 1 {
		t.Fatalf("connected: %+v", l)
	}
	// Editing replaces the ports on both sides, rather than adding to them.
	admin.must(204, "PUT", path, connectionRequest{From: web.ID, To: api.ID, Ports: tcp(9090)})
	if l := link(web, api); l == nil || len(l.Egress) != 1 || l.Egress[0].Port != 9090 || len(l.Ingress) != 1 || l.Ingress[0].Port != 9090 {
		t.Fatalf("edited: %+v", l)
	}
	// Saving the same again changes nothing.
	was, _ := e.appState(web.ID)
	admin.must(204, "PUT", path, connectionRequest{From: web.ID, To: api.ID, Ports: tcp(9090)})
	if now, _ := e.appState(web.ID); now.LatestRevision != was.LatestRevision {
		t.Fatal("saving the same ports made a revision")
	}
	admin.must(204, "DELETE", path+"?from="+web.ID.String()+"&to="+api.ID.String(), nil)
	if l := link(web, api); l != nil {
		t.Fatalf("removed: %+v", l)
	}
	for _, a := range []store.App{web, api} {
		if _, spec := e.appState(a.ID); len(spec.Network.Egress)+len(spec.Network.Ingress) != 0 {
			t.Fatalf("%s keeps rules: %+v", a.Name, spec.Network)
		}
	}

	// A rule for every app, which people could set before, still lets the others in.
	admin.must(204, "PUT", c.envPath()+"/apps/"+api.ID.String()+"/network", render.NetworkSpec{Ingress: []render.PolicyRule{{Peers: []render.Peer{
		{Kind: render.PeerWorkload, Environment: c.Env.ID.String(), App: render.AllApps, Ports: tcp(8080)}}}}})
	admin.must(204, "DELETE", path+"?from="+web.ID.String()+"&to="+api.ID.String(), nil)
	if l := link(web, api); l != nil {
		t.Fatalf("still lets web in: %+v", l)
	}
	if l := link(batch, api); l == nil || l.State != "ingress-only" || len(l.Ingress) != 1 || l.Ingress[0].Port != 8080 {
		t.Fatalf("batch lost its way in: %+v", l)
	}

	admin.must(400, "PUT", path, connectionRequest{From: web.ID, To: web.ID})
	admin.must(400, "PUT", path, connectionRequest{From: web.ID})
	admin.must(404, "PUT", path, connectionRequest{From: web.ID, To: uuid.New()})
	reader, readerID := e.addUser("reader@test.local")
	e.addTeam(admin, "Readers", []uuid.UUID{c.Project.ID}, readerID, "app:read")
	reader.must(403, "PUT", path, connectionRequest{From: web.ID, To: api.ID})
	reader.must(403, "DELETE", path+"?from="+web.ID.String()+"&to="+api.ID.String(), nil)
}

func TestAConnectionToADestination(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1"})
	var dest store.NetworkDestination
	admin.must(201, "POST", "/network-destinations", destinationRequest{Name: "nexus.local", CIDRs: []string{"10.0.0.5"}}).json(t, &dest)
	path := c.envPath() + "/connections"
	id := dest.ID.String()
	peers := func() []render.Peer {
		_, spec := e.appState(web.ID)
		out := []render.Peer{}
		for _, r := range spec.Network.Egress {
			out = append(out, r.Peers...)
		}
		return out
	}
	admin.must(204, "PUT", path, connectionRequest{From: web.ID, Destination: id, Ports: []render.PolicyPort{{Protocol: "TCP", Port: 443}}})
	admin.must(204, "PUT", path, connectionRequest{From: web.ID, Destination: id, Ports: []render.PolicyPort{{Protocol: "TCP", Port: 8443}}})
	if p := peers(); len(p) != 1 || p[0].Destination != id || len(p[0].Ports) != 1 || p[0].Ports[0].Port != 8443 {
		t.Fatalf("edited: %+v", p)
	}
	admin.must(400, "PUT", path, connectionRequest{From: web.ID, Destination: uuid.NewString()})
	admin.must(204, "DELETE", path+"?app="+web.ID.String()+"&direction=out&node=dest:"+id, nil)
	if p := peers(); len(p) != 0 {
		t.Fatalf("removed: %+v", p)
	}
	admin.must(409, "DELETE", path+"?app="+web.ID.String()+"&direction=out&node=dest:"+id, nil)
}

// Rules from before raw addresses and other environments were refused can be taken away.
func TestOldRulesCanBeRemoved(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1"})
	e.exec(`UPDATE app_revisions SET spec = jsonb_set(spec, '{network,egress}', $1::jsonb) WHERE app_id = $2`,
		`[{"peers":[{"kind":"cidr","cidr":"10.0.0.0/8","ports":[]},{"kind":"workload","environment":"`+uuid.NewString()+`","app":"api","ports":[]}]}]`, web.ID)
	admin.must(204, "DELETE", c.envPath()+"/connections?app="+web.ID.String()+"&direction=out&node=cidr:10.0.0.0/8", nil)
	if _, spec := e.appState(web.ID); len(spec.Network.Egress) != 0 {
		t.Fatalf("left: %+v", spec.Network.Egress)
	}
}
