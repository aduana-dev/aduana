package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	agentv1 "aduana/proto/agent/v1"
)

// An app whose first build ended without it ever running waits for a Deploy like any other:
// changing how it's built doesn't build it, and what someone agreed to deploy isn't changed
// on its way.
func TestRepoSettingsOfAnAppThatNeverRanWaitForADeploy(t *testing.T) {
	for name, end := range map[string]string{
		"failed":  "",
		"skipped": "UPDATE builds SET status = 'skipped'",                                                // CI failed on the commit
		"refused": "UPDATE builds SET status = 'succeeded', image_digest = 'sha256:' || repeat('b', 64)", // By the security gate, for good
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			admin, _ := e.signInAdmin()
			s := e.setupBuilds(admin)
			s.git.branch("develop", strings.Repeat("d", 40))
			s.deploy(admin)
			e.tick()
			p, _ := s.agent.readBuild()

			off := false
			change := repoUpdate{Branch: "develop", WaitForCI: &off}
			if r := admin.do("PUT", s.appPath+"/repo", change); r.Status != 409 || !strings.Contains(string(r.Body), "first build is still on its way") {
				t.Fatalf("while it builds: %d %s", r.Status, r.Body)
			}

			s.agent.send(&agentv1.AgentMessage{Message: &agentv1.AgentMessage_BuildUpdate{BuildUpdate: &agentv1.BuildUpdate{BuildId: p.BuildId, Phase: "failed", Message: "npm ci failed"}}})
			e.eventually("the build to fail", func() bool { return e.lastBuild(s.app).Status == "failed" })
			if end != "" {
				e.exec(end)
			}
			admin.must(204, "PUT", s.appPath+"/repo", change)
			polled := func() { e.exec("UPDATE repo_links SET last_polled_at = NULL") } // As if its interval had passed
			polled()
			e.tick()
			if n := len(e.builds(s.app)); n != 1 {
				t.Fatalf("saving the branch built it: %d builds", n)
			}
			if body := string(admin.must(200, "GET", s.envPath()+"/changes", nil).Body); !strings.Contains(body, s.app.String()) {
				t.Fatalf("not pending: %s", body)
			}

			if res := s.deploy(admin); !slices.Contains(res.Building, "web") {
				t.Fatalf("deploy: %+v", res)
			}
			e.tick()
			if b := e.builds(s.app); len(b) != 2 || !slices.ContainsFunc(b, func(b buildRow) bool { return b.Commit == strings.Repeat("d", 40) }) {
				t.Fatalf("builds after the deploy: %+v", b)
			}
			// Deployed, so it follows the branch again.
			p, _ = s.agent.readBuild()
			s.agent.finishBuild(p.BuildId, "sha256:"+strings.Repeat("c", 64))
			e.eventually("the deploy", func() bool { return e.deployedRevision(s.app) != nil })
			s.git.branch("develop", strings.Repeat("e", 40))
			polled()
			e.tick()
			if n := len(e.builds(s.app)); n != 3 {
				t.Fatalf("a push after the deploy: %d builds", n)
			}
		})
	}
}

// Buildpacks need no Dockerfile, but they do need the branch.
func TestBuildpackAppsNeedABranchThatExists(t *testing.T) {
	e := newEnv(t, withBuildpacks)
	admin, _ := e.signInAdmin()
	s := e.buildpackApp(admin, "0.17.0", builderOptions{})
	s.git.branch("develop", strings.Repeat("d", 40))
	if r := admin.do("PUT", s.appPath+"/repo", repoUpdate{Branch: "relase"}); r.Status != 400 || !strings.Contains(string(r.Body), "no branch called relase") {
		t.Fatalf("update: %d %s", r.Status, r.Body)
	}
	admin.must(204, "PUT", s.appPath+"/repo", repoUpdate{Branch: "develop"})
	req := createAppRequest{Name: "api", Repo: &repoRequest{ConnectionID: s.connID, Repo: "shop/web", Branch: "relase", builderOptions: builderOptions{Builder: builderBuildpacks}}}
	if r := admin.do("POST", s.envPath()+"/apps", req); r.Status != 400 || !strings.Contains(string(r.Body), "no branch called relase") {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
}

// Developers are told the Git server can't be read, not how aduana reaches it.
func TestGitFailuresDontShowTheirCause(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupBuilds(admin)
	host := strings.TrimPrefix(s.git.URL, "http://")
	s.git.Close()
	create := createAppRequest{Name: "api", Repo: &repoRequest{ConnectionID: s.connID, Repo: "shop/web"}}
	for _, c := range []struct {
		method, path string
		body         any
		status       int
	}{
		{"PUT", s.appPath + "/repo", repoUpdate{Branch: "develop"}, http.StatusBadRequest},
		{"POST", s.envPath() + "/apps", create, http.StatusBadRequest},
		{"POST", s.envPath() + "/deploy", map[string]any{}, http.StatusConflict}, // Starts the first build
		{"GET", s.envPath() + "/git-sources/" + s.connID.String() + "/repos", nil, http.StatusBadGateway},
	} {
		r := admin.do(c.method, c.path, c.body)
		text := string(r.Body)
		if r.Status != c.status || !strings.Contains(text, "can't be reached right now") || strings.Contains(text, host) || strings.Contains(text, "dial") {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.Status, text)
		}
	}
}
