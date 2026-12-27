package render

import (
	"slices"
	"testing"
)

func TestLaunchingBuildpackImages(t *testing.T) {
	command := []string{"node", "server.js", "--name=a b"}
	plain := AppSpec{}
	if got := plain.launch(command); !slices.Equal(got, command) {
		t.Errorf("a Dockerfile's image got %q", got)
	}
	built := AppSpec{ImageBuilder: BuilderBuildpacks}
	if got := built.launch(command); !slices.Equal(got, append([]string{"/cnb/lifecycle/launcher", "--"}, command...)) {
		t.Errorf("got %q", got)
	}
	// With nothing to run, the image's own entrypoint is the launcher already.
	if got := built.launch(nil); got != nil {
		t.Errorf("no command became %q", got)
	}
}

func TestBuildpackImagesAreToldTheirPort(t *testing.T) {
	app := func(s AppSpec) App { return App{Name: "web", Spec: s} }
	if got := portEnv(app(AppSpec{ImageBuilder: BuilderBuildpacks, Port: 9000})); len(got) != 1 || got[0]["value"] != "9000" {
		t.Errorf("got %v", got)
	}
	for name, s := range map[string]AppSpec{
		"a Dockerfile's image": {Port: 9000},
		"its own PORT":         {ImageBuilder: BuilderBuildpacks, Port: 9000, Variables: map[string]string{"PORT": "1"}},
		"networking off":       {ImageBuilder: BuilderBuildpacks},
	} {
		if got := portEnv(app(s)); got != nil {
			t.Errorf("%s: got %v", name, got)
		}
	}
}
