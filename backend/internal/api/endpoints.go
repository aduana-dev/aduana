package api

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// Where an endpoint's approval stands.
const (
	endpointPending  = "pending"
	endpointApproved = "approved"
	endpointRejected = "rejected"
)

// baseDomain is the domain a host sits under: everything after its first label, since a
// domain's listener covers exactly one label.
func baseDomain(host string) string {
	_, rest, _ := strings.Cut(host, ".")
	return rest
}

// endpointKey identifies the host and path an endpoint claims.
type endpointKey struct{ host, path string }

func keyOf(r render.Route) endpointKey {
	return endpointKey{strings.ToLower(r.Host), render.NormalizePath(r.Path)}
}

// endpointGate says which routes may serve. A route under a domain that needs approval
// serves only while its endpoint is approved; every other route always serves.
type endpointGate struct {
	needsApproval map[string]bool // By domain name
	approved      map[uuid.UUID]map[endpointKey]bool
}

func (g endpointGate) serves(app uuid.UUID, r render.Route) bool {
	if !g.needsApproval[baseDomain(strings.ToLower(r.Host))] {
		return true
	}
	return g.approved[app][keyOf(r)]
}

// servable is routes without the ones still waiting for approval, or refused.
func (g endpointGate) servable(app uuid.UUID, routes []render.Route) []render.Route {
	out := make([]render.Route, 0, len(routes))
	for _, r := range routes {
		if g.serves(app, r) {
			out = append(out, r)
		}
	}
	return out
}

// routesOf reads the routes a stored revision claims under its own hosts.
func routesOf(raw []byte) ([]render.Route, error) {
	var spec render.AppSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	spec.Normalize()
	if !spec.Networking() {
		return nil, nil
	}
	return spec.Routes, nil
}

// reconcileEndpoints brings the endpoint rows of one app, or of an environment's apps,
// in line with their settings, and returns what may serve. A route that is new gets a
// row, credited to by: approved at once, or pending when its domain needs approval. A
// row whose route is gone from every revision that counts is removed, so adding the
// route again later asks again.
func reconcileEndpoints(ctx context.Context, q *store.Queries, scope store.RouteSpecsParams, by *uuid.UUID) (endpointGate, error) {
	gate := endpointGate{needsApproval: map[string]bool{}, approved: map[uuid.UUID]map[endpointKey]bool{}}
	rows, err := q.RouteSpecs(ctx, scope)
	if err != nil {
		return gate, err
	}
	if len(rows) == 0 {
		return gate, nil
	}
	// One app or one environment is always on a single cluster.
	domains, err := q.ClusterDomainFlags(ctx, rows[0].ClusterID)
	if err != nil {
		return gate, err
	}
	byName := map[string]store.ClusterDomainFlagsRow{}
	for _, d := range domains {
		byName[d.Name] = d
		gate.needsApproval[d.Name] = d.RequiresApproval
	}
	wanted := map[uuid.UUID]map[endpointKey]store.ClusterDomainFlagsRow{}
	for _, row := range rows {
		routes, err := routesOf(row.Spec)
		if err != nil {
			return gate, err
		}
		if wanted[row.AppID] == nil {
			wanted[row.AppID] = map[endpointKey]store.ClusterDomainFlagsRow{}
		}
		for _, r := range routes {
			if d, ok := byName[baseDomain(r.Host)]; ok {
				wanted[row.AppID][keyOf(r)] = d
			}
		}
	}
	existing, err := q.ListEndpoints(ctx, store.ListEndpointsParams{AppID: scope.AppID, EnvironmentID: scope.EnvironmentID})
	if err != nil {
		return gate, err
	}
	have := map[uuid.UUID]map[endpointKey]bool{}
	approve := func(app uuid.UUID, k endpointKey) {
		if gate.approved[app] == nil {
			gate.approved[app] = map[endpointKey]bool{}
		}
		gate.approved[app][k] = true
	}
	for _, en := range existing {
		k := endpointKey{en.Host, en.Path}
		if _, ok := wanted[en.AppID][k]; !ok {
			if err := q.DeleteEndpoint(ctx, en.ID); err != nil {
				return gate, err
			}
			continue
		}
		if have[en.AppID] == nil {
			have[en.AppID] = map[endpointKey]bool{}
		}
		have[en.AppID][k] = true
		if en.Status == endpointApproved {
			approve(en.AppID, k)
		}
	}
	for app, keys := range wanted {
		for k, d := range keys {
			if have[app][k] {
				continue
			}
			status := endpointApproved
			if d.RequiresApproval {
				status = endpointPending
			} else {
				approve(app, k)
			}
			err := q.InsertEndpoint(ctx, store.InsertEndpointParams{AppID: app, DomainID: d.ID, Host: k.host, Path: k.path, Status: status, RequestedBy: by})
			if err != nil {
				return gate, err
			}
		}
	}
	return gate, nil
}

// reconcileApp is reconcileEndpoints for one app, after its settings changed.
func reconcileApp(ctx context.Context, q *store.Queries, appID uuid.UUID, by *uuid.UUID) error {
	_, err := reconcileEndpoints(ctx, q, store.RouteSpecsParams{AppID: &appID}, by)
	return err
}

// deployedUnder reports whether a running revision in the environment has a route that
// match accepts, which is when a change to what may serve needs a new bundle.
func deployedUnder(ctx context.Context, q *store.Queries, envID uuid.UUID, match func(app uuid.UUID, r render.Route) bool) (bool, error) {
	rows, err := q.RouteSpecs(ctx, store.RouteSpecsParams{EnvironmentID: &envID})
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		// The latest revision alone isn't running; a rollout's slots are.
		if row.Latest && !row.Deployed {
			continue
		}
		routes, err := routesOf(row.Spec)
		if err != nil {
			return false, err
		}
		for _, r := range routes {
			if match(row.AppID, r) {
				return true, nil
			}
		}
	}
	return false, nil
}

// rebuildEnvironment renders an environment again, after something outside its apps'
// settings changed what they serve.
func (s *Server) rebuildEnvironment(ctx context.Context, q *store.Queries, envID uuid.UUID) error {
	env, err := q.GetEnvironmentByID(ctx, envID)
	if err != nil {
		return err
	}
	locked, err := q.GetEnvironmentForUpdate(ctx, store.GetEnvironmentForUpdateParams{ID: env.ID, ProjectID: env.ProjectID})
	if err != nil {
		return err
	}
	project, err := q.GetProject(ctx, env.ProjectID)
	if err != nil {
		return err
	}
	_, err = s.buildEnvironmentBundle(ctx, q, locked, project)
	return err
}

// endpointNotice is an endpoint that doesn't serve yet, as the app's panel shows it.
type endpointNotice struct {
	AppID  uuid.UUID `json:"appId"`
	Host   string    `json:"host"`
	Path   string    `json:"path"`
	Status string    `json:"status"`
	Reason string    `json:"reason"`
}

// environmentNotices lists the environment's endpoints that wait for approval or were
// refused.
func environmentNotices(ctx context.Context, q *store.Queries, envID uuid.UUID) ([]endpointNotice, error) {
	rows, err := q.ListEndpoints(ctx, store.ListEndpointsParams{EnvironmentID: &envID})
	if err != nil {
		return nil, err
	}
	out := []endpointNotice{}
	for _, en := range rows {
		if en.Status != endpointApproved {
			out = append(out, endpointNotice{en.AppID, en.Host, en.Path, en.Status, en.Reason})
		}
	}
	return out, nil
}
