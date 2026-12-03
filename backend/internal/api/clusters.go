package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/secure"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

const (
	enrollmentTTL  = time.Hour
	connectedAfter = 90 * time.Second
)

type clusterView struct {
	store.Cluster
	Connected bool                             `json:"connected"`
	Enrolled  bool                             `json:"enrolled"`
	Outdated  bool                             `json:"outdated"`
	Domains   []store.ListAllClusterDomainsRow `json:"domains"`
	// Usage shadows the stored JSON so it's sent as an object. Nil until an agent 0.9.0 or
	// later reports, and when the last report is too old to trust.
	Usage   *clusterUsage `json:"usage"`
	UsageAt *time.Time    `json:"usageAt,omitempty"`
	// Gateway shadows the stored JSON: where DNS for the cluster's domains has to point.
	// Nil until an agent 0.15.0 or later reports.
	Gateway *gatewayView `json:"gateway"`
	// Storage is the space the cluster's app volumes use. Nil when it has none.
	Storage *clusterStorage `json:"storage"`
	// Telemetry shadows the stored JSON: the observability switch and sampling, with defaults.
	Telemetry render.Telemetry `json:"telemetry"`
	// TelemetryPasswords says whether the store's passwords are saved. They are never sent.
	TelemetryPasswords bool `json:"telemetryPasswords"`
	// TelemetryDeploy is whether the cluster's agent applied the latest cluster-wide bundle,
	// which carries the telemetry pod. Nil before the cluster had one.
	TelemetryDeploy *bundleState `json:"telemetryDeploy"`
	// TelemetryPod shadows the stored JSON: the telemetry DaemonSet as the agent last saw
	// it. Nil until an agent 0.16.0 or later reports.
	TelemetryPod *telemetryPodView `json:"telemetryPod"`
}

// bundleState is whether a cluster's agent applied a bundle.
type bundleState struct {
	Revision  int64      `json:"revision"`
	CreatedAt time.Time  `json:"createdAt"`
	AppliedAt *time.Time `json:"appliedAt"`
	Error     string     `json:"error,omitempty"`
}

// telemetryPodStatus is what agents report in TelemetryStatus.
type telemetryPodStatus struct {
	Found     bool                `json:"found"`
	Desired   int32               `json:"desired"`
	Ready     int32               `json:"ready"`
	Updated   int32               `json:"updated"`
	Available int32               `json:"available"`
	Pods      []telemetryPodState `json:"pods"`
}

type telemetryPodState struct {
	Name     string `json:"name"`
	Node     string `json:"node"`
	Ready    bool   `json:"ready"`
	Restarts int32  `json:"restarts"`
	Reason   string `json:"reason,omitempty"`
	Message  string `json:"message,omitempty"`
}

type telemetryPodView struct {
	telemetryPodStatus
	ReportedAt time.Time `json:"reportedAt"`
	Stale      bool      `json:"stale"` // The last report is too old to be sure it still holds
}

func toTelemetryPodView(raw []byte, at *time.Time) *telemetryPodView {
	if len(raw) == 0 || at == nil {
		return nil
	}
	v := telemetryPodView{ReportedAt: *at, Stale: time.Since(*at) >= usageStaleAfter}
	if json.Unmarshal(raw, &v.telemetryPodStatus) != nil {
		return nil
	}
	if v.Pods == nil {
		v.Pods = []telemetryPodState{}
	}
	return &v
}

type clusterStorage struct {
	UsedBytes     int64 `json:"usedBytes"`
	CapacityBytes int64 `json:"capacityBytes"`
}

// clusterUsage is what agents report in ClusterUsage.
type clusterUsage struct {
	Nodes          int32  `json:"nodes"`
	ReadyNodes     int32  `json:"readyNodes"`
	Pods           int32  `json:"pods"`
	CPUAllocatable int64  `json:"cpuAllocatable"` // Millicores
	MemAllocatable int64  `json:"memoryAllocatable"`
	CPURequested   int64  `json:"cpuRequested"`
	MemRequested   int64  `json:"memoryRequested"`
	CPUUsed        *int64 `json:"cpuUsed"` // Nil without metrics-server
	MemUsed        *int64 `json:"memoryUsed"`
}

