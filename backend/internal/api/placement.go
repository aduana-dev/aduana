package api

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// productionEnvironment is the environment that runs only on clusters that name it. A
// cluster that runs every environment runs every one but this, unless it names it too.
const productionEnvironment = "prod"

// allowsEnvironment says whether a cluster runs environments with this name. A PR
// environment is checked by the name of the environment it was made from.
func allowsEnvironment(all bool, names []string, name string) bool {
	if slices.Contains(names, name) {
		return true
	}
	return all && name != productionEnvironment
}

// describeEnvironments says in words which environments a cluster runs.
func describeEnvironments(all bool, names []string) string {
	switch {
	case all && slices.Contains(names, productionEnvironment):
		return "every environment"
	case all:
		return "every environment but " + productionEnvironment
	}
	return strings.Join(names, ", ")
}

// checkPlacement refuses to put an environment of a project on a cluster that doesn't
// run it.
func checkPlacement(ctx context.Context, q *store.Queries, cluster store.Cluster, projectID uuid.UUID, name string) error {
	if !allowsEnvironment(cluster.AllEnvironments, cluster.Environments, name) {
		if name == productionEnvironment {
			return badRequest("the " + productionEnvironment + " environment only runs on clusters set aside for it, and " + cluster.Name + " isn't one")
		}
		return badRequest(cluster.Name + " doesn't run the " + name + " environment. It runs " + describeEnvironments(cluster.AllEnvironments, cluster.Environments))
	}
	runs, err := q.ClusterRunsProject(ctx, store.ClusterRunsProjectParams{ClusterID: cluster.ID, ProjectID: projectID})
	if err != nil {
		return err
	}
	if !runs {
		return badRequest(cluster.Name + " doesn't run this project's environments")
	}
	return nil
}

// cleanEnvironmentNames sorts and dedupes the names a cluster is limited to, and checks
// each is a name an environment could have. With every environment allowed, only prod
// may be named.
func cleanEnvironmentNames(all bool, names []string) ([]string, error) {
	out := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if err := validEnvironmentName(n); err != nil {
			return nil, err
		}
		if all && n != productionEnvironment {
			continue
		}
		out = append(out, n)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if !all && len(out) == 0 {
		return nil, badRequest("pick at least one environment the cluster runs")
	}
	return out, nil
}

func validEnvironmentName(n string) error {
	if render.ValidName(n, 22) != nil {
		return badRequest(n + " isn't a name an environment can have")
	}
	if reservedPRName(n) {
		return badRequest(n + " is a PR environment's name. Name the environment it's made from")
	}
	return nil
}
