package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aduana/backend/internal/store"
)

func newTestCluster(t *testing.T, admin *client, name string) uuid.UUID {
	t.Helper()
	var created struct {
		Cluster clusterView `json:"cluster"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{
		Name: name, BaseDomain: name + ".test", GatewayClass: "gc", GatewayNamespace: "gw-system", ClusterIssuer: "issuer",
	}).json(t, &created)
	return created.Cluster.ID
}

func listClusters(t *testing.T, admin *client) map[string]clusterView {
	t.Helper()
	var out struct {
		Clusters []clusterView `json:"clusters"`
	}
	admin.must(200, "GET", "/clusters", nil).json(t, &out)
	m := map[string]clusterView{}
	for _, c := range out.Clusters {
		m[c.Name] = c
	}
	return m
}

func pickable(t *testing.T, admin *client, project uuid.UUID) []string {
	t.Helper()
	var out struct {
		Clusters []store.ListProjectClustersRow `json:"clusters"`
	}
	admin.must(200, "GET", "/projects/"+project.String()+"/clusters", nil).json(t, &out)
	var names []string
	for _, c := range out.Clusters {
		names = append(names, c.Name)
	}
	return names
}

func TestClusterEnvironmentLimits(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin) // dev, running staging
	envs := "/projects/" + c.Project.ID.String() + "/environments"
	devPath := "/clusters/" + c.ID.String()
	on, off := true, false

	// By default a cluster runs every environment but prod.
	admin.must(201, "POST", envs, createEnvironmentRequest{Name: "qa", ClusterID: c.ID})
	if r := admin.do("POST", envs, createEnvironmentRequest{Name: "prod", ClusterID: c.ID}); r.Status != 400 {
		t.Fatalf("prod on a cluster that doesn't name it: %d %s", r.Status, r.Body)
	}

	// Limiting it can't leave out what runs there now.
	r := admin.do("PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &off, Environments: &[]string{"staging"}})
	if r.Status != 409 || !strings.Contains(string(r.Body), "qa in Shop") {
		t.Fatalf("narrowed past qa: %d %s", r.Status, r.Body)
	}
	for _, bad := range [][]string{{}, {"Not a name"}, {"staging-pr-3"}} {
		if r := admin.do("PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &off, Environments: &bad}); r.Status != 400 {
			t.Fatalf("limited to %v: %d %s", bad, r.Status, r.Body)
		}
	}
	admin.must(204, "PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &off,
		Environments: &[]string{"staging", "qa", "qa", "preview"}})
	dev := listClusters(t, admin)["dev"]
	if dev.AllEnvironments || !slices.Equal(dev.Environments, []string{"preview", "qa", "staging"}) {
		t.Fatalf("dev runs %v %v", dev.AllEnvironments, dev.Environments)
	}
	if r := admin.do("POST", envs, createEnvironmentRequest{Name: "demo", ClusterID: c.ID}); r.Status != 400 || !strings.Contains(string(r.Body), "preview, qa, staging") {
		t.Fatalf("demo on a cluster limited to others: %d %s", r.Status, r.Body)
	}
	admin.must(201, "POST", envs, createEnvironmentRequest{Name: "preview", ClusterID: c.ID})
	// Leaving the fields out keeps them.
	admin.must(204, "PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system"})
	if dev := listClusters(t, admin)["dev"]; dev.AllEnvironments || len(dev.Environments) != 3 {
		t.Fatalf("an update without limits changed them: %v %v", dev.AllEnvironments, dev.Environments)
	}
	if !hasEvent(admin.audit("&action=cluster.update"), "cluster.update", "success") {
		t.Fatal("limiting a cluster was not audited")
	}

	// A cluster that names prod is where prod runs. With every environment on, prod may
	// be named too.
	live := newTestCluster(t, admin, "live")
	livePath := "/clusters/" + live.String()
	admin.must(204, "PATCH", livePath, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &off, Environments: &[]string{"prod"}})
	if r := admin.do("POST", envs, createEnvironmentRequest{Name: "qa2", ClusterID: live}); r.Status != 400 {
		t.Fatalf("qa2 on a prod cluster: %d %s", r.Status, r.Body)
	}
	var prod environmentView
	admin.must(201, "POST", envs, createEnvironmentRequest{Name: "prod", ClusterID: live}).json(t, &prod)
	if r := admin.do("PATCH", livePath, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &on, Environments: &[]string{}}); r.Status != 409 {
		t.Fatalf("prod left out while it runs there: %d %s", r.Status, r.Body)
	}
	admin.must(204, "PATCH", livePath, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &on, Environments: &[]string{"prod", "qa"}})
	if l := listClusters(t, admin)["live"]; !l.AllEnvironments || !slices.Equal(l.Environments, []string{"prod"}) {
		t.Fatalf("live runs %v %v", l.AllEnvironments, l.Environments)
	}
	admin.must(201, "POST", envs, createEnvironmentRequest{Name: "qa2", ClusterID: live})

	// prod is production wherever it is shown, and gets no PR environments.
	var listed struct {
		Environments []environmentView `json:"environments"`
	}
	admin.must(200, "GET", envs, nil).json(t, &listed)
	for _, v := range listed.Environments {
		if v.Production != (v.Name == "prod") {
			t.Fatalf("%s production: %v", v.Name, v.Production)
		}
	}
	var projects struct {
		Projects []projectView `json:"projects"`
	}
	admin.must(200, "GET", "/projects", nil).json(t, &projects)
	found := false
	for _, p := range projects.Projects {
		for _, v := range p.Environments {
			if v.Name == "prod" {
				found = v.Production
			}
		}
	}
	if !found {
		t.Fatal("projects page doesn't mark prod as production")
	}
	r = admin.do("PUT", envs+"/"+prod.ID.String()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "main"})
	if r.Status != 400 || !strings.Contains(string(r.Body), "prod") {
		t.Fatalf("PR rule on prod: %d %s", r.Status, r.Body)
	}
}

func TestClusterProjectLimits(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin) // dev, running Shop's staging
	devPath := "/clusters/" + c.ID.String()
	on, off := true, false
	var billing, ops store.Project
	admin.must(201, "POST", "/projects", nameRequest{"Billing"}).json(t, &billing)
	admin.must(201, "POST", "/projects", nameRequest{"Ops"}).json(t, &ops)
	billingEnvs := "/projects/" + billing.ID.String() + "/environments"

	if r := admin.do("PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllProjects: &off, ProjectIDs: &[]uuid.UUID{}}); r.Status != 400 {
		t.Fatalf("limited to no project: %d %s", r.Status, r.Body)
	}
	if r := admin.do("PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllProjects: &off, ProjectIDs: &[]uuid.UUID{billing.ID}}); r.Status != 409 || !strings.Contains(string(r.Body), "staging in Shop") {
		t.Fatalf("Shop left out while it runs there: %d %s", r.Status, r.Body)
	}
	if r := admin.do("PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllProjects: &off, ProjectIDs: &[]uuid.UUID{c.Project.ID, uuid.New()}}); r.Status != 400 {
		t.Fatalf("limited to a project that doesn't exist: %d %s", r.Status, r.Body)
	}
	admin.must(204, "PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllProjects: &off, ProjectIDs: &[]uuid.UUID{c.Project.ID, ops.ID}})
	if dev := listClusters(t, admin)["dev"]; dev.AllProjects || len(dev.ProjectIDs) != 2 {
		t.Fatalf("dev runs %v %v", dev.AllProjects, dev.ProjectIDs)
	}

	// Billing can't pick dev, nor create an environment on it. A second cluster that
	// runs every project is still there for it.
	other := newTestCluster(t, admin, "shared")
	if got := pickable(t, admin, billing.ID); !slices.Equal(got, []string{"shared"}) {
		t.Fatalf("Billing can pick %v", got)
	}
	if got := pickable(t, admin, c.Project.ID); !slices.Equal(got, []string{"dev", "shared"}) {
		t.Fatalf("Shop can pick %v", got)
	}
	if r := admin.do("POST", billingEnvs, createEnvironmentRequest{Name: "staging", ClusterID: c.ID}); r.Status != 400 || !strings.Contains(string(r.Body), "project") {
		t.Fatalf("Billing on dev: %d %s", r.Status, r.Body)
	}
	admin.must(201, "POST", billingEnvs, createEnvironmentRequest{Name: "staging", ClusterID: other})

	// A deleted project leaves the list.
	admin.must(204, "DELETE", "/projects/"+ops.ID.String(), nil)
	if dev := listClusters(t, admin)["dev"]; len(dev.ProjectIDs) != 1 || dev.ProjectIDs[0] != c.Project.ID {
		t.Fatalf("dev runs %v after Ops was deleted", dev.ProjectIDs)
	}

	// Back to every project.
	admin.must(204, "PATCH", devPath, updateClusterRequest{GatewayNamespace: "gw-system", AllProjects: &on, ProjectIDs: &[]uuid.UUID{billing.ID}})
	if dev := listClusters(t, admin)["dev"]; !dev.AllProjects || len(dev.ProjectIDs) != 0 {
		t.Fatalf("dev runs %v %v", dev.AllProjects, dev.ProjectIDs)
	}
	if got := pickable(t, admin, billing.ID); !slices.Equal(got, []string{"dev", "shared"}) {
		t.Fatalf("Billing can pick %v", got)
	}
}

func TestPREnvironmentsCountAsTheirBase(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	s := e.setupPREnvironments(admin)
	path := "/clusters/" + s.ID.String()
	off := false
	admin.must(204, "PATCH", path, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &off, Environments: &[]string{"staging"}})
	admin.must(200, "PUT", s.envPath()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "main"})
	s.openPRs(fakePR{number: 4, branch: "feature", sha: strings.Repeat("4", 40)})
	s.check(e)
	if _, ok := s.environments(admin)["staging-pr-4"]; !ok {
		t.Fatal("a cluster limited to staging didn't run staging's PR environment")
	}
	// Both stand in the way of leaving staging out.
	r := admin.do("PATCH", path, updateClusterRequest{GatewayNamespace: "gw-system", AllEnvironments: &off, Environments: &[]string{"qa"}})
	if r.Status != 409 || !strings.Contains(string(r.Body), "staging-pr-4") {
		t.Fatalf("staging left out: %d %s", r.Status, r.Body)
	}
	var clusterEnvs int
	if err := e.app.QueryRow(context.Background(), "SELECT count(*) FROM environments WHERE cluster_id = $1", s.ID).Scan(&clusterEnvs); err != nil || clusterEnvs != 2 {
		t.Fatalf("environments on the cluster: %d %v", clusterEnvs, err)
	}
}
