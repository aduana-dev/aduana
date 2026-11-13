package render

import (
	"encoding/json"
	"sort"
	"strings"
)

// ObservedPolicy is a NetworkPolicy an agent saw in the cluster, in any namespace.
type ObservedPolicy struct {
	Namespace       string
	Name            string
	NamespaceLabels map[string]string
	Spec            observedSpec
}

// ParseObservedSpec reads a networking.k8s.io/v1 NetworkPolicySpec.
func ParseObservedSpec(raw []byte) (observedSpec, error) {
	var s observedSpec
	err := json.Unmarshal(raw, &s)
	return s, err
}

// The parts of a NetworkPolicySpec that matter here. LabelSelector has the same JSON shape
// as Kubernetes' own.
type observedSpec struct {
	PodSelector LabelSelector  `json:"podSelector"`
	Ingress     []observedRule `json:"ingress"`
	Egress      []observedRule `json:"egress"`
}

type observedRule struct {
	From []observedPeer `json:"from"`
	To   []observedPeer `json:"to"`
}

type observedPeer struct {
	PodSelector       *LabelSelector `json:"podSelector"`
	NamespaceSelector *LabelSelector `json:"namespaceSelector"`
}

// ExternalNode is something outside the environment that its apps talk to, or that talks
// to them: another namespace, a named destination, an IP block, or a selector that matches
// namespaces aduana hasn't seen.
type ExternalNode struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"` // namespace, destination, cidr, selector
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	// Environment is set when the namespace belongs to an aduana environment.
	Environment string `json:"environment,omitempty"`
}

// ExternalLink is traffic between an app and an external node.
type ExternalLink struct {
	Node      string `json:"node"`
	App       string `json:"app"`       // App name
	Direction string `json:"direction"` // in: node to app; out: app to node
	// Ours is set when the app's own rules allow the traffic; Theirs lists the policies in
	// the other namespace that allow it.
	Ours   bool     `json:"ours"`
	Theirs []string `json:"theirs,omitempty"`
	// State is open when the traffic gets through, as far as aduana can see, and blocked
	// when the other side allows it but this app's rules don't.
	State string `json:"state"`
	// Addresses are the full names to call: the app's own Service from another namespace
	// for inbound traffic, or what it calls for outbound, such as api.billing-prod.svc.cluster.local:8080.
	Addresses []string `json:"addresses,omitempty"`

	ports    []PolicyPort // Ports our own ingress rules allow; allPorts when one names none
	allPorts bool
}

