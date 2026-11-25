package api

import (
	"testing"

	"aduana/backend/internal/render"
)

func TestConfigFileEditsShowAsAChangeAndCanBeDiscarded(t *testing.T) {
	deployed := render.AppSpec{ConfigFiles: []render.ConfigFile{{Path: "/etc/app.conf", Content: "a"}}}
	latest := render.AppSpec{ConfigFiles: []render.ConfigFile{{Path: "/etc/app.conf", Content: "b"}}}
	items := diffRevisions(revisionState{spec: deployed}, revisionState{spec: latest})
	if len(items) != 1 || items[0].Key != "setting:configFiles" || items[0].From == items[0].To {
		t.Fatalf("items: %+v", items)
	}
	restoreSetting(&latest, deployed, "configFiles")
	if got := diffRevisions(revisionState{spec: deployed}, revisionState{spec: latest}); len(got) != 0 {
		t.Fatalf("after discard: %+v", got)
	}
	if got := diffRevisions(revisionState{spec: render.AppSpec{}}, revisionState{spec: render.AppSpec{ConfigFiles: []render.ConfigFile{}}}); len(got) != 0 {
		t.Fatalf("no files and an empty list must match: %+v", got)
	}
}
