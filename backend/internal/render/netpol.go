package render

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
)

// NetworkSpec is an app's network policies, shaped like Kubernetes NetworkPolicy. Inbound
// traffic is denied unless an ingress rule allows it. Outbound traffic is always restricted:
// only DNS, the egress rules and the platform's default destinations are allowed.
// EgressRestricted is kept for compatibility and is always true once normalized.
type NetworkSpec struct {
	Ingress          []PolicyRule `json:"ingress"`
	EgressRestricted bool         `json:"egressRestricted"`
	Egress           []PolicyRule `json:"egress"`
}

// PolicyRule groups peers. Traffic from (ingress) or to (egress) any of them is allowed,
// each on its own ports.
type PolicyRule struct {
	Peers []Peer `json:"peers"`
}

// UnmarshalJSON also reads rules saved when ports applied to the whole rule. Those ports
// move onto each peer, which allows exactly the same traffic.
func (r *PolicyRule) UnmarshalJSON(data []byte) error {
	var v struct {
		Peers []Peer       `json:"peers"`
		Ports []PolicyPort `json:"ports"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	r.Peers = v.Peers
	if len(v.Ports) > 0 {
		for i := range r.Peers {
			if len(r.Peers[i].Ports) == 0 {
				r.Peers[i].Ports = append([]PolicyPort(nil), v.Ports...)
			}
		}
	}
	return nil
}

// Peer kinds.
const (
	PeerApp         = "app"         // An app in the same environment, by name
	PeerSelector    = "selector"    // Pods and namespaces by labels
	PeerCIDR        = "cidr"        // An IP block, with exceptions. Only read from older revisions; apps can't add one
	PeerDestination = "destination" // A named destination kept by an admin
	PeerWorkload    = "workload"    // An app in this environment, or every app in it, by environment ID and name
)

// AllApps, as a workload peer's App, means every app in the environment.
const AllApps = "*"

type Peer struct {
	Kind string `json:"kind"`
	// App is the app's name, for PeerApp.
	App string `json:"app,omitempty"`
	// PodSelector and NamespaceSelector, for PeerSelector. A missing NamespaceSelector
	// means the app's own namespace; an empty one means every namespace.
	PodSelector       *LabelSelector `json:"podSelector,omitempty"`
	NamespaceSelector *LabelSelector `json:"namespaceSelector,omitempty"`
	// CIDR and Except, for PeerCIDR.
	CIDR   string   `json:"cidr,omitempty"`
	Except []string `json:"except,omitempty"`
	// Destination is the ID of an admin-kept destination, for PeerDestination.
	Destination string `json:"destination,omitempty"`
	// Environment is the app's own environment ID, for PeerWorkload, with App naming one of
	// its apps, or AllApps for every app in it. The backend turns these into pod selectors,
	// so people never write labels by hand. Rules can't name other environments: apps there
	// connect through each other's external endpoints, and older rules that do are skipped.
	Environment string `json:"environment,omitempty"`
	// Ports this peer may use. None means every port.
	Ports []PolicyPort `json:"ports"`
}

type LabelSelector struct {
	MatchLabels      map[string]string `json:"matchLabels,omitempty"`
	MatchExpressions []LabelExpression `json:"matchExpressions,omitempty"`
}

type LabelExpression struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"` // In, NotIn, Exists, DoesNotExist
	Values   []string `json:"values,omitempty"`
}

// PolicyPort is one port, or a range from Port to EndPort.
type PolicyPort struct {
	Protocol string `json:"protocol"` // TCP, UDP, or SCTP
	Port     int32  `json:"port"`
	EndPort  int32  `json:"endPort,omitempty"`
}

// UnmarshalJSON also reads the earlier, simpler settings.
func (n *NetworkSpec) UnmarshalJSON(data []byte) error {
	type plain NetworkSpec
	var v struct {
		plain
		AllowFromEnvironment bool `json:"allowFromEnvironment"`
		RestrictEgress       bool `json:"restrictEgress"`
		EgressAllow          []struct {
			CIDR string `json:"cidr"`
			Port int32  `json:"port"`
		} `json:"egressAllow"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*n = NetworkSpec(v.plain)
	n.EgressRestricted = true
	if v.AllowFromEnvironment {
		n.Ingress = append(n.Ingress, PolicyRule{Peers: []Peer{{Kind: PeerSelector, PodSelector: &LabelSelector{}}}})
	}
	if v.RestrictEgress {
		for _, r := range v.EgressAllow {
			peer := Peer{Kind: PeerCIDR, CIDR: r.CIDR}
			if r.Port != 0 {
				peer.Ports = []PolicyPort{{Protocol: "TCP", Port: r.Port}}
			}
			n.Egress = append(n.Egress, PolicyRule{Peers: []Peer{peer}})
		}
	}
	return nil
}

func (n *NetworkSpec) normalize() {
	n.EgressRestricted = true
	n.Ingress = normalizeRules(n.Ingress)
	n.Egress = normalizeRules(n.Egress)
}

func normalizeRules(rules []PolicyRule) []PolicyRule {
	out := make([]PolicyRule, 0, len(rules))
	for _, r := range rules {
		if r.Peers == nil {
			r.Peers = []Peer{}
		}
		for i := range r.Peers {
			p := &r.Peers[i]
			p.Kind = strings.TrimSpace(p.Kind)
			p.App = strings.TrimSpace(p.App)
			p.CIDR = strings.TrimSpace(p.CIDR)
			for j := range p.Except {
				p.Except[j] = strings.TrimSpace(p.Except[j])
			}
			p.Destination = strings.TrimSpace(p.Destination)
			p.Environment = strings.TrimSpace(p.Environment)
			if p.Ports == nil {
				p.Ports = []PolicyPort{}
			}
			for j := range p.Ports {
				p.Ports[j].Protocol = strings.ToUpper(strings.TrimSpace(p.Ports[j].Protocol))
				if p.Ports[j].Protocol == "" {
					p.Ports[j].Protocol = "TCP"
				}
			}
		}
		out = append(out, r)
	}
	return mergePeers(out)
}

// mergePeers keeps one peer per target across a direction's rules, so allowing the same app
// or destination again never piles up rules. A repeat adds its ports to the first; one that
// allows every port makes the first allow every port. Rules left without peers go, while
// a rule that came in empty stays for validation to refuse.
func mergePeers(rules []PolicyRule) []PolicyRule {
	first := map[string][2]int{} // Target to rule and peer index
	out := make([]PolicyRule, 0, len(rules))
	for _, r := range rules {
		if len(r.Peers) == 0 {
			out = append(out, r)
			continue
		}
		kept := make([]Peer, 0, len(r.Peers))
		for _, p := range r.Peers {
			p.Ports = uniquePorts(p.Ports)
			key := p.target()
			at, seen := first[key]
			if !seen {
				first[key] = [2]int{len(out), len(kept)}
				kept = append(kept, p)
				continue
			}
			var prev *Peer
			if at[0] < len(out) {
				prev = &out[at[0]].Peers[at[1]] // An earlier rule
			} else {
				prev = &kept[at[1]] // This one
			}
			switch {
			case len(prev.Ports) == 0:
			case len(p.Ports) == 0:
				prev.Ports = []PolicyPort{}
			default:
				prev.Ports = uniquePorts(append(prev.Ports, p.Ports...))
			}
		}
		if len(kept) > 0 {
			out = append(out, PolicyRule{Peers: kept})
		}
	}
	return out
}

// target names what a peer allows, ports aside.
func (p Peer) target() string {
	raw, _ := json.Marshal(Peer{Kind: p.Kind, App: p.App, PodSelector: p.PodSelector, NamespaceSelector: p.NamespaceSelector,
		CIDR: p.CIDR, Except: p.Except, Destination: p.Destination, Environment: p.Environment})
	return string(raw)
}

func uniquePorts(ports []PolicyPort) []PolicyPort {
	out := make([]PolicyPort, 0, len(ports))
	seen := map[PolicyPort]bool{}
	for _, p := range ports {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

var (
	labelKeyPattern   = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	labelValuePattern = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$`)
	uuidPattern       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func (n *NetworkSpec) validate() error {
	if err := validateRules("ingress", n.Ingress); err != nil {
		return err
	}
	return validateRules("egress", n.Egress)
}

func validateRules(dir string, rules []PolicyRule) error {
	if len(rules) > 50 {
		return fmt.Errorf("an app can have at most 50 %s rules", dir)
	}
	for i, r := range rules {
		where := fmt.Sprintf("%s rule %d", dir, i+1)
		if len(r.Peers) == 0 {
			return fmt.Errorf("%s needs at least one source or destination", where)
		}
		if len(r.Peers) > 20 {
			return fmt.Errorf("%s can have at most 20 peers", where)
		}
		for _, p := range r.Peers {
			if err := p.validate(); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if len(p.Ports) > 20 {
				return fmt.Errorf("%s: a peer can have at most 20 ports", where)
			}
			for _, port := range p.Ports {
				if err := port.validate(); err != nil {
					return fmt.Errorf("%s: %w", where, err)
				}
			}
		}
	}
	return nil
}

func (p Peer) validate() error {
	switch p.Kind {
	case PeerApp:
		if ValidName(p.App, 40) != nil {
			return fmt.Errorf("%q isn't an app name", p.App)
		}
	case PeerSelector:
		if p.PodSelector == nil && p.NamespaceSelector == nil {
			return errors.New("a selector needs pod labels, namespace labels, or both")
		}
		for _, sel := range []*LabelSelector{p.PodSelector, p.NamespaceSelector} {
			if err := sel.validate(); err != nil {
				return err
			}
		}
	case PeerCIDR:
		_, block, err := net.ParseCIDR(p.CIDR)
		if err != nil {
			return fmt.Errorf("%q isn't a valid CIDR. Use something like 10.0.0.0/8", p.CIDR)
		}
		ones, _ := block.Mask.Size()
		for _, ex := range p.Except {
			ip, sub, err := net.ParseCIDR(ex)
			if err != nil {
				return fmt.Errorf("the exception %q isn't a valid CIDR", ex)
			}
			exOnes, _ := sub.Mask.Size()
			if !block.Contains(ip) || exOnes <= ones || (block.IP.To4() == nil) != (ip.To4() == nil) {
				return fmt.Errorf("the exception %s must be a smaller range inside %s", ex, p.CIDR)
			}
		}
	case PeerDestination:
		if !uuidPattern.MatchString(p.Destination) {
			return errors.New("choose a destination from the list")
		}
	case PeerWorkload:
		if !uuidPattern.MatchString(p.Environment) {
			return errors.New("choose a project and environment")
		}
		if p.App != AllApps && ValidName(p.App, 40) != nil {
			return errors.New("choose an app, or all apps")
		}
	default:
		return fmt.Errorf("%q isn't a kind of peer. Use workload, app, selector, or destination", p.Kind)
	}
	return nil
}

func (s *LabelSelector) validate() error {
	if s == nil {
		return nil
	}
	for k, v := range s.MatchLabels {
		if !labelKeyPattern.MatchString(k) || len(k) > 253 {
			return fmt.Errorf("%q isn't a valid label key", k)
		}
		if !labelValuePattern.MatchString(v) {
			return fmt.Errorf("%q isn't a valid label value", v)
		}
	}
	for _, e := range s.MatchExpressions {
		if !labelKeyPattern.MatchString(e.Key) {
			return fmt.Errorf("%q isn't a valid label key", e.Key)
		}
		switch e.Operator {
		case "In", "NotIn":
			if len(e.Values) == 0 {
				return fmt.Errorf("%s %s needs at least one value", e.Key, e.Operator)
			}
		case "Exists", "DoesNotExist":
			if len(e.Values) > 0 {
				return fmt.Errorf("%s %s takes no values", e.Key, e.Operator)
			}
		default:
			return fmt.Errorf("%q isn't an operator. Use In, NotIn, Exists, or DoesNotExist", e.Operator)
		}
		for _, v := range e.Values {
			if !labelValuePattern.MatchString(v) {
				return fmt.Errorf("%q isn't a valid label value", v)
			}
		}
	}
	return nil
}

func (p PolicyPort) validate() error {
	if p.Protocol != "TCP" && p.Protocol != "UDP" && p.Protocol != "SCTP" {
		return errors.New("a port's protocol must be TCP, UDP, or SCTP")
	}
	if p.Port < 1 || p.Port > 65535 {
		return errors.New("ports must be between 1 and 65535")
	}
	if p.EndPort != 0 && (p.EndPort < p.Port || p.EndPort > 65535) {
		return fmt.Errorf("the range %d-%d must end at or after it starts, and no higher than 65535", p.Port, p.EndPort)
	}
	return nil
}

// Destinations returns the IDs of the admin-kept destinations the spec uses.
func (n NetworkSpec) Destinations() []string {
	seen := map[string]bool{}
	for _, rules := range [][]PolicyRule{n.Ingress, n.Egress} {
		for _, r := range rules {
			for _, p := range r.Peers {
				if p.Kind == PeerDestination {
					seen[p.Destination] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// WithDefaultEgress adds the admin's default destinations to an app whose egress is
// restricted, as one rule allowing all ports. Destinations the app already names keep its
// own rules.
func (n NetworkSpec) WithDefaultEgress(ids []string) NetworkSpec {
	n.EgressRestricted = true
	if len(ids) == 0 {
		return n
	}
	have := map[string]bool{}
	for _, r := range n.Egress {
		for _, p := range r.Peers {
			if p.Kind == PeerDestination {
				have[p.Destination] = true
			}
		}
	}
	peers := []Peer{}
	for _, id := range ids {
		if !have[id] {
			peers = append(peers, Peer{Kind: PeerDestination, Destination: id})
		}
	}
	if len(peers) == 0 {
		return n
	}
	n.Egress = append(append([]PolicyRule{}, n.Egress...), PolicyRule{Peers: peers})
	return n
}

// Apps returns the app names the spec's rules name.
func (n NetworkSpec) Apps() []string {
	seen := map[string]bool{}
	for _, rules := range [][]PolicyRule{n.Ingress, n.Egress} {
		for _, r := range rules {
			for _, p := range r.Peers {
				if p.Kind == PeerApp {
					seen[p.App] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// --- Rendering ---

// outsideAduana is the selector narrowed to namespaces that aren't aduana environments,
// so a label selector can't open a way into another project or environment.
func (s *LabelSelector) outsideAduana() *LabelSelector {
	out := &LabelSelector{MatchLabels: s.MatchLabels}
	out.MatchExpressions = append(append([]LabelExpression{}, s.MatchExpressions...), LabelExpression{Key: labelProject, Operator: "DoesNotExist"})
	return out
}

// IsAduanaNamespace tells whether a namespace's labels mark it as an aduana environment's.
func IsAduanaNamespace(labels map[string]string) bool {
	_, ok := labels[labelProject]
	return ok
}

func (s *LabelSelector) render() obj {
	out := obj{}
	if len(s.MatchLabels) > 0 {
		out["matchLabels"] = s.MatchLabels
	}
	if len(s.MatchExpressions) > 0 {
		exprs := []obj{}
		for _, e := range s.MatchExpressions {
			x := obj{"key": e.Key, "operator": e.Operator}
			if len(e.Values) > 0 {
				x["values"] = e.Values
			}
			exprs = append(exprs, x)
		}
		out["matchExpressions"] = exprs
	}
	return out
}

func (e Environment) renderPeers(peers []Peer) ([]obj, error) {
	ownNS := envLabels(e)
	ownNS["kubernetes.io/metadata.name"] = e.Namespace
	out := []obj{}
	for _, p := range peers {
		switch p.Kind {
		case PeerApp:
			out = append(out, obj{"podSelector": obj{"matchLabels": obj{labelApp: p.App}}})
		case PeerSelector:
			x := obj{}
			if p.PodSelector != nil {
				x["podSelector"] = p.PodSelector.render()
			}
			if p.NamespaceSelector != nil {
				x["namespaceSelector"] = p.NamespaceSelector.outsideAduana().render()
				// The selector never reaches other aduana environments, but it may still
				// pick this one, which the namespace selector above now leaves out.
				if p.NamespaceSelector.matches(ownNS) {
					own := obj{"podSelector": obj{}}
					if p.PodSelector != nil {
						own["podSelector"] = p.PodSelector.render()
					}
					out = append(out, own)
				}
			}
			out = append(out, x)
		case PeerCIDR:
			block := obj{"cidr": p.CIDR}
			if len(p.Except) > 0 {
				block["except"] = p.Except
			}
			out = append(out, obj{"ipBlock": block})
		case PeerWorkload:
			pods := obj{}
			if p.App != AllApps {
				pods = obj{"matchLabels": obj{labelApp: p.App}}
			}
			// Another environment, named by an older rule, lets nothing through: apps
			// there connect through external endpoints.
			if p.Environment == e.ID {
				out = append(out, obj{"podSelector": pods})
			}
		case PeerDestination:
			d, ok := e.Destinations[p.Destination]
			if !ok {
				return nil, fmt.Errorf("a network rule uses a destination that no longer exists")
			}
			for _, c := range d.CIDRs {
				block := obj{"cidr": c}
				if x := ExceptsWithin(c, d.Except); len(x) > 0 {
					block["except"] = x
				}
				out = append(out, obj{"ipBlock": block})
			}
		}
	}
	return out, nil
}

func renderPorts(ports []PolicyPort) []obj {
	out := []obj{}
	for _, p := range ports {
		x := obj{"protocol": p.Protocol, "port": p.Port}
		if p.EndPort > p.Port {
			x["endPort"] = p.EndPort
		}
		out = append(out, x)
	}
	return out
}

// renderRules writes one Kubernetes rule per group of peers that share the same ports,
// since Kubernetes applies a rule's ports to all of its peers.
func (e Environment) renderRules(rules []PolicyRule, peerKey string) ([]obj, error) {
	out := []obj{}
	for _, r := range rules {
		groups := map[string][]Peer{}
		order := []string{}
		for _, p := range r.Peers {
			raw, _ := json.Marshal(p.Ports)
			key := string(raw)
			if len(p.Ports) == 0 {
				key = ""
			}
			if _, ok := groups[key]; !ok {
				order = append(order, key)
			}
			groups[key] = append(groups[key], p)
		}
		for _, key := range order {
			peers, err := e.renderPeers(groups[key])
			if err != nil {
				return nil, err
			}
			if len(peers) == 0 {
				continue // An empty list would allow everyone
			}
			x := obj{peerKey: peers}
			if ports := groups[key][0].Ports; len(ports) > 0 {
				x["ports"] = renderPorts(ports)
			}
			out = append(out, x)
		}
	}
	return out, nil
}

// networkPolicies renders an app's ingress and egress rules.
func (b *builder) networkPolicies(e Environment, a App, labels, selector map[string]string) {
	n := a.Spec.Network
	if len(n.Ingress) > 0 {
		rules, err := e.renderRules(n.Ingress, "from")
		if err != nil {
			b.fail(err)
			return
		}
		b.add(obj{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(a.Name+"-ingress", e.Namespace, labels),
			"spec": obj{"podSelector": obj{"matchLabels": selector}, "policyTypes": []string{"Ingress"}, "ingress": rules},
		})
	}
	// Egress is always restricted to DNS and the rules.
	rules, err := e.renderRules(n.Egress, "to")
	if err != nil {
		b.fail(err)
		return
	}
	dns := obj{
		"to":    []obj{{"namespaceSelector": obj{}, "podSelector": obj{"matchLabels": obj{"k8s-app": "kube-dns"}}}},
		"ports": []obj{{"protocol": "UDP", "port": 53}, {"protocol": "TCP", "port": 53}},
	}
	b.add(obj{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(a.Name+"-egress", e.Namespace, labels),
		"spec": obj{"podSelector": obj{"matchLabels": selector}, "policyTypes": []string{"Egress"}, "egress": append([]obj{dns}, rules...)},
	})
	if a.Spec.Deploy.IsStateful() {
		// The instances of a stateful app usually form a cluster, so they reach each
		// other on any port.
		peers := []obj{{"podSelector": obj{"matchLabels": selector}}}
		b.add(obj{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(a.Name+"-peers", e.Namespace, labels),
			"spec": obj{
				"podSelector": obj{"matchLabels": selector}, "policyTypes": []string{"Ingress", "Egress"},
				"ingress": []obj{{"from": peers}}, "egress": []obj{{"to": peers}},
			},
		})
	}
}

// --- Links between apps ---

// Link is traffic from one app to another that the policies allow.
type Link struct {
	From string `json:"from"`
	To   string `json:"to"`
	// State is "open" when both sides allow it, "ingress-only" when the caller's egress
	// blocks it, and "egress-only" when the target's ingress doesn't allow it.
	State string `json:"state"`
	// Addresses are what the caller uses to reach the target: its Service name and the
	// ports the target's rules let in, such as api:8080.
	Addresses []string `json:"addresses,omitempty"`
	// Egress and Ingress are the ports each side allows: nil when it doesn't, empty for every port.
	Egress  []PolicyPort `json:"egress"`
	Ingress []PolicyPort `json:"ingress"`
}

// ServiceDomain is the DNS suffix of Services in other namespaces: app.namespace.svc.cluster.local.
const ServiceDomain = "svc.cluster.local"

// serviceAddresses lists host:port for the ports a rule allows, or for every port the
// app's Service exposes when the rule doesn't name ports.
func serviceAddresses(host string, s *AppSpec, ports []PolicyPort, all bool) []string {
	out := []string{}
	if all || len(ports) == 0 {
		if s == nil || !s.Networking() {
			return []string{host}
		}
		out = append(out, fmt.Sprintf("%s:%d", host, s.Port))
		for _, p := range s.Ports {
			out = appendUnique(out, fmt.Sprintf("%s:%d", host, p.Port))
		}
		return out
	}
	for _, p := range ports {
		if p.EndPort > p.Port {
			out = appendUnique(out, fmt.Sprintf("%s:%d-%d", host, p.Port, p.EndPort))
		} else {
			out = appendUnique(out, fmt.Sprintf("%s:%d", host, p.Port))
		}
	}
	return out
}

// Links works out which apps in an environment may reach which others, the way the
// cluster would enforce it. Ports aren't considered: any allowed port makes a link.
func Links(e Environment, apps []App) []Link {
	nsLabels := envLabels(e)
	nsLabels["kubernetes.io/metadata.name"] = e.Namespace
	out := []Link{}
	for _, from := range apps {
		for _, to := range apps {
			if from.Name == to.Name {
				continue
			}
			inPorts, inAll, in := allowedPorts(to.Spec.Network.Ingress, from, appLabels(e, from), nsLabels, e.ID)
			egPorts, egAll, eg := allowedPorts(from.Spec.Network.Egress, to, appLabels(e, to), nsLabels, e.ID)
			ports, all := inPorts, inAll
			if !in {
				ports, all = egPorts, egAll
			}
			addrs := serviceAddresses(to.Name, &to.Spec, ports, all)
			if !in && !eg {
				continue
			}
			l := Link{From: from.Name, To: to.Name, State: "open", Addresses: addrs, Egress: portsOf(egPorts, egAll, eg), Ingress: portsOf(inPorts, inAll, in)}
			if !eg {
				l.State = "ingress-only"
			} else if !in {
				l.State = "egress-only"
			}
			out = append(out, l)
		}
	}
	return out
}

// portsOf is how a link shows the ports one side allows.
func portsOf(ports []PolicyPort, all, ok bool) []PolicyPort {
	if !ok {
		return nil
	}
	if all {
		return []PolicyPort{}
	}
	return uniquePorts(ports)
}

func allows(rules []PolicyRule, peer App, podLabels, nsLabels map[string]string, envID string) bool {
	_, _, ok := allowedPorts(rules, peer, podLabels, nsLabels, envID)
	return ok
}

// allowedPorts tells whether the rules allow traffic with the peer, and on which ports:
// all is set when a matching rule names no ports.
func allowedPorts(rules []PolicyRule, peer App, podLabels, nsLabels map[string]string, envID string) (ports []PolicyPort, all, ok bool) {
	for _, r := range rules {
		for _, p := range r.Peers {
			match := false
			switch p.Kind {
			case PeerApp:
				match = p.App == peer.Name
			case PeerWorkload:
				match = p.Environment == envID && (p.App == AllApps || p.App == peer.Name)
			case PeerSelector:
				// No namespace selector means the app's own namespace, which every app shares.
				if p.NamespaceSelector != nil && !p.NamespaceSelector.matches(nsLabels) {
					continue
				}
				match = p.PodSelector == nil || p.PodSelector.matches(podLabels)
			}
			if !match {
				continue
			}
			ok = true
			if len(p.Ports) == 0 {
				all = true
			}
			ports = append(ports, p.Ports...)
		}
	}
	return ports, all, ok
}

func (s *LabelSelector) matches(labels map[string]string) bool {
	for k, v := range s.MatchLabels {
		if labels[k] != v {
			return false
		}
	}
	for _, e := range s.MatchExpressions {
		v, ok := labels[e.Key]
		in := false
		for _, x := range e.Values {
			if x == v {
				in = true
			}
		}
		switch e.Operator {
		case "In":
			if !ok || !in {
				return false
			}
		case "NotIn":
			if ok && in {
				return false
			}
		case "Exists":
			if !ok {
				return false
			}
		case "DoesNotExist":
			if ok {
				return false
			}
		}
	}
	return true
}

// ExceptsWithin keeps the exceptions strictly inside cidr, since Kubernetes rejects any other.
func ExceptsWithin(cidr string, except []string) []string {
	_, cn, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil
	}
	cb, _ := cn.Mask.Size()
	out := []string{}
	for _, x := range except {
		_, xn, err := net.ParseCIDR(x)
		if err != nil {
			continue
		}
		if xb, _ := xn.Mask.Size(); xb > cb && len(xn.IP) == len(cn.IP) && cn.Contains(xn.IP) {
			out = append(out, x)
		}
	}
	return out
}