// gatewayStatus is what agents report in GatewayStatus.
type gatewayStatus struct {
	Found      bool             `json:"found"`
	Programmed bool             `json:"programmed"`
	Reason     string           `json:"reason,omitempty"`
	Message    string           `json:"message,omitempty"`
	Addresses  []gatewayAddress `json:"addresses"`
}

type gatewayAddress struct {
	Type  string `json:"type"` // IPAddress or Hostname
	Value string `json:"value"`
}

type gatewayView struct {
	gatewayStatus
	ReportedAt time.Time `json:"reportedAt"`
	// Stale says the last report is too old to be sure it still holds.
	Stale bool `json:"stale"`
}

// toGatewayView reads a cluster's last reported Gateway status. Nil when none was reported.
func toGatewayView(raw []byte, at *time.Time) *gatewayView {
	if len(raw) == 0 || at == nil {
		return nil
	}
	v := gatewayView{ReportedAt: *at, Stale: time.Since(*at) >= usageStaleAfter}
	if json.Unmarshal(raw, &v.gatewayStatus) != nil {
		return nil
	}
	if v.Addresses == nil {
		v.Addresses = []gatewayAddress{}
	}
	return &v
}

// usageStaleAfter is how long a usage report stays on show. Agents send one a minute.
const usageStaleAfter = 5 * time.Minute

func toClusterView(c store.Cluster, domains []store.ListAllClusterDomainsRow) clusterView {
	v := clusterView{Cluster: c, Domains: domains, Enrolled: len(c.AgentSigningKey) > 0}
	v.Connected = v.Enrolled && c.LastSeenAt != nil && time.Since(*c.LastSeenAt) < connectedAfter
	// Public keys aren't secret, but the UI has no use for them.
	v.Cluster.AgentSigningKey, v.Cluster.AgentSealingKey = nil, nil
	if len(c.Usage) > 0 && c.UsageAt != nil && time.Since(*c.UsageAt) < usageStaleAfter {
		var u clusterUsage
		if json.Unmarshal(c.Usage, &u) == nil {
			v.Usage, v.UsageAt = &u, c.UsageAt
		}
	}
	v.Cluster.Usage = nil
	v.Gateway = toGatewayView(c.GatewayStatus, c.GatewayStatusAt)
	v.Cluster.GatewayStatus, v.Cluster.GatewayStatusAt = nil, nil
	v.Telemetry = render.ParseTelemetry(c.Telemetry)
	v.Cluster.Telemetry, v.Cluster.TelemetrySecretsCipher, v.Cluster.TelemetrySecretsDek = nil, nil, nil
	v.TelemetryPasswords = len(c.TelemetrySecretsCipher) > 0
	v.TelemetryPod = toTelemetryPodView(c.TelemetryStatus, c.TelemetryStatusAt)
	v.Cluster.TelemetryStatus, v.Cluster.TelemetryStatusAt = nil, nil
	return v
}

