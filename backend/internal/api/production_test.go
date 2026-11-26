package api

import (
	"strings"
	"testing"
)

func TestProductionClusters(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signInAdmin()
	c := e.setupCluster(admin) // dev, running staging
	envs := "/projects/" + c.Project.ID.String() + "/environments"
	on, off := true, false

	// A cluster running something other than prod can't become a production cluster.
	r := admin.do("PATCH", "/clusters/"+c.ID.String(), updateClusterRequest{GatewayNamespace: "gw-system", Production: &on})
	if r.Status != 400 || !strings.Contains(string(r.Body), "staging") {
		t.Fatalf("production with staging on it: %d %s", r.Status, r.Body)
	}
	// prod is kept for production clusters.
	if r := admin.do("POST", envs, createEnvironmentRequest{Name: "prod", ClusterID: c.ID}); r.Status != 400 {
		t.Fatalf("prod on a non-production cluster: %d %s", r.Status, r.Body)
	}

	var live struct {
		Cluster clusterView `json:"cluster"`
	}
	admin.must(201, "POST", "/clusters", createClusterRequest{
		Name: "live", BaseDomain: "live.test", GatewayClass: "gc", GatewayNamespace: "gw-system", ClusterIssuer: "issuer",
	}).json(t, &live)
	livePath := "/clusters/" + live.Cluster.ID.String()
	admin.must(204, "PATCH", livePath, updateClusterRequest{GatewayNamespace: "gw-system", Production: &on})

	// A production cluster only runs prod.
	if r := admin.do("POST", envs, createEnvironmentRequest{Name: "qa", ClusterID: live.Cluster.ID}); r.Status != 400 {
		t.Fatalf("qa on a production cluster: %d %s", r.Status, r.Body)
	}
	var prod environmentView
	admin.must(201, "POST", envs, createEnvironmentRequest{Name: "prod", ClusterID: live.Cluster.ID}).json(t, &prod)

	// The environment and the projects page both say it's production.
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

	// prod gets no PR environments.
	r = admin.do("PUT", envs+"/"+prod.ID.String()+"/pr-environments", prRuleRequest{Enabled: true, TargetBranch: "main"})
	if r.Status != 400 || !strings.Contains(string(r.Body), "production") {
		t.Fatalf("PR rule on prod: %d %s", r.Status, r.Body)
	}

	// While prod runs there, the cluster stays a production cluster.
	if r := admin.do("PATCH", livePath, updateClusterRequest{GatewayNamespace: "gw-system", Production: &off}); r.Status != 400 {
		t.Fatalf("unmarked with prod on it: %d %s", r.Status, r.Body)
	}
	// Leaving the flag out keeps it.
	admin.must(204, "PATCH", livePath, updateClusterRequest{GatewayNamespace: "gw-system"})
	var clusters struct {
		Clusters []clusterView `json:"clusters"`
	}
	admin.must(200, "GET", "/clusters", nil).json(t, &clusters)
	for _, cl := range clusters.Clusters {
		if cl.Production != (cl.Name == "live") {
			t.Fatalf("%s production: %v", cl.Name, cl.Production)
		}
	}
}
