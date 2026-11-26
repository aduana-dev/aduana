package api

import "testing"

func TestBuildOptionsClean(t *testing.T) {
	o := buildOptions{Context: " ./services/api/ ", Target: " runtime ", BuildArgs: map[string]string{" NODE_ENV ": "production"}}
	if err := o.clean(); err != nil {
		t.Fatal(err)
	}
	if o.Context != "services/api" || o.Target != "runtime" || o.BuildArgs["NODE_ENV"] != "production" {
		t.Errorf("cleaned to %+v", o)
	}
	empty := buildOptions{}
	if err := empty.clean(); err != nil || empty.Context != "." || empty.BuildArgs == nil {
		t.Errorf("defaults: %+v, %v", empty, err)
	}
	for name, bad := range map[string]buildOptions{
		"escaping context": {Context: "../other"},
		"absolute context": {Context: "/etc"},
		"bad target":       {Target: "a b"},
		"bad arg name":     {BuildArgs: map[string]string{"1X": "y"}},
		"GIT_ arg":         {BuildArgs: map[string]string{"GIT_BRANCH": "main"}},
	} {
		if err := bad.clean(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
