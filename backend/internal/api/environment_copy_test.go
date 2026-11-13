package api

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

func TestNewEnvironmentCopiesSettingsAndApps(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "nginx:1", Port: 8080, Instances: render.Instances{Min: 2, Max: 2},
		Variables: map[string]string{"MODE": "staging"}, Routes: []render.Route{{Host: "web.apps.test", Path: "/"}}})
	api := e.createApp(admin, c, "api", render.AppSpec{Image: "api:1", Port: 8080})
	admin.must(204, "PUT", c.envPath()+"/apps/"+api.ID.String()+"/secrets/TOKEN", secretRequest{"s3cret"})
	// api accepts traffic from web, named both ways a rule can name an app here.
	admin.must(204, "PUT", c.envPath()+"/apps/"+api.ID.String()+"/network", render.NetworkSpec{Ingress: []render.PolicyRule{
		{Peers: []render.Peer{{Kind: render.PeerApp, App: "web"}}},
		{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: c.Env.ID.String(), App: "web"}}},
	}})
	admin.must(204, "PUT", c.envPath()+"/approval", approvalSettings{RequireApproval: true, AllowSelfApproval: true})
	admin.must(204, "PUT", c.envPath()+"/layout", map[string]any{"positions": map[string]any{
		web.ID.String(): map[string]float64{"x": 10, "y": 20},
	}})

	var copied store.Environment
	admin.must(201, "POST", "/projects/"+c.Project.ID.String()+"/environments",
		createEnvironmentRequest{Name: "prod", ClusterID: c.ID, CopyFrom: &c.Env.ID}).json(t, &copied)
	if !copied.RequireApproval || !copied.AllowSelfApproval {
		t.Fatalf("approval settings not copied: %+v", copied)
	}
	path := "/projects/" + c.Project.ID.String() + "/environments/" + copied.ID.String()
	var out struct {
		Apps      []appView                     `json:"apps"`
		Positions map[string]map[string]float64 `json:"positions"`
	}
	admin.must(200, "GET", path+"/apps", nil).json(t, &out)
	specs := map[string]render.AppSpec{}
	ids := map[string]uuid.UUID{}
	for _, a := range out.Apps {
		var spec render.AppSpec
		if err := json.Unmarshal(a.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		if a.DeployedRevision != nil {
			t.Fatalf("%s was deployed", a.Name)
		}
		specs[a.Name], ids[a.Name] = spec, a.ID
	}
	if len(specs) != 2 {
		t.Fatalf("apps: %v", specs)
	}
	if w := specs["web"]; w.Image != "nginx:1" || w.Instances.Min != 2 || w.Variables["MODE"] != "staging" || len(w.Routes) != 0 {
		t.Fatalf("web copied wrong: %+v", w)
	}
	in := specs["api"].Network.Ingress
	if len(in) != 2 || in[0].Peers[0].App != "web" || in[1].Peers[0].Environment != copied.ID.String() {
		t.Fatalf("network rules not moved to the new environment: %+v", in)
	}
	if p := out.Positions[ids["web"].String()]; p["x"] != 10 || p["y"] != 20 {
		t.Fatalf("layout not copied: %v", out.Positions)
	}
	var secrets struct {
		Secrets []json.RawMessage `json:"secrets"`
	}
	admin.must(200, "GET", path+"/apps/"+ids["api"].String()+"/secrets", nil).json(t, &secrets)
	if len(secrets.Secrets) != 0 {
		t.Fatal("secrets copied")
	}
	if !hasEvent(admin.audit("&action=environment.create"), "environment.create", "success") {
		t.Fatal("not audited")
	}
}

func TestCopyingFromAnotherProjectsEnvironmentFails(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	other := e.createProjectEnv(admin, c, "Other")
	// The other environment's ID is the last path segment.
	otherID := uuid.MustParse(other[len(other)-36:])
	r := admin.do("POST", "/projects/"+c.Project.ID.String()+"/environments",
		createEnvironmentRequest{Name: "prod", ClusterID: c.ID, CopyFrom: &otherID})
	if r.Status != 400 {
		t.Fatalf("copied across projects: %d %s", r.Status, r.Body)
	}
}

func TestRetargetNetworkDropsUnreachablePeers(t *testing.T) {
	n := render.NetworkSpec{Egress: []render.PolicyRule{
		{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: "elsewhere", App: render.AllApps}}},
		{Peers: []render.Peer{{Kind: render.PeerWorkload, Environment: "old", App: "db"}, {Kind: render.PeerDestination, Destination: "d"}}},
	}}
	got := retargetNetwork(n, "old", "new", map[string]bool{"new": true})
	if len(got.Egress) != 1 || len(got.Egress[0].Peers) != 2 || got.Egress[0].Peers[0].Environment != "new" {
		t.Fatalf("got %+v", got.Egress)
	}
}
