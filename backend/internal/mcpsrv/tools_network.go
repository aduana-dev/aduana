package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"aduana/backend/internal/render"
)

// Network policies, per app: which apps of the environment and which admin-kept
// destinations an app may reach, and who may reach it. Every change is a pending change
// like any other setting: undone by a discard, live after a deploy.

const (
	routeNetwork      = "PUT /projects/{projectID}/environments/{environmentID}/apps/{appID}/network"
	routeDestinations = "GET /network-destinations"
)

type apiDestination struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Cidrs       []string `json:"cidrs"`
}

func (c *call) destinations(ctx context.Context) ([]apiDestination, error) {
	var res struct {
		Destinations []apiDestination `json:"destinations"`
	}
	return res.Destinations, c.get(ctx, routeDestinations, nil, nil, &res)
}

// network reads an app's latest network settings out of its spec.
func network(a apiApp) (render.NetworkSpec, error) {
	var n render.NetworkSpec
	raw, err := json.Marshal(a.Spec["network"])
	if err != nil {
		return n, err
	}
	if string(raw) != "null" {
		if err := json.Unmarshal(raw, &n); err != nil {
			return n, err
		}
	}
	if n.Ingress == nil {
		n.Ingress = []render.PolicyRule{}
	}
	if n.Egress == nil {
		n.Egress = []render.PolicyRule{}
	}
	return n, nil
}

func (c *call) putNetwork(ctx context.Context, a appRef, n render.NetworkSpec) error {
	return c.do(ctx, routeNetwork, a.params(), nil, n, nil)
}

