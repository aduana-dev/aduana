package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// pendingKeys are the changes an app has that aren't live, by key.
func (e *env) pendingKeys(c *client, envPath string) []string {
	e.t.Helper()
	var list struct {
		Apps []struct {
			Items []changeItem `json:"items"`
		} `json:"apps"`
	}
	c.must(200, "GET", envPath+"/changes", nil).json(e.t, &list)
	out := []string{}
	for _, a := range list.Apps {
		for _, it := range a.Items {
			out = append(out, it.Key)
		}
	}
	return out
}

// Choosing how an app follows new tags must not start following them: someone may still be
// deciding. The choice waits for a deploy, and can be discarded.
func TestAFollowPolicyWaitsForADeploy(t *testing.T) {
	e := newEnv(t)
	tags := &fakeTags{}
	e.srv.listTags = tags.list
	tags.set("1.4.2", "1.9.0", "2.0.0")
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1.4.2"})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})

	admin.must(204, "PUT", path+"/auto-deploy", semverMinor)
	if keys := e.pendingKeys(admin, c.envPath()); !slices.Equal(keys, []string{"setting:autoDeploy"}) {
		t.Fatalf("pending: %v", keys)
	}
	e.pollNow()
	if _, spec := e.appState(web.ID); spec.Image != "ghcr.io/acme/web:1.4.2" {
		t.Fatalf("followed tags before the policy was deployed: %s", spec.Image)
	}
	// The settings show what was chosen, although it isn't live.
	var apps struct {
		AutoDeploy map[string]autoDeployView `json:"autoDeploy"`
		Apps       []struct{ Spec map[string]any }
	}
	admin.must(200, "GET", c.envPath()+"/apps", nil).json(t, &apps)
	if v := apps.AutoDeploy[web.ID.String()]; v.Policy != "semver" || !v.Waiting {
		t.Fatalf("shown: %+v", apps.AutoDeploy)
	}
	if _, ok := apps.Apps[0].Spec["delivery"]; ok {
		t.Error("the app's spec shows delivery settings, so clients would send them back")
	}

	// Discarding it leaves nothing behind.
	admin.must(204, "POST", path+"/discard", discardRequest{Keys: []string{"setting:autoDeploy"}})
	if app, _ := e.appState(web.ID); app.LatestRevision != *app.DeployedRevision || len(e.pendingKeys(admin, c.envPath())) != 0 {
		t.Fatalf("after the discard: %+v", app)
	}

	// Other edits keep it, and a deploy starts it.
	admin.must(204, "PUT", path+"/auto-deploy", semverMinor)
	admin.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "ghcr.io/acme/web:1.4.2", Variables: map[string]string{"A": "1"}}})
	admin.must(202, "POST", c.envPath()+"/deploy", map[string]string{})
	e.pollNow()
	if _, spec := e.appState(web.ID); spec.Image != "ghcr.io/acme/web:1.9.0" {
		t.Fatalf("the deployed policy isn't followed: %s", spec.Image)
	}
	admin.must(204, "POST", path+"/discard", discardRequest{})

	// While a new policy waits, the old one picks nothing either.
	major := autoDeployRequest{Enabled: true, Policy: "semver", SemverLevel: "major"}
	admin.must(204, "PUT", path+"/auto-deploy", major)
	tags.set("1.4.2", "1.9.1", "2.0.0")
	e.pollNow()
	if _, spec := e.appState(web.ID); spec.Image != "ghcr.io/acme/web:1.4.2" {
		t.Fatalf("the old policy picked %s", spec.Image)
	}
	admin.must(202, "POST", path+"/deploy", nil)
	e.pollNow()
	if _, spec := e.appState(web.ID); spec.Image != "ghcr.io/acme/web:2.0.0" {
		t.Fatalf("after the new policy: %s", spec.Image)
	}
	// A rollback goes back to the old settings, but keeps how the app gets its versions.
	admin.must(202, "POST", path+"/rollback", map[string]any{"revision": 1})
	if d, err := e.srv.q.GetAutoDeploy(context.Background(), web.ID); err != nil || d.SemverLevel != "major" {
		t.Fatalf("after a rollback: %+v %v", d, err)
	}
	if _, spec := e.appState(web.ID); spec.Delivery == nil || spec.Delivery.AutoDeploy.SemverLevel != "major" {
		t.Fatalf("the rollback's revision: %+v", spec.Delivery)
	}
	if keys := e.pendingKeys(admin, c.envPath()); len(keys) != 0 {
		t.Fatalf("pending after a rollback: %v", keys)
	}
}

// Nobody gets a setting past its checks by putting it in the spec.
func TestDeliverySettingsCantComeWithTheSpec(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	sneaky := &render.Delivery{AutoDeploy: &render.AutoDeploy{Enabled: true, Policy: "semver", SemverLevel: "major", DeployNow: true}}
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1.0.0", Delivery: sneaky})
	path := c.envPath() + "/apps/" + web.ID.String()
	admin.must(202, "POST", path+"/deploy", nil)
	admin.must(204, "PUT", path, updateAppRequest{Spec: render.AppSpec{Image: "ghcr.io/acme/web:1.0.1", Delivery: sneaky}})
	admin.must(202, "POST", path+"/deploy", nil)
	if n := e.count("SELECT count(*) FROM app_auto_deploy"); n != 0 {
		t.Fatal("a policy came in through the spec")
	}
}

