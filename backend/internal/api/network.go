package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/authz"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
	agentv1 "aduana/proto/agent/v1"
)

// --- Admin-kept network destinations ---

type destinationRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	CIDRs       []string `json:"cidrs"`
	// Except lists addresses inside CIDRs that stay blocked, such as private ranges.
	Except []string `json:"except"`
	// DefaultEgress puts the destination in the egress rules of every new app.
	DefaultEgress bool `json:"defaultEgress"`
}

var destinationNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,98}[a-z0-9])?$`)

// check normalizes the request. A bare IP becomes a single-address CIDR.
func (d *destinationRequest) check() error {
	d.Name = strings.ToLower(strings.TrimSpace(d.Name))
	d.Description = strings.TrimSpace(d.Description)
	if !destinationNamePattern.MatchString(d.Name) {
		return badRequest("enter a name such as nexus.local, using lowercase letters, numbers, dots, and dashes")
	}
	if len(d.Description) > 500 {
		return badRequest("the description can be at most 500 characters")
	}
	if len(d.CIDRs) == 0 || len(d.CIDRs) > 50 {
		return badRequest("enter between 1 and 50 IP addresses or CIDRs")
	}
	var err error
	if d.CIDRs, err = normalizeCIDRs(d.CIDRs); err != nil {
		return err
	}
	if len(d.Except) > 50 {
		return badRequest("enter at most 50 exceptions")
	}
	if d.Except, err = normalizeCIDRs(d.Except); err != nil {
		return err
	}
	// Kubernetes needs each exception strictly inside one of the CIDRs.
	for _, x := range d.Except {
		inside := false
		for _, c := range d.CIDRs {
			inside = inside || len(render.ExceptsWithin(c, []string{x})) > 0
		}
		if !inside {
			return badRequest(fmt.Sprintf("the exception %s isn't inside any of the destination's addresses", x))
		}
	}
	return nil
}

// normalizeCIDRs checks addresses, turns a bare IP into a single-address CIDR, and drops
// repeats.
func normalizeCIDRs(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range in {
		c = strings.TrimSpace(c)
		if ip := net.ParseIP(c); ip != nil {
			if ip.To4() != nil {
				c += "/32"
			} else {
				c += "/128"
			}
		}
		if _, _, err := net.ParseCIDR(c); err != nil {
			return nil, badRequest(fmt.Sprintf("%q isn't an IP address or CIDR", c))
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Server) listDestinations(w http.ResponseWriter, r *http.Request) {
	rows, err := s.q.ListNetworkDestinations(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"destinations": rows})
}

func (s *Server) createDestination(w http.ResponseWriter, r *http.Request) {
	var req destinationRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	by := sessionFrom(ctx).UserID
	var out store.NetworkDestination
	ev := audit.Event{Action: "network_destination.create", TargetType: "network_destination", TargetID: req.Name,
		Changes: map[string]any{"name": req.Name, "cidrs": req.CIDRs, "except": req.Except, "defaultEgress": req.DefaultEgress}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if err := uniqueDestination(ctx, q, req.Name, uuid.Nil); err != nil {
			return err
		}
		var err error
		out, err = q.CreateNetworkDestination(ctx, store.CreateNetworkDestinationParams{Name: req.Name, Description: req.Description, Cidrs: req.CIDRs, ExceptCidrs: req.Except, DefaultEgress: req.DefaultEgress, CreatedBy: &by})
		ev.TargetID = out.ID.String()
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// updateDestination changes a destination. Environments pick up new addresses on their next
// deploy. Turning DefaultEgress on or off affects apps created afterwards, not existing ones.
func (s *Server) updateDestination(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "destinationID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var req destinationRequest
	if err := decode(r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := req.check(); err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	var out store.NetworkDestination
	ev := audit.Event{Action: "network_destination.update", TargetType: "network_destination", TargetID: id.String(),
		Changes: map[string]any{"name": req.Name, "cidrs": req.CIDRs, "except": req.Except, "defaultEgress": req.DefaultEgress}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := uniqueDestination(ctx, q, req.Name, id); err != nil {
			return err
		}
		var err error
		out, err = q.UpdateNetworkDestination(ctx, store.UpdateNetworkDestinationParams{ID: id, Name: req.Name, Description: req.Description, Cidrs: req.CIDRs, ExceptCidrs: req.Except, DefaultEgress: req.DefaultEgress})
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteDestination(w http.ResponseWriter, r *http.Request) {
	id, err := pathUUID(r, "destinationID")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	ev := audit.Event{Action: "network_destination.delete", TargetType: "network_destination", TargetID: id.String()}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		d, err := q.GetNetworkDestination(ctx, id)
		if err != nil {
			return err
		}
		ev.Changes = map[string]any{"name": d.Name}
		users, err := q.AppsUsingNetworkDestination(ctx, id.String())
		if err != nil {
			return err
		}
		if len(users) > 0 {
			names := make([]string, len(users))
			for i, u := range users {
				names[i] = fmt.Sprintf("%s/%s/%s", u.ProjectName, u.EnvironmentName, u.AppName)
			}
			return conflict(fmt.Sprintf("%s is still used by %s. Remove it from their network rules and deploy first", d.Name, strings.Join(names, ", ")))
		}
		return q.DeleteNetworkDestination(ctx, id)
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func uniqueDestination(ctx context.Context, q *store.Queries, name string, self uuid.UUID) error {
	rows, err := q.ListNetworkDestinations(ctx)
	if err != nil {
		return err
	}
	for _, d := range rows {
		if d.Name == name && d.ID != self {
			return conflict(name + " already exists")
		}
	}
	return nil
}

// defaultNetwork is the network spec a new app starts with. Inbound traffic is denied and
// outbound traffic is restricted: each deploy allows DNS and the admin's default
// destinations (see applyDefaultEgress).
func defaultNetwork(context.Context, *store.Queries) (render.NetworkSpec, error) {
	return render.NetworkSpec{EgressRestricted: true, Ingress: []render.PolicyRule{}, Egress: []render.PolicyRule{}}, nil
}

// applyDefaultEgress adds the current default destinations to every app with restricted
// egress (every app). It runs at deploy time, so changing the defaults reaches each app on its
// environment's next deploy without a new revision. It returns the defaults it applied,
// which is empty when there are no apps.
func applyDefaultEgress(ctx context.Context, q *store.Queries, apps []render.App) ([]uuid.UUID, error) {
	rows, err := q.DefaultEgressDestinations(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(rows))
	for i, id := range rows {
		ids[i] = id.String()
	}
	applied := []uuid.UUID{}
	for i := range apps {
		applied = rows
		apps[i].Spec.Network = apps[i].Spec.Network.WithDefaultEgress(ids)
	}
	return applied, nil
}

// egressUpdate is a change to the default destinations that an environment hasn't
// deployed yet, with the apps it reaches.
type egressUpdate struct {
	IDs      []uuid.UUID // The defaults the next deploy applies
	From, To []string    // Destination names, deployed and next
	Apps     map[uuid.UUID]string
}

// pendingDefaultEgress tells whether the defaults changed since the environment's last
// deploy, for an environment with apps that restrict their egress. It returns nil otherwise.
func pendingDefaultEgress(ctx context.Context, q *store.Queries, env store.Environment) (*egressUpdate, error) {
	current, err := q.DefaultEgressDestinations(ctx)
	if err != nil {
		return nil, err
	}
	if sameUUIDs(current, env.DefaultEgressApplied) {
		return nil, nil
	}
	rows, err := q.DeployedRevisions(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	u := &egressUpdate{IDs: current, From: []string{}, To: []string{}, Apps: map[uuid.UUID]string{}}
	for _, row := range rows {
		var spec render.AppSpec
		if err := json.Unmarshal(row.Spec, &spec); err != nil {
			return nil, err
		}
		u.Apps[row.ID] = row.Name
	}
	if len(u.Apps) == 0 {
		return nil, nil
	}
	names, err := q.NetworkDestinationNames(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[uuid.UUID]string{}
	for _, d := range names {
		byID[d.ID] = d.Name
	}
	name := func(id uuid.UUID) string {
		if n, ok := byID[id]; ok {
			return n
		}
		return "a deleted destination"
	}
	for _, id := range env.DefaultEgressApplied {
		u.From = append(u.From, name(id))
	}
	for _, id := range current {
		u.To = append(u.To, name(id))
	}
	sort.Strings(u.From)
	sort.Strings(u.To)
	return u, nil
}

// reaches tells whether the update reaches an app. It's safe on a nil update.
func (u *egressUpdate) reaches(app uuid.UUID) (string, bool) {
	if u == nil {
		return "", false
	}
	name, ok := u.Apps[app]
	return name, ok
}

func sameUUIDs(a, b []uuid.UUID) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range a {
		seen[id] = true
	}
	for _, id := range b {
		if !seen[id] {
			return false
		}
	}
	return true
}

// destinationCIDRs loads the addresses of every destination the apps use.
func destinationCIDRs(ctx context.Context, q *store.Queries, apps []render.App) (map[string]render.Destination, error) {
	ids := []uuid.UUID{}
	for _, a := range apps {
		for _, id := range a.Spec.Network.Destinations() {
			if u, err := uuid.Parse(id); err == nil {
				ids = append(ids, u)
			}
		}
	}
	out := map[string]render.Destination{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.NetworkDestinationsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID.String()] = render.Destination{CIDRs: row.Cidrs, Except: row.ExceptCidrs}
	}
	return out, nil
}

// checkNetworkRefs makes sure the apps and destinations a spec's rules name exist. Apps
// can't list raw IP blocks: addresses outside the cluster come from the destinations an
// admin keeps.
func checkNetworkRefs(ctx context.Context, q *store.Queries, env store.Environment, self string, n render.NetworkSpec, canRead func(uuid.UUID) bool) error {
	if ids := n.Environments(); len(ids) > 0 {
		envs, err := q.ClusterEnvironments(ctx, env.ClusterID)
		if err != nil {
			return err
		}
		apps, err := q.ClusterAppNames(ctx, env.ClusterID)
		if err != nil {
			return err
		}
		found := map[string]store.ClusterEnvironmentsRow{}
		for _, e := range envs {
			found[e.ID.String()] = e
		}
		have := map[string]bool{}
		for _, a := range apps {
			have[a.EnvironmentID.String()+"/"+a.Name] = true
		}
		for _, rules := range [][]render.PolicyRule{n.Ingress, n.Egress} {
			for _, r := range rules {
				for _, p := range r.Peers {
					if p.Kind != render.PeerWorkload {
						continue
					}
					target, ok := found[p.Environment]
					// Environments on other clusters can't be reached by a NetworkPolicy, and
					// ones in projects you can't see can't be picked.
					if !ok || (target.ID != env.ID && !canRead(target.ProjectID)) {
						return badRequest("choose an environment on this cluster from the list")
					}
					if p.App != render.AllApps && !have[p.Environment+"/"+p.App] {
						return badRequest(fmt.Sprintf("there's no app called %s in %s / %s", p.App, target.ProjectName, target.Name))
					}
					if p.App == self && target.ID == env.ID {
						return badRequest("a rule can't name the app itself")
					}
				}
			}
		}
	}
	for _, rules := range [][]render.PolicyRule{n.Ingress, n.Egress} {
		for _, r := range rules {
			for _, p := range r.Peers {
				if p.Kind == render.PeerCIDR {
					return badRequest("IP blocks can't be set on an app. Pick a named destination, or ask an admin to add one")
				}
			}
		}
	}
	if names := n.Apps(); len(names) > 0 {
		rows, err := q.EnvironmentApps(ctx, env.ID)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, a := range rows {
			have[a.Name] = true
		}
		for _, name := range names {
			if name == self {
				return badRequest("a rule can't name the app itself")
			}
			if !have[name] {
				return badRequest(fmt.Sprintf("there's no app called %s in this environment", name))
			}
		}
	}
	found, err := destinationCIDRs(ctx, q, []render.App{{Spec: render.AppSpec{Network: n}}})
	if err != nil {
		return err
	}
	for _, id := range n.Destinations() {
		if _, ok := found[id]; !ok {
			return badRequest("a rule uses a destination that doesn't exist")
		}
	}
	return nil
}

// --- Links on the canvas ---

type linkView struct {
	From uuid.UUID `json:"from"`
	To   uuid.UUID `json:"to"`
	// State is what the latest settings allow, LiveState what the cluster enforces now.
	// Either is empty when there's no link.
	State     string `json:"state"`
	LiveState string `json:"liveState"`
	// Addresses are how the caller reaches the target, such as api:8080.
	Addresses []string `json:"addresses,omitempty"`
}

// environmentLinks works out the canvas links from the apps' network policies.
func (s *Server) environmentLinks(ctx context.Context, env store.Environment, rows []store.ListAppsRow) ([]linkView, error) {
	workloads, err := workloadEnvs(ctx, s.q, env.ClusterID)
	if err != nil {
		return nil, err
	}
	renv := render.Environment{ID: env.ID.String(), Namespace: env.Namespace, Name: env.Name, Workloads: workloads}
	ids := map[string]uuid.UUID{}
	latest := []render.App{}
	for _, row := range rows {
		var spec render.AppSpec
		if err := json.Unmarshal(row.Spec, &spec); err != nil {
			return nil, err
		}
		ids[row.Name] = row.ID
		latest = append(latest, render.App{ID: row.ID.String(), Name: row.Name, Spec: spec})
	}
	deployedRows, err := s.q.DeployedRevisions(ctx, env.ID)
	if err != nil {
		return nil, err
	}
	deployed := []render.App{}
	for _, row := range deployedRows {
		var spec render.AppSpec
		if err := json.Unmarshal(row.Spec, &spec); err != nil {
			return nil, err
		}
		deployed = append(deployed, render.App{ID: row.ID.String(), Name: row.Name, Spec: spec})
	}
	type key struct{ from, to string }
	byKey := map[key]*linkView{}
	order := []key{}
	get := func(from, to string) *linkView {
		k := key{from, to}
		if v, ok := byKey[k]; ok {
			return v
		}
		v := &linkView{From: ids[from], To: ids[to]}
		byKey[k] = v
		order = append(order, k)
		return v
	}
	for _, l := range render.Links(renv, latest) {
		v := get(l.From, l.To)
		v.State, v.Addresses = l.State, l.Addresses
	}
	for _, l := range render.Links(renv, deployed) {
		if _, ok := ids[l.From]; ok {
			if _, ok := ids[l.To]; ok {
				v := get(l.From, l.To)
				v.LiveState = l.State
				if v.Addresses == nil {
					v.Addresses = l.Addresses
				}
			}
		}
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].from != order[j].from {
			return order[i].from < order[j].from
		}
		return order[i].to < order[j].to
	})
	out := make([]linkView, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

// networkList shows network policies as text for the changes list.
func networkList(n render.NetworkSpec) []string {
	out := []string{}
	for _, r := range n.Ingress {
		out = append(out, "in: "+ruleText(r))
	}
	if n.EgressRestricted {
		out = append(out, "egress restricted")
		for _, r := range n.Egress {
			out = append(out, "out: "+ruleText(r))
		}
	}
	return out
}

func ruleText(r render.PolicyRule) string {
	peers := []string{}
	for _, p := range r.Peers {
		var t string
		switch p.Kind {
		case render.PeerApp:
			t = "app " + p.App
		case render.PeerCIDR:
			t = p.CIDR
			if len(p.Except) > 0 {
				t += " except " + strings.Join(p.Except, ", ")
			}
		case render.PeerDestination:
			t = "destination " + p.Destination[:min(8, len(p.Destination))]
		case render.PeerWorkload:
			t = "environment " + p.Environment[:min(8, len(p.Environment))]
			if p.App != render.AllApps {
				t += " app " + p.App
			} else {
				t += " (all apps)"
			}
		case render.PeerSelector:
			raw, _ := json.Marshal(map[string]any{"pods": p.PodSelector, "namespaces": p.NamespaceSelector})
			t = "selector " + string(raw)
		}
		ports := []string{}
		for _, port := range p.Ports {
			if port.EndPort > port.Port {
				ports = append(ports, fmt.Sprintf("%d-%d/%s", port.Port, port.EndPort, port.Protocol))
			} else {
				ports = append(ports, fmt.Sprintf("%d/%s", port.Port, port.Protocol))
			}
		}
		if len(ports) > 0 {
			t += " on " + strings.Join(ports, ", ")
		} else {
			t += " on all ports"
		}
		peers = append(peers, t)
	}
	return strings.Join(peers, "; ")
}

// --- Traffic with the world outside an environment ---

type externalLinkView struct {
	Node      string   `json:"node"`
	App       string   `json:"app"` // App ID
	Direction string   `json:"direction"`
	Ours      bool     `json:"ours"`
	Theirs    []string `json:"theirs,omitempty"`
	State     string   `json:"state"`     // With the latest settings; empty when gone
	LiveState string   `json:"liveState"` // With what's deployed
	Addresses []string `json:"addresses,omitempty"`
}

type externalView struct {
	Nodes []render.ExternalNode `json:"nodes"`
	Links []externalLinkView    `json:"links"`
	// Policies are the other namespaces' policies the links mention, so people can see
	// what another team configured without access to its project.
	Policies []observedPolicyView `json:"policies"`
}

type observedPolicyView struct {
	Namespace string          `json:"namespace"`
	Name      string          `json:"name"`
	Spec      json.RawMessage `json:"spec"`
}

// environmentExternal shows the apps' traffic with other namespaces, named destinations,
// and IP blocks, from their own rules and from the policies the cluster's agent reported.
func (s *Server) environmentExternal(ctx context.Context, env store.Environment, rows []store.ListAppsRow) (externalView, error) {
	out := externalView{Nodes: []render.ExternalNode{}, Links: []externalLinkView{}, Policies: []observedPolicyView{}}
	workloads, err := workloadEnvs(ctx, s.q, env.ClusterID)
	if err != nil {
		return out, err
	}
	renv := render.Environment{ID: env.ID.String(), Namespace: env.Namespace, Name: env.Name, Workloads: workloads}
	observedRows, err := s.q.ListObservedNetworkPolicies(ctx, env.ClusterID)
	if err != nil {
		return out, err
	}
	observed := make([]render.ObservedPolicy, 0, len(observedRows))
	for _, row := range observedRows {
		spec, err := render.ParseObservedSpec(row.Spec)
		if err != nil {
			continue
		}
		labels := map[string]string{}
		_ = json.Unmarshal(row.NamespaceLabels, &labels)
		observed = append(observed, render.ObservedPolicy{Namespace: row.Namespace, Name: row.Name, NamespaceLabels: labels, Spec: spec})
	}
	destRows, err := s.q.NetworkDestinationNames(ctx)
	if err != nil {
		return out, err
	}
	destNames := map[string]string{}
	for _, d := range destRows {
		destNames[d.ID.String()] = d.Name
	}
	ids := map[string]uuid.UUID{}
	latest := []render.App{}
	for _, row := range rows {
		var spec render.AppSpec
		if err := json.Unmarshal(row.Spec, &spec); err != nil {
			return out, err
		}
		ids[row.Name] = row.ID
		latest = append(latest, render.App{ID: row.ID.String(), Name: row.Name, Spec: spec})
	}
	deployedRows, err := s.q.DeployedRevisions(ctx, env.ID)
	if err != nil {
		return out, err
	}
	deployed := []render.App{}
	for _, row := range deployedRows {
		var spec render.AppSpec
		if err := json.Unmarshal(row.Spec, &spec); err != nil {
			return out, err
		}
		deployed = append(deployed, render.App{ID: row.ID.String(), Name: row.Name, Spec: spec})
	}

	if _, err := applyDefaultEgress(ctx, s.q, latest); err != nil {
		return out, err
	}
	if _, err := applyDefaultEgress(ctx, s.q, deployed); err != nil {
		return out, err
	}
	nodesNow, linksNow := render.ExternalLinks(renv, latest, observed, destNames)
	nodesLive, linksLive := render.ExternalLinks(renv, deployed, observed, destNames)
	seen := map[string]bool{}
	for _, n := range append(nodesNow, nodesLive...) {
		if !seen[n.ID] {
			seen[n.ID] = true
			out.Nodes = append(out.Nodes, n)
		}
	}
	type key struct{ node, app, dir string }
	byKey := map[key]*externalLinkView{}
	order := []key{}
	add := func(l render.ExternalLink) *externalLinkView {
		k := key{l.Node, l.App, l.Direction}
		if v, ok := byKey[k]; ok {
			return v
		}
		id, ok := ids[l.App]
		if !ok {
			return nil
		}
		v := &externalLinkView{Node: l.Node, App: id.String(), Direction: l.Direction}
		byKey[k] = v
		order = append(order, k)
		return v
	}
	for _, l := range linksNow {
		if v := add(l); v != nil {
			v.State, v.Ours, v.Theirs, v.Addresses = l.State, l.Ours, l.Theirs, l.Addresses
		}
	}
	for _, l := range linksLive {
		if v := add(l); v != nil {
			v.LiveState = l.State
			if v.Addresses == nil {
				v.Addresses = l.Addresses
			}
			if v.State == "" && len(v.Theirs) == 0 {
				v.Theirs = l.Theirs
			}
		}
	}
	mentioned := map[string]bool{}
	for _, k := range order {
		out.Links = append(out.Links, *byKey[k])
		for _, p := range byKey[k].Theirs {
			mentioned[p] = true
		}
	}
	for _, row := range observedRows {
		if mentioned[row.Namespace+"/"+row.Name] {
			out.Policies = append(out.Policies, observedPolicyView{Namespace: row.Namespace, Name: row.Name, Spec: row.Spec})
		}
	}
	return out, nil
}

// recordNetworkPolicies replaces a cluster's snapshot of cross-namespace policies.
func (s *Server) recordNetworkPolicies(ctx context.Context, cluster store.Cluster, report *agentv1.NetworkPolicyReport) error {
	if len(report.Policies) > 5000 {
		report.Policies = report.Policies[:5000]
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := store.New(tx)
		if err := q.ClearObservedNetworkPolicies(ctx, cluster.ID); err != nil {
			return err
		}
		for _, p := range report.Policies {
			if len(p.SpecJson) > 256*1024 || !json.Valid([]byte(p.SpecJson)) {
				continue
			}
			labels, err := json.Marshal(p.NamespaceLabels)
			if err != nil {
				return err
			}
			if err := q.InsertObservedNetworkPolicy(ctx, store.InsertObservedNetworkPolicyParams{
				ClusterID: cluster.ID, Namespace: truncate(p.Namespace, 253), Name: truncate(p.Name, 253),
				NamespaceLabels: labels, Spec: []byte(p.SpecJson),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.recordLabelCatalog(ctx, cluster, report); err != nil {
		return err
	}
	// Canvases on this cluster refresh to show the new paths.
	envs, err := s.q.ClusterEnvironmentIDs(ctx, cluster.ID)
	if err != nil {
		return err
	}
	for _, id := range envs {
		if err := notifyAgent(ctx, s.q, agentEvent{Env: id}); err != nil {
			return err
		}
	}
	return nil
}

// --- Label suggestions for selectors ---

type namespaceLabels struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

type labelValues struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

func (s *Server) recordLabelCatalog(ctx context.Context, cluster store.Cluster, report *agentv1.NetworkPolicyReport) error {
	ns := []namespaceLabels{}
	for _, n := range report.Namespaces {
		if len(ns) >= 2000 {
			break
		}
		ns = append(ns, namespaceLabels{Name: truncate(n.Name, 253), Labels: n.Labels})
	}
	pods := []labelValues{}
	for _, l := range report.PodLabels {
		if len(pods) >= 500 {
			break
		}
		vals := l.Values
		if len(vals) > 200 {
			vals = vals[:200]
		}
		pods = append(pods, labelValues{Key: truncate(l.Key, 317), Values: vals})
	}
	rawNS, err := json.Marshal(ns)
	if err != nil {
		return err
	}
	rawPods, err := json.Marshal(pods)
	if err != nil {
		return err
	}
	return s.q.UpsertClusterLabelCatalog(ctx, store.UpsertClusterLabelCatalogParams{ClusterID: cluster.ID, Namespaces: rawNS, PodLabels: rawPods})
}

// labelSuggestions offers the labels in use on the environment's cluster, plus the ones
// aduana puts on its own apps, so selectors can be picked rather than typed.
func (s *Server) labelSuggestions(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	out := struct {
		Namespaces []namespaceLabels `json:"namespaces"`
		PodLabels  []labelValues     `json:"podLabels"`
	}{Namespaces: []namespaceLabels{}, PodLabels: []labelValues{}}
	row, err := s.q.GetClusterLabelCatalog(ctx, env.ClusterID)
	if err == nil {
		_ = json.Unmarshal(row.Namespaces, &out.Namespaces)
		_ = json.Unmarshal(row.PodLabels, &out.PodLabels)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		s.internal(w, r, err)
		return
	}
	// The apps in this environment, even before the agent has reported them.
	apps, err := s.q.EnvironmentApps(ctx, env.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := []string{}
	for _, a := range apps {
		names = append(names, a.Name)
	}
	merged := false
	for i, l := range out.PodLabels {
		if l.Key == render.LabelApp {
			out.PodLabels[i].Values = mergeSorted(l.Values, names)
			merged = true
		}
	}
	if !merged && len(names) > 0 {
		out.PodLabels = append(out.PodLabels, labelValues{Key: render.LabelApp, Values: mergeSorted(nil, names)})
	}
	found := false
	for _, n := range out.Namespaces {
		found = found || n.Name == env.Namespace
	}
	if !found {
		out.Namespaces = append(out.Namespaces, namespaceLabels{Name: env.Namespace, Labels: map[string]string{"kubernetes.io/metadata.name": env.Namespace}})
	}
	writeJSON(w, http.StatusOK, out)
}

func mergeSorted(a, b []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range append(append([]string{}, a...), b...) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// --- Environments and apps that rules can name ---

// workloadEnvs maps every environment on a cluster to its namespace and a name for people.
func workloadEnvs(ctx context.Context, q *store.Queries, cluster uuid.UUID) (map[string]render.WorkloadEnv, error) {
	rows, err := q.ClusterEnvironments(ctx, cluster)
	if err != nil {
		return nil, err
	}
	out := map[string]render.WorkloadEnv{}
	for _, r := range rows {
		out[r.ID.String()] = render.WorkloadEnv{Namespace: r.Namespace, Label: r.ProjectName + " / " + r.Name}
	}
	return out, nil
}

type networkTarget struct {
	ProjectID       uuid.UUID `json:"projectId"`
	ProjectName     string    `json:"projectName"`
	EnvironmentID   uuid.UUID `json:"environmentId"`
	EnvironmentName string    `json:"environmentName"`
	Apps            []string  `json:"apps"`
}

// networkTargets lists the environments a rule can name: those on the same cluster in
// projects the caller can see, each with its apps.
func (s *Server) networkTargets(w http.ResponseWriter, r *http.Request) {
	env, err := s.environmentFrom(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	ctx := r.Context()
	perms, err := authz.Load(ctx, s.q, sessionFrom(ctx).UserID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	envs, err := s.q.ClusterEnvironments(ctx, env.ClusterID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	apps, err := s.q.ClusterAppNames(ctx, env.ClusterID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	byEnv := map[uuid.UUID][]string{}
	for _, a := range apps {
		byEnv[a.EnvironmentID] = append(byEnv[a.EnvironmentID], a.Name)
	}
	out := []networkTarget{}
	for _, e := range envs {
		if e.ID != env.ID && !perms.Can(authz.ProjectRead, &e.ProjectID) {
			continue
		}
		names := byEnv[e.ID]
		if names == nil {
			names = []string{}
		}
		out = append(out, networkTarget{ProjectID: e.ProjectID, ProjectName: e.ProjectName, EnvironmentID: e.ID, EnvironmentName: e.Name, Apps: names})
	}
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}
