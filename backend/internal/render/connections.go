package render

import "slices"

// Changing who may call whom, one pair at a time. The canvas edits a connection as a whole:
// the caller's egress rules and the target's ingress rules move together.

// AllowedPorts tells whether an app's rules let traffic with another app through, and on
// which ports. No ports means every port.
func (e Environment) AllowedPorts(rules []PolicyRule, peer App) (ports []PolicyPort, ok bool) {
	ports, all, ok := allowedPorts(rules, peer, appLabels(e, peer), e.namespaceLabels(), e.ID)
	if all || !ok {
		return []PolicyPort{}, ok
	}
	return uniquePorts(ports), true
}

func (e Environment) namespaceLabels() map[string]string {
	out := envLabels(e)
	out["kubernetes.io/metadata.name"] = e.Namespace
	return out
}

// Allow lets traffic with an app through on exactly these ports, or on every port when there
// are none. Rules that already say just that are left as they are.
func (e Environment) Allow(rules []PolicyRule, peer App, ports []PolicyPort, others []App) []PolicyRule {
	if now, ok := e.AllowedPorts(rules, peer); ok && samePorts(now, ports) {
		return rules
	}
	return append(e.Disallow(rules, peer, others), PolicyRule{Peers: []Peer{{Kind: PeerWorkload, Environment: e.ID, App: peer.Name, Ports: uniquePorts(ports)}}})
}

// Disallow stops the rules from letting traffic with an app through. A rule that lets it
// through along with others, such as one for all apps, then names those of the others it
// covered, so nothing else changes. others are the environment's other apps, without the one
// the rules belong to.
func (e Environment) Disallow(rules []PolicyRule, peer App, others []App) []PolicyRule {
	out := make([]PolicyRule, 0, len(rules))
	for _, r := range rules {
		kept := make([]Peer, 0, len(r.Peers))
		for _, p := range r.Peers {
			one := []PolicyRule{{Peers: []Peer{p}}}
			if _, ok := e.AllowedPorts(one, peer); !ok {
				kept = append(kept, p)
				continue
			}
			for _, o := range others {
				if o.Name == peer.Name {
					continue
				}
				if _, ok := e.AllowedPorts(one, o); ok {
					kept = append(kept, Peer{Kind: PeerWorkload, Environment: e.ID, App: o.Name, Ports: slices.Clone(p.Ports)})
				}
			}
		}
		// A rule takes 20 peers at most.
		for chunk := range slices.Chunk(kept, 20) {
			out = append(out, PolicyRule{Peers: chunk})
		}
	}
	return out
}

// WithoutNode drops the peers that link an app with something outside the environment, by the
// ID its node has on the canvas. It tells whether there were any.
func (e Environment) WithoutNode(rules []PolicyRule, node, direction string, observed []ObservedPolicy) ([]PolicyRule, bool) {
	found := false
	out := make([]PolicyRule, 0, len(rules))
	for _, r := range rules {
		kept := make([]Peer, 0, len(r.Peers))
		for _, p := range r.Peers {
			if e.reaches(p, node, direction, observed) {
				found = true
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) > 0 {
			out = append(out, PolicyRule{Peers: kept})
		}
	}
	return out, found
}

// reaches tells whether a peer on its own makes the link with a node.
func (e Environment) reaches(p Peer, node, direction string, observed []ObservedPolicy) bool {
	rules := []PolicyRule{{Peers: []Peer{p}}}
	app := App{Name: "app"}
	if direction == "in" {
		app.Spec.Network.Ingress = rules
	} else {
		app.Spec.Network.Egress = rules
	}
	_, links := ExternalLinks(e, []App{app}, observed, nil)
	return slices.ContainsFunc(links, func(l ExternalLink) bool { return l.Node == node && l.Direction == direction && l.Ours })
}

// WithoutElsewhere drops the peers that name another environment. Older rules could; they let
// nothing through, and rules that hold one can't be saved.
func (e Environment) WithoutElsewhere(rules []PolicyRule) []PolicyRule {
	out := make([]PolicyRule, 0, len(rules))
	for _, r := range rules {
		kept := slices.DeleteFunc(slices.Clone(r.Peers), func(p Peer) bool { return p.Kind == PeerWorkload && p.Environment != e.ID })
		if len(kept) > 0 {
			out = append(out, PolicyRule{Peers: kept})
		}
	}
	return out
}

func samePorts(a, b []PolicyPort) bool {
	a, b = uniquePorts(a), uniquePorts(b)
	if len(a) != len(b) {
		return false
	}
	for _, p := range a {
		if !slices.Contains(b, p) {
			return false
		}
	}
	return true
}
