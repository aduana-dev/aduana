package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

type namedID struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type domainCluster struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	IsDefault bool      `json:"isDefault"`
	// Gateway is where DNS for the domain has to point on this cluster. Nil until the
	// cluster's agent reports it.
	Gateway *gatewayView `json:"gateway"`
}

type baseDomainView struct {
	store.Domain
	Projects []namedID       `json:"projects"` // Who may use it, unless allProjects
	Clusters []domainCluster `json:"clusters"` // Where it is served
	// Endpoints and Hostnames count what apps claim under it. Pending is how many of
	// those wait for approval.
	Endpoints int64 `json:"endpoints"`
	Hostnames int64 `json:"hostnames"`
	Pending   int64 `json:"pending"`
}

// listBaseDomains returns every domain, and the clusters and projects one can be given, so
// people who manage domains don't need to see clusters or every project otherwise.
func (s *Server) listBaseDomains(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.q.ListDomains(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	allowed, err := s.q.ListDomainProjects(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	served, err := s.q.ListAllClusterDomains(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	counts, err := s.q.DomainEndpointCounts(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	clusterRows, err := s.q.ListClusters(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	gateways := map[uuid.UUID]*gatewayView{}
	for _, c := range clusterRows {
		gateways[c.ID] = toGatewayView(c.GatewayStatus, c.GatewayStatusAt)
	}
	out := make([]baseDomainView, len(rows))
	at := map[uuid.UUID]*baseDomainView{}
	for i, d := range rows {
		out[i] = baseDomainView{Domain: d, Projects: []namedID{}, Clusters: []domainCluster{}}
		at[d.ID] = &out[i]
	}
	for _, p := range allowed {
		if v := at[p.DomainID]; v != nil {
			v.Projects = append(v.Projects, namedID{p.ID, p.Name})
		}
	}
	for _, c := range served {
		if v := at[c.DomainID]; v != nil {
			v.Clusters = append(v.Clusters, domainCluster{c.ClusterID, c.ClusterName, c.IsDefault, gateways[c.ClusterID]})
		}
	}
	for _, c := range counts {
		if v := at[c.DomainID]; v != nil {
			v.Endpoints, v.Hostnames, v.Pending = c.Endpoints, c.Hostnames, c.Pending
		}
	}
	clusters, err := s.q.ListAppClusters(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	projects, err := s.q.ListProjectNames(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"domains": out, "clusters": clusters, "projects": projects})
}

type saveDomainRequest struct {
	Name string `json:"name"` // Only read when creating; a domain's name never changes
	// AllProjects lets every project use the domain. Otherwise only ProjectIDs may.
	AllProjects      bool        `json:"allProjects"`
	ProjectIDs       []uuid.UUID `json:"projectIds"`
	RequiresApproval bool        `json:"requiresApproval"`
	// ClusterIDs are the clusters that serve the domain.
	ClusterIDs []uuid.UUID `json:"clusterIds"`
}

func (req *saveDomainRequest) clean() {
	if req.AllProjects {
		req.ProjectIDs = nil
	}
	slices.SortFunc(req.ProjectIDs, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	req.ProjectIDs = slices.Compact(req.ProjectIDs)
	slices.SortFunc(req.ClusterIDs, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	req.ClusterIDs = slices.Compact(req.ClusterIDs)
}

func (req saveDomainRequest) audited() map[string]any {
	return map[string]any{"allProjects": req.AllProjects, "projectIds": req.ProjectIDs, "requiresApproval": req.RequiresApproval, "clusterIds": req.ClusterIDs}
}

// setDomainProjects replaces the projects that may use a domain.
func setDomainProjects(ctx context.Context, q *store.Queries, id uuid.UUID, projects []uuid.UUID) error {
	if err := q.ClearDomainProjects(ctx, id); err != nil {
		return err
	}
	if len(projects) == 0 {
		return nil
	}
	n, err := q.AddDomainProjects(ctx, store.AddDomainProjectsParams{DomainID: id, ProjectIds: projects})
	if err != nil {
		return err
	}
	if int(n) != len(projects) {
		return badRequest("one of those projects doesn't exist anymore")
	}
	return nil
}

// attachDomain makes a cluster serve a domain: its Gateway gets a listener for it.
func (s *Server) attachDomain(ctx context.Context, q *store.Queries, d store.Domain, clusterID uuid.UUID) error {
	c, err := q.GetClusterForUpdate(ctx, clusterID)
	if err != nil {
		return err
	}
	n, err := q.AddClusterDomain(ctx, store.AddClusterDomainParams{ClusterID: clusterID, DomainID: d.ID})
	if err != nil {
		return err
	}
	if n == 0 {
		return conflict(fmt.Sprintf("%s is already on the %s cluster", d.Name, c.Name))
	}
	return s.buildClusterBundle(ctx, q, c)
}

// detachDomain stops a cluster serving a domain, which nothing on it may still use.
func (s *Server) detachDomain(ctx context.Context, q *store.Queries, d store.Domain, clusterID uuid.UUID) error {
	c, err := q.GetClusterForUpdate(ctx, clusterID)
	if err != nil {
		return err
	}
	used, err := q.CountClusterDomainEndpoints(ctx, store.CountClusterDomainEndpointsParams{DomainID: d.ID, ClusterID: clusterID})
	if err != nil {
		return err
	}
	if used > 0 {
		return conflict(fmt.Sprintf("apps on the %s cluster still have %d %s under %s. Remove those first", c.Name, used, plural(int(used), "endpoint", "endpoints"), d.Name))
	}
	n, err := q.DeleteClusterDomain(ctx, store.DeleteClusterDomainParams{DomainID: d.ID, ClusterID: clusterID})
	if err != nil {
		return err
	}
	if n == 0 {
		return conflict(fmt.Sprintf("%s is the default domain of the %s cluster, so it stays there", d.Name, c.Name))
	}
	return s.buildClusterBundle(ctx, q, c)
}

func (s *Server) createBaseDomain(w http.ResponseWriter, r *http.Request) {
	var req saveDomainRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req.clean()
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if err := render.ValidDomain(name); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var d store.Domain
	changes := req.audited()
	changes["name"] = name
	ev := audit.Event{Action: "base_domain.create", TargetType: "domain", TargetID: name, Changes: changes}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		d, err = q.CreateDomain(ctx, store.CreateDomainParams{Name: name, AllProjects: req.AllProjects, RequiresApproval: req.RequiresApproval, CreatedBy: &by})
		if err != nil {
			return err
		}
		ev.TargetID = d.ID.String()
		if err := setDomainProjects(ctx, q, d.ID, req.ProjectIDs); err != nil {
			return err
		}
		for _, id := range req.ClusterIDs {
			if err := s.attachDomain(ctx, q, d, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// updateBaseDomain changes who may use a domain, whether its endpoints need approval, and
// which clusters serve it. It never takes the domain away from anything that uses it:
// a project with endpoints under it stays allowed, and a cluster with endpoints under it
// keeps serving it.
func (s *Server) updateBaseDomain(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "domainID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req saveDomainRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	req.clean()
	ctx := r.Context()
	changes := req.audited()
	ev := audit.Event{Action: "base_domain.update", TargetType: "domain", TargetID: id.String(), Changes: changes}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		d, err := q.GetDomainForUpdate(ctx, id)
		if err != nil {
			return err
		}
		changes["name"] = d.Name
		if !req.AllProjects {
			using, err := q.DomainProjectsInUse(ctx, id)
			if err != nil {
				return err
			}
			var left []string
			for _, p := range using {
				if !slices.Contains(req.ProjectIDs, p.ID) {
					left = append(left, p.Name)
				}
			}
			if len(left) > 0 {
				return conflict(fmt.Sprintf("%s already has endpoints under %s, so it has to stay allowed. Remove those endpoints first", strings.Join(left, ", "), d.Name))
			}
		}
		if err := q.UpdateDomain(ctx, store.UpdateDomainParams{ID: id, AllProjects: req.AllProjects, RequiresApproval: req.RequiresApproval}); err != nil {
			return err
		}
		if err := setDomainProjects(ctx, q, id, req.ProjectIDs); err != nil {
			return err
		}
		served, err := q.ListAllClusterDomains(ctx)
		if err != nil {
			return err
		}
		var now []uuid.UUID
		for _, c := range served {
			if c.DomainID == id {
				now = append(now, c.ClusterID)
			}
		}
		for _, c := range req.ClusterIDs {
			if !slices.Contains(now, c) {
				if err := s.attachDomain(ctx, q, d, c); err != nil {
					return err
				}
			}
		}
		for _, c := range now {
			if !slices.Contains(req.ClusterIDs, c) {
				if err := s.detachDomain(ctx, q, d, c); err != nil {
					return err
				}
			}
		}
		if !d.RequiresApproval || req.RequiresApproval {
			return nil
		}
		// Approval was turned off: whatever waited, or was refused, serves now.
		envs, err := q.ReleaseDomainEndpoints(ctx, id)
		if err != nil {
			return err
		}
		for _, envID := range envs {
			running, err := deployedUnder(ctx, q, envID, func(_ uuid.UUID, r render.Route) bool { return baseDomain(r.Host) == d.Name })
			if err != nil {
				return err
			}
			if !running {
				continue
			}
			if err := s.rebuildEnvironment(ctx, q, envID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteBaseDomain removes a domain nothing uses anymore from aduana and from its clusters.
func (s *Server) deleteBaseDomain(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "domainID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "base_domain.delete", TargetType: "domain", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		d, err := q.GetDomainForUpdate(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": d.Name}
		served, err := q.ListAllClusterDomains(ctx)
		if err != nil {
			return err
		}
		for _, c := range served {
			if c.DomainID != id {
				continue
			}
			if c.IsDefault {
				return conflict(fmt.Sprintf("%s is the default domain of the %s cluster, so it can't be deleted", d.Name, c.ClusterName))
			}
			if err := s.detachDomain(ctx, q, d, c.ClusterID); err != nil {
				return err
			}
		}
		return q.DeleteDomain(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listEndpointRequests lists the endpoints someone has to decide on, and the ones that
// were decided, for people who manage domains.
func (s *Server) listEndpointRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.q.ListEndpointRequests(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	open, err := s.q.CountOpenEndpoints(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": rows, "pending": open})
}

type decideEndpointRequest struct {
	Reason string `json:"reason"`
}

// decideEndpoint approves or refuses an endpoint under a domain that needs approval,
// depending on which of its two routes was called. An endpoint that is already deployed
// starts or stops serving at once, without a deploy. A decision can be changed later,
// which is how an approved endpoint is taken back.
func (s *Server) decideEndpoint(w http.ResponseWriter, r *http.Request) {
	status, action := endpointApproved, "endpoint.approve"
	if strings.HasSuffix(r.URL.Path, "/reject") {
		status, action = endpointRejected, "endpoint.reject"
	}
	id, err := pathUUID(r, "endpointID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req decideEndpointRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) > 500 {
		s.fail(w, r, badRequest("keep the reason under 500 characters"))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: action, TargetType: "endpoint", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		en, err := q.GetEndpointForUpdate(ctx, id)
		if err != nil {
			return err
		}
		app, err := q.GetAppByID(ctx, en.AppID)
		if err != nil {
			return err
		}
		env, err := q.GetEnvironmentByID(ctx, app.EnvironmentID)
		if err != nil {
			return err
		}
		d, err := q.GetDomain(ctx, en.DomainID)
		if err != nil {
			return err
		}
		// It reads as something that happened to the app, in its project's activity.
		ev.TargetType, ev.TargetID, ev.ProjectID = "app", app.ID.String(), &env.ProjectID
		ev.Changes = map[string]any{"app": app.Name, "appId": app.ID, "environment": env.Name, "host": en.Host, "path": en.Path, "domain": d.Name, "reason": reason}
		if !d.RequiresApproval {
			return conflict(fmt.Sprintf("endpoints under %s don't need approval", d.Name))
		}
		if en.Status == status {
			return conflict("someone already decided this the same way")
		}
		if err := q.DecideEndpoint(ctx, store.DecideEndpointParams{ID: id, Status: status, DecidedBy: &by, Reason: reason}); err != nil {
			return err
		}
		running, err := deployedUnder(ctx, q, env.ID, func(appID uuid.UUID, r render.Route) bool {
			return appID == app.ID && keyOf(r) == endpointKey{en.Host, en.Path}
		})
		if err != nil {
			return err
		}
		if running {
			return s.rebuildEnvironment(ctx, q, env.ID)
		}
		// Nothing to apply, but open canvases should show the decision.
		return notifyAgent(ctx, q, agentEvent{Env: env.ID})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// endpointUse is one host and path an app claims under a domain.
type endpointUse struct {
	Host   string `json:"host"`
	Path   string `json:"path"`
	Domain string `json:"domain"`
	// Protocol and ListenPort are how the cluster's Gateway serves every endpoint.
	Protocol   string `json:"protocol"`
	ListenPort int32  `json:"listenPort"`
	// StripPrefix removes Path before the request reaches the app.
	StripPrefix bool `json:"stripPrefix"`
	// Port is the app's port the endpoint sends to, and PortName its name: empty for the
	// application port. Port is 0 when the route names a port the app no longer has.
	Port     int32  `json:"port"`
	PortName string `json:"portName"`
	// State is live (deployed and serving), not_deployed (saved, waiting for a deploy),
	// pending (waiting for approval) or rejected.
	State           string     `json:"state"`
	AppID           uuid.UUID  `json:"appId"`
	AppName         string     `json:"appName"`
	EnvironmentID   uuid.UUID  `json:"environmentId"`
	EnvironmentName string     `json:"environmentName"`
	ProjectID       uuid.UUID  `json:"projectId"`
	ProjectName     string     `json:"projectName"`
	ClusterName     string     `json:"clusterName"`
	AddedBy         string     `json:"addedBy"` // Empty when it isn't known
	AddedAt         *time.Time `json:"addedAt"`
}

// routeTarget is the app port a route sends to: the application port, or the extra TCP
// port it names. The number is 0 when the app has no such port anymore.
func routeTarget(spec render.AppSpec, r render.Route) (int32, string) {
	if r.Port == "" {
		return spec.Port, ""
	}
	for _, p := range spec.Ports {
		if p.Name == r.Port && p.Protocol == "TCP" {
			return p.Port, p.Name
		}
	}
	return 0, r.Port
}

type domainUse struct {
	ID               uuid.UUID `json:"id"`
	Name             string    `json:"name"`
	AllProjects      bool      `json:"allProjects"`
	RequiresApproval bool      `json:"requiresApproval"`
	Clusters         []string  `json:"clusters"`
}

// domainAnalytics reports how every domain is used: each endpoint apps claim, read from
// their latest and running settings, with who added it. The page sums it up as it likes.
func (s *Server) domainAnalytics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.q.ListDomains(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	served, err := s.q.ListAllClusterDomains(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	domains := make([]domainUse, len(rows))
	at := map[uuid.UUID]*domainUse{}
	for i, d := range rows {
		domains[i] = domainUse{ID: d.ID, Name: d.Name, AllProjects: d.AllProjects, RequiresApproval: d.RequiresApproval, Clusters: []string{}}
		at[d.ID] = &domains[i]
	}
	// A host belongs to a domain only where the app's cluster serves that domain.
	onCluster := map[uuid.UUID]map[string]bool{}
	for _, c := range served {
		if d := at[c.DomainID]; d != nil {
			d.Clusters = append(d.Clusters, c.ClusterName)
		}
		if onCluster[c.ClusterID] == nil {
			onCluster[c.ClusterID] = map[string]bool{}
		}
		onCluster[c.ClusterID][c.Domain] = true
	}
	records, err := s.q.EndpointRecords(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	type recordKey struct {
		app uuid.UUID
		key endpointKey
	}
	recordOf := map[recordKey]store.EndpointRecordsRow{}
	for _, rec := range records {
		recordOf[recordKey{rec.AppID, endpointKey{rec.Host, rec.Path}}] = rec
	}
	specs, err := s.q.RouteSpecs(ctx, store.RouteSpecsParams{})
	if err != nil {
		s.internal(w, r, err)
		return
	}
	uses := map[recordKey]*endpointUse{}
	order := []recordKey{}
	for _, row := range specs {
		// A rollout's slots hold revisions that are neither; they are on their way out or in.
		if !row.Latest && !row.Deployed {
			continue
		}
		var spec render.AppSpec
		if err := json.Unmarshal(row.Spec, &spec); err != nil {
			s.internal(w, r, err)
			return
		}
		spec.Normalize()
		if !spec.Networking() {
			continue
		}
		for _, route := range spec.Routes {
			base := baseDomain(route.Host)
			if !onCluster[row.ClusterID][base] {
				continue
			}
			k := recordKey{row.AppID, keyOf(route)}
			u := uses[k]
			fresh := u == nil
			if fresh {
				u = &endpointUse{Host: k.key.host, Path: k.key.path, Domain: base, State: "not_deployed",
					Protocol: "HTTPS", ListenPort: 443,
					AppID: row.AppID, AppName: row.AppName, EnvironmentID: row.EnvironmentID, EnvironmentName: row.EnvironmentName,
					ProjectID: row.ProjectID, ProjectName: row.ProjectName, ClusterName: row.ClusterName}
				if rec, ok := recordOf[k]; ok {
					u.AddedBy = cmp.Or(rec.RequestedByName, rec.RequestedByEmail)
					at := rec.RequestedAt
					u.AddedAt = &at
				}
				uses[k] = u
				order = append(order, k)
			}
			// The latest settings say how the endpoint is set up, when the two revisions differ.
			if fresh || row.Latest {
				u.Port, u.PortName = routeTarget(spec, route)
				u.StripPrefix = route.StripPrefix
			}
			if row.Deployed {
				u.State = "live"
			}
		}
	}
	out := make([]endpointUse, 0, len(order))
	for _, k := range order {
		u := uses[k]
		if rec, ok := recordOf[k]; ok && rec.Status != endpointApproved {
			u.State = rec.Status
		}
		out = append(out, *u)
	}
	slices.SortFunc(out, func(a, b endpointUse) int {
		return cmp.Or(strings.Compare(a.Domain, b.Domain), strings.Compare(a.Host, b.Host), strings.Compare(a.Path, b.Path))
	})
	writeJSON(w, http.StatusOK, map[string]any{"domains": domains, "endpoints": out})
}
