package render

import "testing"

func TestBuildOptionsShowWhichArgChangedWithoutItsValue(t *testing.T) {
	was := RepoBuildOptions{Dockerfile: "Dockerfile", Context: ".", BuildArgs: map[string]string{"A": "1", "B": "2"}}
	now := RepoBuildOptions{Dockerfile: "Dockerfile", Context: ".", BuildArgs: map[string]string{"A": "1", "B": "3"}}
	if was.Same(now) {
		t.Fatal("a new value counts as a change")
	}
	if got := was.Summary(&now, false); got != "Dockerfile, folder ., build arg A, build arg B" {
		t.Errorf("before: %s", got)
	}
	if got := now.Summary(&was, true); got != "Dockerfile, folder ., build arg A, build arg B (new value)" {
		t.Errorf("after: %s", got)
	}
}

// Taking one app out of a rule for all apps leaves the others exactly as they were.
func TestDisallowKeepsEveryoneElse(t *testing.T) {
	e := Environment{ID: "11111111-1111-1111-1111-111111111111", Namespace: "shop-dev", Name: "dev"}
	web, batch := App{ID: "1", Name: "web"}, App{ID: "2", Name: "batch"}
	ports := []PolicyPort{{Protocol: "TCP", Port: 8080}}
	for name, peer := range map[string]Peer{
		"all apps":               {Kind: PeerWorkload, Environment: e.ID, App: AllApps, Ports: ports},
		"an older rule by label": {Kind: PeerSelector, PodSelector: &LabelSelector{}, Ports: ports},
	} {
		rules := e.Disallow([]PolicyRule{{Peers: []Peer{peer}}}, web, []App{web, batch})
		if _, ok := e.AllowedPorts(rules, web); ok {
			t.Errorf("%s: web still gets through", name)
		}
		if got, ok := e.AllowedPorts(rules, batch); !ok || !samePorts(got, ports) {
			t.Errorf("%s: batch has %v, %v", name, got, ok)
		}
	}
}
