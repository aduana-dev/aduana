package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"

	"aduana/backend/internal/audit"
	"aduana/backend/internal/render"
	"aduana/backend/internal/store"
)

// --- Admin-kept network destinations ---

type destinationRequest struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	CIDRs       []string `json:"cidrs"`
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
	seen := map[string]bool{}
	out := []string{}
	for _, c := range d.CIDRs {
		c = strings.TrimSpace(c)
		if ip := net.ParseIP(c); ip != nil {
			if ip.To4() != nil {
				c += "/32"
			} else {
				c += "/128"
			}
		}
		if _, _, err := net.ParseCIDR(c); err != nil {
			return badRequest(fmt.Sprintf("%q isn't an IP address or CIDR", c))
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	d.CIDRs = out
	return nil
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
		Changes: map[string]any{"name": req.Name, "cidrs": req.CIDRs}}
	err := s.audit.Mutate(ctx, ev, func(q *store.Queries, ev *audit.Event) error {
		if err := uniqueDestination(ctx, q, req.Name, uuid.Nil); err != nil {
			return err
		}
		var err error
		out, err = q.CreateNetworkDestination(ctx, store.CreateNetworkDestinationParams{Name: req.Name, Description: req.Description, Cidrs: req.CIDRs, CreatedBy: &by})
		ev.TargetID = out.ID.String()
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// updateDestination changes a destination. Environments pick up new addresses on their next deploy.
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
		Changes: map[string]any{"name": req.Name, "cidrs": req.CIDRs}}
	err = s.audit.Mutate(ctx, ev, func(q *store.Queries, _ *audit.Event) error {
		if err := uniqueDestination(ctx, q, req.Name, id); err != nil {
			return err
		}
		var err error
		out, err = q.UpdateNetworkDestination(ctx, store.UpdateNetworkDestinationParams{ID: id, Name: req.Name, Description: req.Description, Cidrs: req.CIDRs})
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

// destinationCIDRs loads the addresses of every destination the apps use.
func destinationCIDRs(ctx context.Context, q *store.Queries, apps []render.App) (map[string][]string, error) {
	ids := []uuid.UUID{}
	for _, a := range apps {
		for _, id := range a.Spec.Network.Destinations() {
			if u, err := uuid.Parse(id); err == nil {
				ids = append(ids, u)
			}
		}
	}
	out := map[string][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.NetworkDestinationsByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID.String()] = row.Cidrs
	}
	return out, nil
}

// checkNetworkRefs makes sure the apps and destinations a spec's rules name exist. Apps
// can't list raw IP blocks: addresses outside the cluster come from the destinations an
// admin keeps.
func checkNetworkRefs(ctx context.Context, q *store.Queries, env store.Environment, self string, n render.NetworkSpec) error {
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
}

// environmentLinks works out the canvas links from the apps' network policies.
func (s *Server) environmentLinks(ctx context.Context, env store.Environment, rows []store.ListAppsRow) ([]linkView, error) {
	renv := render.Environment{ID: env.ID.String(), Namespace: env.Namespace, Name: env.Name}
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
		get(l.From, l.To).State = l.State
	}
	for _, l := range render.Links(renv, deployed) {
		if _, ok := ids[l.From]; ok {
			if _, ok := ids[l.To]; ok {
				get(l.From, l.To).LiveState = l.State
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