// ExternalLinks works out an environment's traffic with the world outside it, from its
// apps' rules and from policies other namespaces declare.
func ExternalLinks(e Environment, apps []App, observed []ObservedPolicy, destNames map[string]string) ([]ExternalNode, []ExternalLink) {
	ownNS := envLabels(e)
	ownNS["kubernetes.io/metadata.name"] = e.Namespace
	known := map[string]map[string]string{} // Other namespaces and their labels
	for _, p := range observed {
		if p.Namespace != e.Namespace {
			labels := map[string]string{"kubernetes.io/metadata.name": p.Namespace}
			for k, v := range p.NamespaceLabels {
				labels[k] = v
			}
			known[p.Namespace] = labels
		}
	}
	nodes := map[string]ExternalNode{}
	type key struct{ node, app, dir string }
	links := map[key]*ExternalLink{}
	get := func(node, app, dir string) *ExternalLink {
		k := key{node, app, dir}
		if l, ok := links[k]; ok {
			return l
		}
		l := &ExternalLink{Node: node, App: app, Direction: dir}
		links[k] = l
		return l
	}
	labelOf, envOf := map[string]string{}, map[string]string{} // Namespaces of aduana environments
	for id, w := range e.Workloads {
		labelOf[w.Namespace], envOf[w.Namespace] = w.Label, id
	}
	namespaceNode := func(ns string) string {
		id := "ns:" + ns
		n := ExternalNode{ID: id, Kind: "namespace", Label: ns}
		if l := labelOf[ns]; l != "" {
			n.Label, n.Detail, n.Environment = l, ns, envOf[ns]
		}
		nodes[id] = n
		return id
	}

	// Peers in the apps' own rules that point outside the environment.
	peerNodes := func(p Peer) []string {
		switch p.Kind {
		case PeerWorkload:
			if p.Environment == e.ID {
				return nil // App-to-app links cover this environment
			}
			if w, ok := e.Workloads[p.Environment]; ok {
				return []string{namespaceNode(w.Namespace)}
			}
			return nil
		case PeerDestination:
			id := "dest:" + p.Destination
			name := destNames[p.Destination]
			if name == "" {
				name = "missing destination"
			}
			nodes[id] = ExternalNode{ID: id, Kind: "destination", Label: name}
			return []string{id}
		case PeerCIDR:
			id := "cidr:" + p.CIDR
			n := ExternalNode{ID: id, Kind: "cidr", Label: p.CIDR}
			if len(p.Except) > 0 {
				n.Detail = "except " + strings.Join(p.Except, ", ")
			}
			nodes[id] = n
			return []string{id}
		case PeerSelector:
			if p.NamespaceSelector == nil {
				return nil // This environment's own namespace: app-to-app links cover it
			}
			out := []string{}
			candidates := known
			if selectorText(p.NamespaceSelector) == "" {
				candidates = nil // Every namespace: one node, rather than one per namespace
			}
			for ns, labels := range candidates {
				if p.NamespaceSelector.matches(labels) {
					out = append(out, namespaceNode(ns))
				}
			}
			sort.Strings(out)
			if len(out) == 0 {
				text := selectorText(p.NamespaceSelector)
				label := "namespaces " + text
				if text == "" {
					label = "all namespaces"
				}
				id := "sel:" + label
				n := ExternalNode{ID: id, Kind: "selector", Label: label}
				if p.PodSelector != nil {
					if text := selectorText(p.PodSelector); text != "" {
						n.Detail = "pods " + text
					} else {
						n.Detail = "all pods"
					}
				}
				nodes[id] = n
				out = append(out, id)
			}
			return out
		}
		return nil
	}
	for _, a := range apps {
		for _, r := range a.Spec.Network.Ingress {
			for _, p := range r.Peers {
				for _, n := range peerNodes(p) {
					l := get(n, a.Name, "in")
					l.Ours = true
					l.ports = append(l.ports, p.Ports...)
					l.allPorts = l.allPorts || len(p.Ports) == 0
				}
			}
		}
		for _, r := range a.Spec.Network.Egress {
			for _, p := range r.Peers {
				for _, n := range peerNodes(p) {
					l := get(n, a.Name, "out")
					l.Ours = true
					for _, addr := range outAddresses(n, p, nodes[n]) {
						l.Addresses = appendUnique(l.Addresses, addr)
					}
				}
			}
		}
	}

	// Policies in other namespaces that name this one.
	for _, pol := range observed {
		if pol.Namespace == e.Namespace {
			continue
		}
		mention := func(peers []observedPeer, dir string) {
			for _, p := range peers {
				// Only peers that pick namespaces by label count. One that allows every
				// namespace is a permission for anyone, not traffic configured with us.
				if p.NamespaceSelector == nil || selectorText(p.NamespaceSelector) == "" || !p.NamespaceSelector.matches(ownNS) {
					continue
				}
				for _, a := range apps {
					if p.PodSelector != nil && !p.PodSelector.matches(appLabels(e, a)) {
						continue
					}
					l := get(namespaceNode(pol.Namespace), a.Name, dir)
					l.Theirs = appendUnique(l.Theirs, pol.Namespace+"/"+pol.Name)
				}
			}
		}
		for _, r := range pol.Spec.Egress {
			mention(r.To, "in") // They may send to our apps
		}
		for _, r := range pol.Spec.Ingress {
			mention(r.From, "out") // They accept traffic from our apps
		}
	}

	byName := map[string]App{}
	for _, a := range apps {
		byName[a.Name] = a
	}
	// A namespace another policy names may already be allowed by one of the app's broader
	// rules, such as one for every namespace.
	allowsNamespace := func(rules []PolicyRule, labels map[string]string) bool {
		for _, r := range rules {
			for _, p := range r.Peers {
				if p.Kind == PeerSelector && p.NamespaceSelector != nil && p.NamespaceSelector.matches(labels) {
					return true
				}
				if w, ok := e.Workloads[p.Environment]; ok && p.Kind == PeerWorkload && w.Namespace == labels["kubernetes.io/metadata.name"] {
					return true
				}
			}
		}
		return false
	}
	for _, l := range links {
		ns, ok := strings.CutPrefix(l.Node, "ns:")
		labels := known[ns]
		if l.Ours || !ok || labels == nil {
			continue
		}
		a := byName[l.App]
		if l.Direction == "in" {
			l.Ours = allowsNamespace(a.Spec.Network.Ingress, labels)
		} else {
			l.Ours = allowsNamespace(a.Spec.Network.Egress, labels)
		}
	}
	specs := map[string]*AppSpec{}
	for i := range apps {
		specs[apps[i].Name] = &apps[i].Spec
	}
	for _, l := range links {
		switch {
		case l.Direction == "in":
			// From another namespace, the app's Service needs its full name.
			host := l.App + "." + e.Namespace + "." + ServiceDomain
			l.Addresses = serviceAddresses(host, specs[l.App], l.ports, l.allPorts || !l.Ours)
		case len(l.Addresses) == 0 && strings.HasPrefix(l.Node, "ns:"):
			// Only their policy names us: any app in their namespace.
			l.Addresses = []string{"*." + strings.TrimPrefix(l.Node, "ns:") + "." + ServiceDomain}
		}
	}
	outLinks := make([]ExternalLink, 0, len(links))
	used := map[string]bool{}
	for _, l := range links {
		if l.Ours {
			l.State = "open"
		} else {
			// A policy on the other side expects this traffic and the app's rules block it.
			l.State = "blocked"
		}
		used[l.Node] = true
		sort.Strings(l.Theirs)
		outLinks = append(outLinks, *l)
	}
	sort.Slice(outLinks, func(i, j int) bool {
		a, b := outLinks[i], outLinks[j]
		if a.Node != b.Node {
			return a.Node < b.Node
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.Direction < b.Direction
	})
	outNodes := make([]ExternalNode, 0, len(nodes))
	for _, n := range nodes {
		if used[n.ID] {
			outNodes = append(outNodes, n)
		}
	}
	sort.Slice(outNodes, func(i, j int) bool { return outNodes[i].ID < outNodes[j].ID })
	return outNodes, outLinks
}

// selectorText writes a selector the way kubectl -l reads it.
func selectorText(s *LabelSelector) string {
	if s == nil {
		return ""
	}
	parts := []string{}
	keys := make([]string, 0, len(s.MatchLabels))
	for k := range s.MatchLabels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, k+"="+s.MatchLabels[k])
	}
	for _, e := range s.MatchExpressions {
		switch e.Operator {
		case "Exists":
			parts = append(parts, e.Key)
		case "DoesNotExist":
			parts = append(parts, "!"+e.Key)
		case "In":
			parts = append(parts, e.Key+" in ("+strings.Join(e.Values, ",")+")")
		case "NotIn":
			parts = append(parts, e.Key+" notin ("+strings.Join(e.Values, ",")+")")
		}
	}
	return strings.Join(parts, ", ")
}

// outAddresses is what an app calls to reach a peer of its egress rules on an external node.
func outAddresses(node string, p Peer, n ExternalNode) []string {
	switch {
	case strings.HasPrefix(node, "ns:"):
		app := "*"
		if p.Kind == PeerWorkload && p.App != AllApps && p.App != "" {
			app = p.App
		}
		return serviceAddresses(app+"."+strings.TrimPrefix(node, "ns:")+"."+ServiceDomain, nil, p.Ports, false)
	case n.Kind == "destination" && len(p.Ports) > 0:
		return serviceAddresses(n.Label, nil, p.Ports, false)
	}
	return nil
}