func TestRepoSettingsWaitForADeployAndThenBuild(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	s.deploy(admin)
	e.tick()
	p, _ := s.agent.readBuild()
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("a", 64))
	e.eventually("the first deploy", func() bool { return e.deployedRevision(s.app) != nil })

	folder := "services/web"
	admin.must(204, "PUT", s.appPath+"/repo", repoUpdate{Branch: "main", Dockerfile: "Dockerfile", Context: &folder})
	if keys := e.pendingKeys(admin, s.envPath()); !slices.Equal(keys, []string{"setting:build"}) {
		t.Fatalf("pending: %v", keys)
	}
	args := map[string]string{"TOKEN": "hush"}
	admin.must(204, "PUT", s.appPath+"/repo", repoUpdate{Branch: "main", Dockerfile: "Dockerfile", BuildArgs: &args})
	if body := string(admin.must(200, "GET", s.envPath()+"/changes", nil).Body); !strings.Contains(body, "build arg TOKEN") || strings.Contains(body, "hush") {
		t.Fatalf("a build arg's change should show its name and not its value: %s", body)
	}
	live := func() store.RepoLink {
		l, err := e.srv.q.GetRepoLink(context.Background(), s.app)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	polled := func() { e.exec("UPDATE repo_links SET last_polled_at = NULL") } // As if its interval had passed
	polled()
	e.tick()
	if live().BuildContext != "." || len(e.builds(s.app)) != 1 {
		t.Fatalf("built with settings nobody deployed: %q, %d builds", live().BuildContext, len(e.builds(s.app)))
	}

	// New code ships with the settings that run, and the edit stays pending.
	admin.must(204, "PUT", s.appPath, map[string]any{"spec": map[string]any{"image": func() string { _, spec := e.appState(s.app); return spec.Image }(), "port": 0, "variables": map[string]string{"NEW": "1"}}})
	s.git.push(strings.Repeat("c", 40))
	polled()
	e.tick()
	p, _ = s.agent.readBuild()
	if p.BuildContext != "" && p.BuildContext != "." {
		t.Fatalf("the push built in %q", p.BuildContext)
	}
	s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("b", 64))
	runs := func() render.AppSpec {
		spec, err := latestSpec(context.Background(), e.srv.q, s.app, *e.deployedRevision(s.app))
		if err != nil {
			t.Fatal(err)
		}
		return spec
	}
	e.eventually("the push to deploy", func() bool { return strings.HasSuffix(runs().Image, strings.Repeat("b", 64)) })
	if runs().Variables["NEW"] != "" {
		t.Fatal("a push deployed someone's unfinished edit")
	}
	if keys := e.pendingKeys(admin, s.envPath()); !slices.Contains(keys, "setting:build") || !slices.Contains(keys, "var:NEW") || slices.Contains(keys, "setting:image") {
		t.Fatalf("pending after the push: %v", keys)
	}

	// Deploying it builds the branch again, the new way.
	if res := s.deploy(admin); !slices.Contains(res.Building, "web") {
		t.Fatalf("deploy: %+v", res)
	}
	e.tick()
	p, _ = s.agent.readBuild()
	if live().BuildContext != folder || p.BuildContext != folder {
		t.Fatalf("after the deploy: link %q, build %q", live().BuildContext, p.BuildContext)
	}
	if n := len(e.builds(s.app)); n != 3 {
		t.Fatalf("builds: %d", n)
	}
}

func TestBaseUpdateSettingsWaitForADeploy(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin)
	web := e.createApp(admin, c, "web", render.AppSpec{Image: "ghcr.io/acme/web:1.0.0"})
	path := c.envPath() + "/apps/" + web.ID.String()
	mode := func(id uuid.UUID) string {
		set, err := baseUpdateMode(context.Background(), e.srv.q, id)
		if err != nil {
			t.Fatal(err)
		}
		return set.Mode
	}
	// An app that never ran is a pending change as a whole, so it takes the setting at once.
	admin.must(204, "PUT", path+"/base-update", baseUpdateSettings{Mode: modeEvery})
	if mode(web.ID) != modeEvery {
		t.Fatal("a new app's setting was lost")
	}
	admin.must(202, "POST", path+"/deploy", nil)

	admin.must(204, "PUT", path+"/base-update", baseUpdateSettings{Mode: modeManual})
	admin.must(204, "PUT", path+"/automatic-rebuild", rebuildSettings{Enabled: false})
	if keys := e.pendingKeys(admin, c.envPath()); mode(web.ID) != modeEvery || !slices.Equal(keys, []string{"setting:baseUpdates", "setting:rebuild"}) {
		t.Fatalf("mode %s, pending %v", mode(web.ID), keys)
	}
	// One can go without the other.
	admin.must(204, "POST", path+"/discard", discardRequest{Keys: []string{"setting:rebuild"}})
	admin.must(202, "POST", path+"/deploy", nil)
	set, _ := baseUpdateMode(context.Background(), e.srv.q, web.ID)
	if set.Mode != modeManual || !set.Rebuild {
		t.Fatalf("deployed: %+v", set)
	}
	// Saving what's already saved makes no change.
	admin.must(204, "PUT", path+"/base-update", baseUpdateSettings{Mode: modeManual})
	if app, _ := e.appState(web.ID); app.LatestRevision != *app.DeployedRevision {
		t.Fatal("saving the same mode made a revision")
	}
}
