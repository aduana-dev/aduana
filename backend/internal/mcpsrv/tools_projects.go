package mcpsrv

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Routes the project and environment tools call.
const (
	routeCreateProject     = "POST /projects"
	routeTeams             = "GET /teams"
	routeClusters          = "GET /projects/{projectID}/clusters"
	routeCreateEnvironment = "POST /projects/{projectID}/environments"
)

// productionEnvironment runs only on clusters that name it, as the API has it.
const productionEnvironment = "prod"

type apiCluster struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	AllEnvironments bool     `json:"allEnvironments"`
	Environments    []string `json:"environments"`
}

// runs says whether the cluster runs environments with this name, by the API's rule: the
// ones it names, and with every environment allowed, every one but prod.
func (cl apiCluster) runs(environment string) bool {
	if slices.Contains(cl.Environments, environment) {
		return true
	}
	return cl.AllEnvironments && environment != productionEnvironment
}

func (c *call) clusters(ctx context.Context, projectID string) ([]apiCluster, error) {
	var out struct {
		Clusters []apiCluster `json:"clusters"`
	}
	err := c.get(ctx, routeClusters, map[string]string{"projectID": projectID}, nil, &out)
	return out.Clusters, err
}

// pickCluster finds the cluster a new environment runs on: the one named, or the only one
// that can run an environment of that name.
func pickCluster(all []apiCluster, want, environment string) (apiCluster, error) {
	names := make([]string, len(all))
	for i, cl := range all {
		names[i] = cl.Name
	}
	if want != "" {
		ids := make([]string, len(all))
		for i, cl := range all {
			ids[i] = cl.ID
		}
		i, ok := match(want, ids, names)
		if !ok {
			return apiCluster{}, notFound("cluster", want, names)
		}
		return all[i], nil
	}
	var fits []apiCluster
	for _, cl := range all {
		if cl.runs(environment) {
			fits = append(fits, cl)
		}
	}
	switch len(fits) {
	case 1:
		return fits[0], nil
	case 0:
		return apiCluster{}, fmt.Errorf("no cluster runs %s for this project. An aduana admin sets one up", environment)
	}
	fitNames := make([]string, len(fits))
	for i, cl := range fits {
		fitNames[i] = cl.Name
	}
	return apiCluster{}, fmt.Errorf("give the cluster: %s could run on %s", environment, strings.Join(fitNames, ", "))
}

// Inputs and outputs.

type CreateProjectIn struct {
	Name string `json:"name" jsonschema:"the project's name, starting with a letter"`
	Team string `json:"team,omitempty" jsonschema:"a team of yours that works on the project from the start; leave out for none"`
}

type CreateProjectOut struct {
	Project string `json:"project"`
	Team    string `json:"team,omitempty"`
	Next    string `json:"next"`
}

type ClustersIn struct {
	Project string `json:"project" jsonschema:"project name"`
}

type ClustersOut struct {
	Project  string       `json:"project"`
	Clusters []ClusterOut `json:"clusters"`
}

type ClusterOut struct {
	Name         string   `json:"name"`
	Environments []string `json:"environments" jsonschema:"the environment names the cluster runs for this project; * stands for every name but prod, which runs only where it is named"`
}

type CreateEnvironmentIn struct {
	Project  string `json:"project" jsonschema:"project name"`
	Name     string `json:"name" jsonschema:"the environment's name: lower case letters, digits and dashes, at most 22 characters, such as dev or staging. prod is the production environment"`
	Cluster  string `json:"cluster,omitempty" jsonschema:"the cluster it runs on, from list_clusters; may be left out when only one cluster fits"`
	CopyFrom string `json:"copyFrom,omitempty" jsonschema:"an environment of the same project whose apps and approval settings the new one starts with; its apps are saved, not deployed, and their secrets and custom domains stay behind"`
}

type CreateEnvironmentOut struct {
	Project     string         `json:"project"`
	Environment EnvironmentOut `json:"environment"`
	CopiedApps  []string       `json:"copiedApps,omitempty" jsonschema:"apps copied from copyFrom; each waits to be deployed"`
	Next        string         `json:"next"`
}