// parsePorts reads "8080", "8080/TCP", "5000-5010", "53/UDP"; none means every port.
func parsePorts(in []string) ([]render.PolicyPort, error) {
	out := []render.PolicyPort{}
	for _, raw := range in {
		spec, proto, _ := strings.Cut(strings.TrimSpace(raw), "/")
		proto = strings.ToUpper(proto)
		if proto == "" {
			proto = "TCP"
		}
		if proto != "TCP" && proto != "UDP" && proto != "SCTP" {
			return nil, fmt.Errorf("%q: the protocol must be TCP, UDP or SCTP", raw)
		}
		var p render.PolicyPort
		p.Protocol = proto
		from, to, isRange := strings.Cut(spec, "-")
		if _, err := fmt.Sscan(from, &p.Port); err != nil || p.Port < 1 || p.Port > 65535 {
			return nil, fmt.Errorf("%q is not a port", raw)
		}
		if isRange {
			if _, err := fmt.Sscan(to, &p.EndPort); err != nil || p.EndPort <= p.Port || p.EndPort > 65535 {
				return nil, fmt.Errorf("%q is not a port range", raw)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

func portsText(ps []render.PolicyPort) string {
	if len(ps) == 0 {
		return "every port"
	}
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = fmt.Sprintf("%d/%s", p.Port, p.Protocol)
		if p.EndPort != 0 {
			parts[i] = fmt.Sprintf("%d-%d/%s", p.Port, p.EndPort, p.Protocol)
		}
	}
	return strings.Join(parts, ", ")
}

// peerApp is the app a peer names, for peers that name one.
func peerApp(p render.Peer) string {
	switch p.Kind {
	case render.PeerWorkload, render.PeerApp:
		return p.App
	}
	return ""
}

// addPeer adds a peer to a direction's rules, or widens the ports of one already there.
func addPeer(rules []render.PolicyRule, peer render.Peer, same func(render.Peer) bool) []render.PolicyRule {
	for ri, r := range rules {
		for pi, p := range r.Peers {
			if same(p) {
				if len(p.Ports) == 0 || len(peer.Ports) == 0 {
					rules[ri].Peers[pi].Ports = []render.PolicyPort{} // Every port already, or now
				} else {
					for _, np := range peer.Ports {
						if !slices.Contains(p.Ports, np) {
							rules[ri].Peers[pi].Ports = append(rules[ri].Peers[pi].Ports, np)
						}
					}
				}
				return rules
			}
		}
	}
	return append(rules, render.PolicyRule{Peers: []render.Peer{peer}})
}

// removePeers drops the peers that match, and rules left empty. It reports how many it dropped.
func removePeers(rules []render.PolicyRule, match func(render.Peer) bool) ([]render.PolicyRule, int) {
	out, n := []render.PolicyRule{}, 0
	for _, r := range rules {
		kept := []render.Peer{}
		for _, p := range r.Peers {
			if match(p) {
				n++
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) > 0 {
			out = append(out, render.PolicyRule{Peers: kept})
		}
	}
	return out, n
}

// networkModel is how aduana's network policies work, said with every answer about them,
// so a model doesn't assume that an app with no rules can reach anything.
const networkModel = "Outbound traffic is always restricted: an app may reach only DNS, the apps and destinations its out rules name, " +
	"and the destinations an admin gives every app by default. Traffic from other apps is denied unless an in rule allows it."

// Inputs and outputs.

type ConnectIn struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	From        string   `json:"from" jsonschema:"the app that makes the calls"`
	To          string   `json:"to" jsonschema:"the app it calls"`
	Ports       []string `json:"ports,omitempty" jsonschema:"ports of the called app, such as 8080 or 53/UDP or 5000-5010; empty allows every port"`
}

type DestinationIn struct {
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	App         string   `json:"app"`
	Destination string   `json:"destination" jsonschema:"a destination's name, from get_network_rules"`
	Ports       []string `json:"ports,omitempty" jsonschema:"such as 443 or 5432; empty allows every port"`
}

type RuleOut struct {
	Direction string `json:"direction" jsonschema:"in (who may call this app) or out (what this app may call)"`
	Peer      string `json:"peer"`
	Ports     string `json:"ports"`
	Note      string `json:"note,omitempty"`
}

type NetworkOut struct {
	App                 string           `json:"app"`
	HowItWorks          string           `json:"howItWorks"`
	Rules               []RuleOut        `json:"rules"`
	Destinations        []DestinationOut `json:"availableDestinations,omitempty" jsonschema:"destinations admins keep, which rules can name"`
	PendingSinceDeploy  bool             `json:"pendingSinceDeploy,omitempty" jsonschema:"the app has saved changes that aren't deployed; these rules are the saved ones"`
	CallableFromOutside []string         `json:"externalEndpoints,omitempty"`
}

type DestinationOut struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Addresses   []string `json:"addresses"`
}

func describeRules(n render.NetworkSpec, dests []apiDestination) []RuleOut {
	byID := map[string]string{}
	for _, d := range dests {
		byID[d.ID] = d.Name
	}
	out := []RuleOut{}
	for _, side := range []struct {
		dir   string
		rules []render.PolicyRule
	}{{"in", n.Ingress}, {"out", n.Egress}} {
		for _, r := range side.rules {
			for _, p := range r.Peers {
				ro := RuleOut{Direction: side.dir, Ports: portsText(p.Ports)}
				switch p.Kind {
				case render.PeerWorkload, render.PeerApp:
					ro.Peer = "app " + p.App
					if p.App == render.AllApps {
						ro.Peer = "every app in this environment"
					}
				case render.PeerDestination:
					ro.Peer = "destination " + firstNonEmpty(byID[p.Destination], p.Destination)
				default:
					ro.Peer = p.Kind
					ro.Note = "an older kind of rule; change it in the web app"
				}
				out = append(out, ro)
			}
		}
	}
	return out
}

func init() {
	define(&mcp.Tool{Name: "get_network_rules", Title: "Read an app's network policy",
		Description: "An app's network policy (ingress and egress rules): which apps of the environment may call an app, and which apps and destinations it may call, plus the destinations admins keep that rules can name. An app may only call what its out rules allow, and only apps its in rules allow may call it."},
		false, with(routeDestinations), func(ctx context.Context, c *call, in AppIn) (NetworkOut, error) {
			a, err := c.resolveApp(ctx, in)
			if err != nil {
				return NetworkOut{}, err
			}
			n, err := network(a.app)
			if err != nil {
				return NetworkOut{}, err
			}
			dests, err := c.destinations(ctx)
			if err != nil {
				return NetworkOut{}, err
			}
			out := NetworkOut{App: a.app.Name, HowItWorks: networkModel, Rules: describeRules(n, dests),
				PendingSinceDeploy: a.app.DeployedRevision == nil || *a.app.DeployedRevision != a.app.LatestRevision}
			for _, d := range dests {
				out.Destinations = append(out.Destinations, DestinationOut{Name: d.Name, Description: d.Description, Addresses: d.Cidrs})
			}
			return out, nil
		})

	safe := false
	define(&mcp.Tool{Name: "connect_apps", Title: "Allow traffic from one app to another",
		Description: "Network policy: allows traffic from one app to another app in the same environment, on given ports. Use it whenever one app must call, reach or connect to another. It adds an outbound rule on the caller and an inbound rule on the called app, as dragging one app onto another does in the web app. Both are saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeNetwork, routeChanges), func(ctx context.Context, c *call, in ConnectIn) (SavedOut, error) {
			from, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.From})
			if err != nil {
				return SavedOut{}, err
			}
			to, err := findApp(from.all, from.env, in.To)
			if err != nil {
				return SavedOut{}, err
			}
			if to.ID == from.app.ID {
				return SavedOut{}, errors.New("an app doesn't need a rule to call itself")
			}
			ports, err := parsePorts(in.Ports)
			if err != nil {
				return SavedOut{}, err
			}
			envID := from.env.environmentID
			sameApp := func(name string) func(render.Peer) bool {
				return func(p render.Peer) bool { return peerApp(p) == name }
			}
			// The caller lets the traffic out.
			out, err := network(from.app)
			if err != nil {
				return SavedOut{}, err
			}
			out.Egress = addPeer(out.Egress, render.Peer{Kind: render.PeerWorkload, Environment: envID, App: to.Name, Ports: ports}, sameApp(to.Name))
			if err := c.putNetwork(ctx, from, out); err != nil {
				return SavedOut{}, err
			}
			// The called app lets it in.
			target := appRef{env: from.env, app: to, all: from.all}
			inbound, err := network(to)
			if err != nil {
				return SavedOut{}, err
			}
			inbound.Ingress = addPeer(inbound.Ingress, render.Peer{Kind: render.PeerWorkload, Environment: envID, App: from.app.Name, Ports: ports}, sameApp(from.app.Name))
			if err := c.putNetwork(ctx, target, inbound); err != nil {
				return SavedOut{}, fmt.Errorf("%s may now call out to %s, but letting it into %s failed: %w", from.app.Name, to.Name, to.Name, err)
			}
			saved, err := c.saved(ctx, from.env, from.app.ID, fmt.Sprintf("%s may call %s on %s", from.app.Name, to.Name, portsText(ports)))
			saved.Next = savedNext + " Deploy both apps, or the whole environment, for the connection to work."
			return saved, err
		})

	define(&mcp.Tool{Name: "disconnect_apps", Title: "Block traffic from one app to another",
		Description: "Network policy: removes the rules that let one app call another: the caller's outbound rule and the called app's inbound rule. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeNetwork, routeChanges), func(ctx context.Context, c *call, in ConnectIn) (SavedOut, error) {
			from, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.From})
			if err != nil {
				return SavedOut{}, err
			}
			to, err := findApp(from.all, from.env, in.To)
			if err != nil {
				return SavedOut{}, err
			}
			out, err := network(from.app)
			if err != nil {
				return SavedOut{}, err
			}
			var n1, n2 int
			out.Egress, n1 = removePeers(out.Egress, func(p render.Peer) bool { return peerApp(p) == to.Name })
			if n1 > 0 {
				if err := c.putNetwork(ctx, from, out); err != nil {
					return SavedOut{}, err
				}
			}
			inbound, err := network(to)
			if err != nil {
				return SavedOut{}, err
			}
			inbound.Ingress, n2 = removePeers(inbound.Ingress, func(p render.Peer) bool { return peerApp(p) == from.app.Name })
			if n2 > 0 {
				if err := c.putNetwork(ctx, appRef{env: from.env, app: to, all: from.all}, inbound); err != nil {
					return SavedOut{}, err
				}
			}
			if n1+n2 == 0 {
				return SavedOut{Saved: fmt.Sprintf("no rule lets %s call %s; nothing changed", from.app.Name, to.Name), Pending: []PendingItem{}}, nil
			}
			return c.saved(ctx, from.env, from.app.ID, fmt.Sprintf("%s may no longer call %s", from.app.Name, to.Name))
		})

	define(&mcp.Tool{Name: "allow_destination", Title: "Allow an app to reach an external destination",
		Description: "Network policy (egress): lets an app call a destination admins keep outside the environment (a database outside the cluster, an external API…), by name. For another app in the same environment use connect_apps instead. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeDestinations, routeNetwork, routeChanges), func(ctx context.Context, c *call, in DestinationIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			dests, err := c.destinations(ctx)
			if err != nil {
				return SavedOut{}, err
			}
			ids, names := make([]string, len(dests)), make([]string, len(dests))
			for i, d := range dests {
				ids[i], names[i] = d.ID, d.Name
			}
			i, ok := match(in.Destination, ids, names)
			if !ok {
				return SavedOut{}, notFound("destination (admins keep them on the Network destinations page)", in.Destination, names)
			}
			ports, err := parsePorts(in.Ports)
			if err != nil {
				return SavedOut{}, err
			}
			n, err := network(a.app)
			if err != nil {
				return SavedOut{}, err
			}
			id := dests[i].ID
			n.Egress = addPeer(n.Egress, render.Peer{Kind: render.PeerDestination, Destination: id, Ports: ports},
				func(p render.Peer) bool { return p.Kind == render.PeerDestination && p.Destination == id })
			if err := c.putNetwork(ctx, a, n); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, fmt.Sprintf("%s may reach %s on %s", a.app.Name, dests[i].Name, portsText(ports)))
		})

	define(&mcp.Tool{Name: "remove_destination", Title: "Block an app from an external destination",
		Description: "Network policy (egress): removes an app's rule for a destination. Saved, not deployed.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &safe, IdempotentHint: true}},
		true, with(routeDestinations, routeNetwork, routeChanges), func(ctx context.Context, c *call, in DestinationIn) (SavedOut, error) {
			a, err := c.resolveApp(ctx, AppIn{in.Project, in.Environment, in.App})
			if err != nil {
				return SavedOut{}, err
			}
			dests, err := c.destinations(ctx)
			if err != nil {
				return SavedOut{}, err
			}
			want := in.Destination
			for _, d := range dests {
				if strings.EqualFold(d.Name, in.Destination) {
					want = d.ID
				}
			}
			n, err := network(a.app)
			if err != nil {
				return SavedOut{}, err
			}
			var removed int
			n.Egress, removed = removePeers(n.Egress, func(p render.Peer) bool { return p.Kind == render.PeerDestination && p.Destination == want })
			if removed == 0 {
				return SavedOut{Saved: fmt.Sprintf("%s has no rule for %s; nothing changed", a.app.Name, in.Destination), Pending: []PendingItem{}}, nil
			}
			if err := c.putNetwork(ctx, a, n); err != nil {
				return SavedOut{}, err
			}
			return c.saved(ctx, a.env, a.app.ID, fmt.Sprintf("%s may no longer reach %s", a.app.Name, in.Destination))
		})
}
