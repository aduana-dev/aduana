package api

import (
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"aduana/backend/internal/render"
)

func TestOnlyPodChangesRollOut(t *testing.T) {
	id := uuid.New()
	bundle := func(mutate func(*render.AppSpec)) []byte {
		spec := render.AppSpec{Image: "nginx:1", Port: 8080, ConfigFiles: []render.ConfigFile{{Path: "/etc/app.conf", Content: "a"}}}
		mutate(&spec)
		spec.Normalize()
		a := render.App{ID: id.String(), Name: "web", Spec: spec, Image: spec.Image}
		p, err := render.EnvironmentBundle(render.Environment{ID: "e1", Namespace: "ns", Project: "p", Name: "dev"}, []render.App{a}, "c1", 1)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := proto.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	base := bundle(func(*render.AppSpec) {})
	if appliesInPlace(base, bundle(func(s *render.AppSpec) { s.ConfigFiles[0].Content = "b" }), id) {
		t.Fatal("a config file edit must roll out: subPath mounts don't see updates")
	}
	if !appliesInPlace(base, bundle(func(s *render.AppSpec) { s.Routes = nil; s.Network.EgressRestricted = !s.Network.EgressRestricted }), id) {
		t.Fatal("a network change must apply in place")
	}
	if appliesInPlace(base, bundle(func(s *render.AppSpec) { s.Image = "nginx:2" }), id) {
		t.Fatal("a new image must roll out")
	}
	if appliesInPlace(base, bundle(func(s *render.AppSpec) {
		s.ConfigFiles = append(s.ConfigFiles, render.ConfigFile{Path: "/etc/b", Content: "x"})
	}), id) {
		t.Fatal("a new file changes the mounts, so it must roll out")
	}
	if appliesInPlace(nil, base, id) {
		t.Fatal("a first deploy must roll out")
	}
}