func (s *Server) listClusters(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := s.q.ListClusters(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	domains, err := s.q.ListAllClusterDomains(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	byCluster := map[uuid.UUID][]store.ListAllClusterDomainsRow{}
	for _, d := range domains {
		byCluster[d.ClusterID] = append(byCluster[d.ClusterID], d)
	}
	totals, err := s.q.ClusterVolumeTotals(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	storage := map[uuid.UUID]*clusterStorage{}
	for _, t := range totals {
		if t.CapacityBytes > 0 {
			storage[t.ClusterID] = &clusterStorage{UsedBytes: t.UsedBytes, CapacityBytes: t.CapacityBytes}
		}
	}
	bundles, err := s.q.ClusterBundleStates(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	deploys := map[uuid.UUID]*bundleState{}
	for _, b := range bundles {
		st := &bundleState{Revision: b.Revision, CreatedAt: b.CreatedAt, AppliedAt: b.AppliedAt}
		if b.ApplyError != nil {
			st.Error = *b.ApplyError
		}
		deploys[b.ClusterID] = st
	}
	out := make([]clusterView, len(rows))
	for i, c := range rows {
		out[i] = toClusterView(c, byCluster[c.ID])
		out[i].Storage = storage[c.ID]
		out[i].TelemetryDeploy = deploys[c.ID]
		out[i].Outdated = c.AgentVersion != "" && c.AgentVersion != s.cfg.AgentVersion
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusters": out, "telemetryAgent": minTelemetryAgent})
}

// environmentClusters lists the clusters a new environment can run on, by name only, so
// people who manage a project's environments can pick one without seeing cluster details.
func (s *Server) environmentClusters(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListAppClusters(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clusters": rows})
}

type createClusterRequest struct {
	Name             string `json:"name"`
	BaseDomain       string `json:"baseDomain"`
	GatewayClass     string `json:"gatewayClass"`
	GatewayNamespace string `json:"gatewayNamespace"`
	ClusterIssuer    string `json:"clusterIssuer"`
}

func (s *Server) createCluster(w http.ResponseWriter, r *http.Request) {
	var req createClusterRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	name, err := cleanName(req.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	domain := strings.ToLower(strings.TrimSpace(req.BaseDomain))
	if err := render.ValidDomain(domain); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	for _, v := range []string{req.GatewayClass, req.ClusterIssuer} {
		if render.ValidName(v, 63) != nil {
			s.fail(w, r, badRequest("enter the gateway class and certificate issuer names from your cluster"))
			return
		}
	}
	gatewayNS := req.GatewayNamespace
	if gatewayNS == "" {
		gatewayNS = "aduana-gateway"
	}
	if render.ValidName(gatewayNS, 63) != nil {
		s.fail(w, r, badRequest("enter a valid gateway namespace"))
		return
	}
	token, err := secure.NewToken()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	creator := sessionFrom(ctx).UserID
	var c store.Cluster
	ev := audit.Event{Action: "cluster.create", TargetType: "cluster", TargetID: name,
		Changes: map[string]any{"name": name, "baseDomain": domain, "gatewayClass": req.GatewayClass}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		var err error
		c, err = q.CreateCluster(ctx, store.CreateClusterParams{
			Name: name, GatewayClass: req.GatewayClass, GatewayNamespace: gatewayNS, ClusterIssuer: req.ClusterIssuer, CreatedBy: &creator,
		})
		if err != nil {
			return err
		}
		ev.TargetID = c.ID.String()
		// The domain may already serve other clusters. A new one is open to every project.
		d, err := q.EnsureDomain(ctx, store.EnsureDomainParams{Name: domain, CreatedBy: &creator})
		if err != nil {
			return err
		}
		if _, err := q.AddClusterDomain(ctx, store.AddClusterDomainParams{ClusterID: c.ID, DomainID: d.ID, IsDefault: true}); err != nil {
			return err
		}
		if err := mintToken(ctx, q, c.ID, token, creator); err != nil {
			return err
		}
		return s.buildClusterBundle(ctx, q, c)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	manifest, err := s.installManifest(token)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// The token appears only here. Postgres holds its hash.
	writeJSON(w, http.StatusCreated, map[string]any{"cluster": toClusterView(c, nil), "installManifest": manifest})
}

func mintToken(ctx context.Context, q *store.Queries, id uuid.UUID, token string, by uuid.UUID) error {
	_, err := q.CreateEnrollmentToken(ctx, store.CreateEnrollmentTokenParams{
		ClusterID: id, TokenHash: secure.HashToken(token), ExpiresAt: time.Now().Add(enrollmentTTL), CreatedBy: &by,
	})
	return err
}

// reenrollCluster revokes the current agent and mints a new token, for a rebuilt cluster
// or a suspected leak of the agent's key.
func (s *Server) reenrollCluster(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	token, err := secure.NewToken()
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "agent.revoke", TargetType: "cluster", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := q.GetClusterForUpdate(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"cluster": c.Name}
		if err := q.ClearAgentKeys(ctx, id); err != nil {
			return err
		}
		if err := q.ExpireEnrollmentTokens(ctx, id); err != nil {
			return err
		}
		if err := mintToken(ctx, q, id, token, by); err != nil {
			return err
		}
		return notifyAgent(ctx, q, agentEvent{Cluster: id, Revoke: true})
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	manifest, err := s.installManifest(token)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"installManifest": manifest})
}

func (s *Server) deleteCluster(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "cluster.delete", TargetType: "cluster", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := q.GetClusterForUpdate(ctx, id)
		if err != nil {
			return err
		}
		n, err := q.CountClusterEnvironments(ctx, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("delete this cluster's environments first")
		}
		ev.Changes = map[string]any{"name": c.Name}
		if err := notifyAgent(ctx, q, agentEvent{Cluster: id, Revoke: true}); err != nil {
			return err
		}
		return q.DeleteCluster(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type updateClusterRequest struct {
	GatewayNamespace string     `json:"gatewayNamespace"`
	GatewayClass     string     `json:"gatewayClass,omitempty"`   // Omitted keeps it
	Role             string     `json:"role,omitempty"`           // apps or builds
	BuildClusterID   *uuid.UUID `json:"buildClusterId,omitempty"` // Omitted keeps it; the zero UUID builds locally
	Production       *bool      `json:"production,omitempty"`     // Omitted keeps it
}

// updateCluster changes where traffic from the Gateway is allowed to come from. Every
// Environment's NetworkPolicies depend on this, so each one gets a new bundle. A new
// gateway class changes the cluster's Gateway, so the cluster bundle is rebuilt too.
func (s *Server) updateCluster(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req updateClusterRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if render.ValidName(req.GatewayNamespace, 63) != nil {
		s.fail(w, r, badRequest("enter a valid gateway namespace"))
		return
	}
	if req.GatewayClass != "" && render.ValidName(req.GatewayClass, 63) != nil {
		s.fail(w, r, badRequest("enter the gateway class name from your cluster"))
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "cluster.update", TargetType: "cluster", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		c, err := q.GetClusterForUpdate(ctx, id)
		if err != nil {
			return err
		}
		changes := map[string]any{"gatewayNamespace": map[string]string{"before": c.GatewayNamespace, "after": req.GatewayNamespace}}
		ev.Changes = changes
		if err := q.SetClusterGatewayNamespace(ctx, store.SetClusterGatewayNamespaceParams{ID: id, GatewayNamespace: req.GatewayNamespace}); err != nil {
			return err
		}
		if req.GatewayClass != "" && req.GatewayClass != c.GatewayClass {
			changes["gatewayClass"] = map[string]string{"before": c.GatewayClass, "after": req.GatewayClass}
			if err := q.SetClusterGatewayClass(ctx, store.SetClusterGatewayClassParams{ID: id, GatewayClass: req.GatewayClass}); err != nil {
				return err
			}
			c.GatewayClass = req.GatewayClass
			if err := s.buildClusterBundle(ctx, q, c); err != nil {
				return err
			}
		}
		role := req.Role
		if role == "" {
			role = c.Role
		}
		if role != "apps" && role != "builds" {
			return badRequest("the role must be apps or builds")
		}
		if req.BuildClusterID != nil && *req.BuildClusterID == id {
			return badRequest("a cluster can't be its own build cluster")
		}
		// Omitted keeps the current target; the zero UUID clears it.
		target := c.BuildClusterID
		if req.BuildClusterID != nil {
			target = req.BuildClusterID
			if *target == uuid.Nil {
				target = nil
			}
		}
		if err := q.SetClusterBuildTarget(ctx, store.SetClusterBuildTargetParams{ID: id, Role: role, BuildClusterID: target}); err != nil {
			return err
		}
		envs, err := q.ListClusterEnvironments(ctx, id)
		if err != nil {
			return err
		}
		if req.Production != nil && *req.Production != c.Production {
			if err := checkProductionChange(ctx, q, c, envs, *req.Production); err != nil {
				return err
			}
			changes["production"] = map[string]bool{"before": c.Production, "after": *req.Production}
			if err := q.SetClusterProduction(ctx, store.SetClusterProductionParams{ID: id, Production: *req.Production}); err != nil {
				return err
			}
		}
		for _, env := range envs {
			project, err := q.GetProject(ctx, env.ProjectID)
			if err != nil {
				return err
			}
			if _, err := s.buildEnvironmentBundle(ctx, q, env, project); err != nil {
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

// checkProductionChange refuses to mark a cluster as production while it runs anything
// but prod, or makes PR environments, and to unmark it while it runs prod.
func checkProductionChange(ctx context.Context, q *store.Queries, c store.Cluster, envs []store.Environment, production bool) error {
	var others []string
	for _, e := range envs {
		if production && e.Name != productionEnvironment {
			others = append(others, e.Name)
		}
		if !production && e.Name == productionEnvironment {
			return badRequest(c.Name + " runs the " + productionEnvironment + " environment, which needs a production cluster")
		}
	}
	if len(others) > 0 {
		slices.Sort(others)
		others = slices.Compact(others)
		return badRequest("a production cluster only runs the " + productionEnvironment + " environment. " + c.Name + " also runs " + strings.Join(others, ", "))
	}
	if production {
		hasRules, err := q.ClusterHasPRRules(ctx, c.ID)
		if err != nil {
			return err
		}
		if hasRules {
			return badRequest("turn off PR environments on " + c.Name + " first. A production cluster can't run them")
		}
	}
	return nil
}

type domainRequest struct {
	Domain string `json:"domain"`
}

// addClusterDomain puts a domain on a cluster by name. A name aduana doesn't know yet
// becomes a new domain, open to every project.
func (s *Server) addClusterDomain(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req domainRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	if err := render.ValidDomain(domain); err != nil {
		s.fail(w, r, badRequest(err.Error()))
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	ev := audit.Event{Action: "cluster.domain_add", TargetType: "cluster", TargetID: id.String(), Changes: map[string]any{"domain": domain}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		d, err := q.EnsureDomain(ctx, store.EnsureDomainParams{Name: domain, CreatedBy: &by})
		if err != nil {
			return err
		}
		return s.attachDomain(ctx, q, d, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteClusterDomain(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "clusterID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	domainID, err := pathUUID(r, "domainID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "cluster.domain_remove", TargetType: "cluster", TargetID: id.String(), Changes: map[string]any{"domainId": domainID}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		// The ID in the URL is the cluster's own entry for the domain.
		entry, err := q.GetClusterDomain(ctx, store.GetClusterDomainParams{ID: domainID, ClusterID: id})
		if err != nil {
			return err
		}
		d, err := q.GetDomain(ctx, entry.DomainID)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"domain": d.Name}
		return s.detachDomain(ctx, q, d, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) recordClusterUsage(ctx context.Context, cluster store.Cluster, m *agentv1.ClusterUsage) error {
	raw, err := json.Marshal(clusterUsage{
		Nodes: m.Nodes, ReadyNodes: m.ReadyNodes, Pods: m.Pods,
		CPUAllocatable: m.CpuAllocatableMillicores, MemAllocatable: m.MemoryAllocatableBytes,
		CPURequested: m.CpuRequestedMillicores, MemRequested: m.MemoryRequestedBytes,
		CPUUsed: m.CpuUsedMillicores, MemUsed: m.MemoryUsedBytes,
	})
	if err != nil {
		return err
	}
	return s.q.SetClusterUsage(ctx, store.SetClusterUsageParams{ID: cluster.ID, Usage: raw})
}

func (s *Server) recordTelemetryStatus(ctx context.Context, cluster store.Cluster, m *agentv1.TelemetryStatus) error {
	t := telemetryPodStatus{Found: m.Found, Desired: m.Desired, Ready: m.Ready, Updated: m.Updated, Available: m.Available, Pods: []telemetryPodState{}}
	for i, p := range m.Pods {
		if i == 20 {
			break
		}
		t.Pods = append(t.Pods, telemetryPodState{Name: truncate(p.Name, 253), Node: truncate(p.Node, 253), Ready: p.Ready, Restarts: p.Restarts,
			Reason: truncate(p.Reason, 64), Message: truncate(p.Message, 300)})
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return s.q.SetClusterTelemetryStatus(ctx, store.SetClusterTelemetryStatusParams{ID: cluster.ID, TelemetryStatus: raw})
}

func (s *Server) recordGatewayStatus(ctx context.Context, cluster store.Cluster, m *agentv1.GatewayStatus) error {
	g := gatewayStatus{Found: m.Found, Programmed: m.Programmed, Reason: m.Reason, Message: m.Message, Addresses: []gatewayAddress{}}
	for _, a := range m.Addresses {
		g.Addresses = append(g.Addresses, gatewayAddress{Type: a.Type, Value: a.Value})
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return s.q.SetClusterGatewayStatus(ctx, store.SetClusterGatewayStatusParams{ID: cluster.ID, GatewayStatus: raw})
}

var installTemplate = template.Must(template.New("install").Parse(`# Installs or upgrades aduana-agent. A token, when present, is single-use and expires in one hour.
apiVersion: v1
kind: Namespace
metadata:
  name: aduana-system
  labels:
    pod-security.kubernetes.io/enforce: restricted
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: aduana-agent
  namespace: aduana-system
---
# Lists only the kinds aduana renders, plus the claims of apps' volumes. Of nodes, only
# their capacity and usage stats, read from each kubelet. No RBAC, no CRD definitions.
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: aduana-agent
rules:
  - apiGroups: [""]
    resources: [namespaces, services, serviceaccounts, configmaps, secrets, resourcequotas, limitranges]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [""]
    resources: [pods, pods/log, events]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [persistentvolumeclaims]
    verbs: [get, list, watch, patch, delete]
  - apiGroups: [""]
    resources: [nodes]
    verbs: [get, list]
  - apiGroups: [""]
    resources: [nodes/stats]
    verbs: [get]
  - apiGroups: [metrics.k8s.io]
    resources: [pods, nodes]
    verbs: [get, list]
  - apiGroups: [apps]
    resources: [deployments, statefulsets]
    verbs: [get, list, watch, create, update, patch, delete]
  # Only the telemetry DaemonSet, which the agent accepts in no namespace but its own.
  - apiGroups: [apps]
    resources: [daemonsets]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [apps]
    resources: [replicasets]
    verbs: [get, list, watch]
  - apiGroups: [autoscaling]
    resources: [horizontalpodautoscalers]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [policy]
    resources: [poddisruptionbudgets]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [networking.k8s.io]
    resources: [networkpolicies]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [gateway.networking.k8s.io]
    resources: [gateways, httproutes]
    verbs: [get, list, watch, create, update, patch, delete]
---
# Builds run developer code, so they stay apart from apps. Rootless BuildKit needs
# unconfined seccomp, which is why this namespace can't enforce the restricted level.
apiVersion: v1
kind: Namespace
metadata:
  name: aduana-builds
  labels:
    pod-security.kubernetes.io/enforce: privileged
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: deny-ingress
  namespace: aduana-builds
spec:
  podSelector: {}
  policyTypes: [Ingress]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: aduana-agent-builds
  namespace: aduana-builds
rules:
  - apiGroups: [batch]
    resources: [jobs]
    verbs: [get, list, watch, create, delete]
  - apiGroups: [""]
    resources: [pods, pods/log]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [secrets]
    verbs: [create, delete]
  - apiGroups: [""]
    resources: [persistentvolumeclaims]
    verbs: [get, create, delete]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: aduana-agent-builds
  namespace: aduana-builds
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: aduana-agent-builds
subjects:
  - kind: ServiceAccount
    name: aduana-agent
    namespace: aduana-system
---
# Replicas elect one leader through a Lease; only the leader connects and applies.
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: aduana-agent-leader
  namespace: aduana-system
rules:
  - apiGroups: [coordination.k8s.io]
    resources: [leases]
    verbs: [get, create, update]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: aduana-agent-leader
  namespace: aduana-system
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: aduana-agent-leader
subjects:
  - kind: ServiceAccount
    name: aduana-agent
    namespace: aduana-system
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: aduana-agent
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: aduana-agent
subjects:
  - kind: ServiceAccount
    name: aduana-agent
    namespace: aduana-system
---
# What the telemetry pod reads to tell which app a process or a log file belongs to, and
# the kubelet stats it reads apps' CPU and memory from. The agent creates that pod's
# namespace and ServiceAccount when observability is turned on.
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: aduana-telemetry
rules:
  - apiGroups: [""]
    resources: [pods, namespaces, nodes, services]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [nodes/stats]
    verbs: [get]
  - apiGroups: [apps]
    resources: [replicasets]
    verbs: [get, list, watch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: aduana-telemetry
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: aduana-telemetry
subjects:
  - kind: ServiceAccount
    name: aduana-telemetry
    namespace: aduana-telemetry
---
{{- if .PullSecret}}
apiVersion: v1
kind: Secret
metadata:
  name: aduana-agent-pull
  namespace: aduana-system
type: kubernetes.io/dockerconfigjson
data:
  .dockerconfigjson: {{.PullSecret}}
---
{{- end}}
{{- if .Token}}
apiVersion: v1
kind: Secret
metadata:
  name: aduana-agent-enrollment
  namespace: aduana-system
stringData:
  token: {{.Token}}
---
{{- end}}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: aduana-agent
  namespace: aduana-system
spec:
  # Two replicas so a lost pod or node doesn't take the cluster offline. One leads; the
  # other takes over within about 15 seconds.
  replicas: 2
  strategy:
    type: RollingUpdate
    rollingUpdate:
      maxSurge: 0
      maxUnavailable: 1
  selector:
    matchLabels:
      app: aduana-agent
  template:
    metadata:
      labels:
        app: aduana-agent
      annotations:
        aduana.io/agent-version: "{{.Version}}"
    spec:
      serviceAccountName: aduana-agent
{{- if .PullSecret}}
      imagePullSecrets:
        - name: aduana-agent-pull
{{- end}}
      affinity:
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
            - weight: 100
              podAffinityTerm:
                topologyKey: kubernetes.io/hostname
                labelSelector:
                  matchLabels:
                    app: aduana-agent
      securityContext:
        runAsNonRoot: true
        runAsUser: 65532
        seccompProfile:
          type: RuntimeDefault
      containers:
        - name: agent
          image: {{.Image}}
          imagePullPolicy: IfNotPresent
          env:
            - name: ADUANA_PLATFORM_URL
              value: {{.URL}}
            - name: POD_NAME
              valueFrom:
                fieldRef:
                  fieldPath: metadata.name
            - name: ADUANA_ENROLLMENT_TOKEN
              valueFrom:
                secretKeyRef:
                  name: aduana-agent-enrollment
                  key: token
          resources:
            requests:
              cpu: 50m
              memory: 64Mi
            limits:
              memory: 256Mi
          securityContext:
            allowPrivilegeEscalation: false
            readOnlyRootFilesystem: true
            capabilities:
              drop: [ALL]
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: aduana-agent
  namespace: aduana-system
spec:
  maxUnavailable: 1
  selector:
    matchLabels:
      app: aduana-agent
`))

func (s *Server) installManifest(token string) (string, error) {
	var b bytes.Buffer
	pull := ""
	if s.cfg.AgentPullSecret != "" {
		pull = base64.StdEncoding.EncodeToString([]byte(s.cfg.AgentPullSecret))
	}
	err := installTemplate.Execute(&b, map[string]string{"Token": token, "Image": s.cfg.AgentImage, "URL": s.cfg.AgentURL, "Version": s.cfg.AgentVersion, "PullSecret": pull})
	return b.String(), err
}