func init() {
	safe := false

	define(&mcp.Tool{Name: "list_clusters", Title: "List clusters for a new environment",
		Description: "The clusters a new environment of this project can run on. Needs permission to manage the project's environments."},
		false, []string{routeProjects, routeClusters}, func(ctx context.Context, c *call, in ClustersIn) (ClustersOut, error) {
			pid, pname, err := c.project(ctx, in.Project)
			if err != nil {
				return ClustersOut{}, err
			}
			all, err := c.clusters(ctx, pid)
			if err != nil {
				return ClustersOut{}, err
			}
			out := ClustersOut{Project: pname, Clusters: []ClusterOut{}}
			for _, cl := range all {
				envs := slices.Clone(cl.Environments)
				if cl.AllEnvironments {
					envs = append([]string{"*"}, envs...)
				}
				out.Clusters = append(out.Clusters, ClusterOut{Name: cl.Name, Environments: envs})
			}
			return out, nil
		})

	define(&mcp.Tool{Name: "create_project", Title: "Create a project",
		Description: "Creates a project. The person gets full access to it, and so does the team given. A project starts with no environments: add them with create_environment. Needs a role that may create projects.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, []string{routeTeams, routeCreateProject}, func(ctx context.Context, c *call, in CreateProjectIn) (CreateProjectOut, error) {
			body := map[string]any{"name": in.Name}
			team := ""
			if strings.TrimSpace(in.Team) != "" {
				var teams struct {
					Teams []struct {
						ID   string `json:"id"`
						Name string `json:"name"`
					} `json:"teams"`
				}
				if err := c.get(ctx, routeTeams, nil, nil, &teams); err != nil {
					return CreateProjectOut{}, err
				}
				ids, names := make([]string, len(teams.Teams)), make([]string, len(teams.Teams))
				for i, t := range teams.Teams {
					ids[i], names[i] = t.ID, t.Name
				}
				i, ok := match(in.Team, ids, names)
				if !ok {
					return CreateProjectOut{}, notFound("team", in.Team, names)
				}
				body["teamId"], team = ids[i], names[i]
			}
			var created struct {
				Name string `json:"name"`
			}
			if err := c.do(ctx, routeCreateProject, nil, nil, body, &created); err != nil {
				return CreateProjectOut{}, err
			}
			return CreateProjectOut{Project: created.Name, Team: team,
				Next: "Add environments with create_environment; list_clusters shows where they can run."}, nil
		})

	define(&mcp.Tool{Name: "create_environment", Title: "Create an environment",
		Description: "Adds an environment to a project, on a cluster. It can start as a copy of another environment of the project: its apps come along saved, not deployed, without their secrets or custom domains. Needs permission to manage the project's environments.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe}},
		true, []string{routeProjects, routeEnvironments, routeClusters, routeCreateEnvironment, routeApps},
		func(ctx context.Context, c *call, in CreateEnvironmentIn) (CreateEnvironmentOut, error) {
			pid, pname, err := c.project(ctx, in.Project)
			if err != nil {
				return CreateEnvironmentOut{}, err
			}
			name := strings.TrimSpace(in.Name)
			all, err := c.clusters(ctx, pid)
			if err != nil {
				return CreateEnvironmentOut{}, err
			}
			cluster, err := pickCluster(all, in.Cluster, name)
			if err != nil {
				return CreateEnvironmentOut{}, err
			}
			body := map[string]any{"name": name, "clusterId": cluster.ID}
			if strings.TrimSpace(in.CopyFrom) != "" {
				from, _, err := c.environment(ctx, pname, in.CopyFrom)
				if err != nil {
					return CreateEnvironmentOut{}, err
				}
				body["copyFrom"] = from.environmentID
			}
			var created struct {
				ID string `json:"id"`
			}
			if err := c.do(ctx, routeCreateEnvironment, map[string]string{"projectID": pid}, nil, body, &created); err != nil {
				return CreateEnvironmentOut{}, err
			}
			envs, err := c.environments(ctx, pid)
			if err != nil {
				return CreateEnvironmentOut{}, err
			}
			out := CreateEnvironmentOut{Project: pname, Next: "Add apps with create_app or deploy_template."}
			for _, e := range envs {
				if e.ID == created.ID {
					out.Environment = environmentOut(e)
				}
			}
			if _, ok := body["copyFrom"]; ok {
				apps, err := c.apps(ctx, envRef{projectID: pid, project: pname, environmentID: created.ID, environment: name})
				if err != nil {
					return CreateEnvironmentOut{}, err
				}
				for _, a := range apps.Apps {
					out.CopiedApps = append(out.CopiedApps, a.Name)
				}
				if len(out.CopiedApps) > 0 {
					out.Next = "The copied apps are saved, not deployed. Set the secrets they need with set_variables, then deploy."
				}
			}
			return out, nil
		})
}
