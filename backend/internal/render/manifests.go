package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	agentv1 "aduana/proto/agent/v1"
)

const (
	labelManaged = "aduana.io/managed"
	labelScope   = "aduana.io/scope"
	labelProject = "aduana.io/project"
	labelEnv     = "aduana.io/environment"
	labelApp     = "aduana.io/app"
	labelAppID   = "aduana.io/app-id"

	// ClusterScope is the bundle line for cluster-wide objects such as the Gateway.
	ClusterScope = "cluster"

	gatewayName      = "aduana"
	pullSecret       = "aduana-registry"
	gatewayNamespace = "aduana-gateway"
)

type obj = map[string]any

// Environment is what rendering needs to know about one Environment.
type Environment struct {
	ID          string
	Project     string // Project slug
	Name        string
	Namespace   string
	GatewayFrom string // Namespace the Gateway's proxy pods run in
	RegistryKey string // Sealed value holding the registry's pull credentials
	// Destinations maps the ID of each admin-kept network destination to its addresses.
	Destinations map[string]Destination
	// Workloads maps environment IDs that network rules name to where they live.
	Workloads map[string]WorkloadEnv
}

// WorkloadEnv is another environment a network rule can name.
type WorkloadEnv struct {
	Namespace string
	Label     string // Project / environment, for people
}

// Secret is a secret reference. It carries a version, never a value.
type Secret struct {
	ID      string
	Name    string
	Version int32
}

// SealedKey names this exact version among the sealed values sent with a bundle.
func (s Secret) SealedKey() string { return s.ID + ":" + strconv.Itoa(int(s.Version)) }

// App is one app at its deployed revision.
type App struct {
	ID          string
	Name        string
	Spec        AppSpec
	Image       string // Pinned image if already resolved, otherwise the spec's image
	Secrets     []Secret
	CustomHosts []string // Verified custom domains
	Built       bool     // Its image comes from aduana builds, so it pulls with registry credentials
	RestartedAt string   // Set by a rolling restart. A new value replaces the pods
}

// variables is a copy of the app's variables.
func (a App) variables() map[string]string {
	out := map[string]string{}
	for k, v := range a.Spec.Variables {
		out[k] = v
	}
	return out
}

func meta(name, namespace string, labels map[string]string) obj {
	m := obj{"name": name, "labels": labels}
	if namespace != "" {
		m["namespace"] = namespace
	}
	return m
}

func envLabels(e Environment) map[string]string {
	return map[string]string{labelManaged: "true", labelScope: e.ID, labelProject: e.Project, labelEnv: e.Name}
}

func appLabels(e Environment, a App) map[string]string {
	l := envLabels(e)
	l[labelApp] = a.Name
	l[labelAppID] = a.ID
	return l
}

// EnvironmentBundle renders every object of one Environment.
func EnvironmentBundle(e Environment, apps []App, clusterID string, revision int64) (*agentv1.BundlePayload, error) {
	b := &builder{payload: &agentv1.BundlePayload{Scope: e.ID, Revision: revision, ClusterId: clusterID}}
	labels := envLabels(e)

	nsLabels := envLabels(e)
	nsLabels["pod-security.kubernetes.io/enforce"] = "restricted"
	b.add(obj{"apiVersion": "v1", "kind": "Namespace", "metadata": meta(e.Namespace, "", nsLabels)})
	b.add(obj{
		"apiVersion": "v1", "kind": "ResourceQuota", "metadata": meta("aduana", e.Namespace, labels),
		"spec": obj{"hard": obj{"requests.cpu": "8", "requests.memory": "16Gi", "pods": "100"}},
	})
	b.add(obj{
		"apiVersion": "v1", "kind": "LimitRange", "metadata": meta("aduana", e.Namespace, labels),
		"spec": obj{"limits": []obj{{
			"type":           "Container",
			"default":        obj{"memory": "256Mi"},
			"defaultRequest": obj{"cpu": "100m", "memory": "256Mi"},
		}}},
	})
	// Inbound traffic is denied by default, so a Connection or Public URL is what opens a path.
	b.add(obj{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta("default-deny-ingress", e.Namespace, labels),
		"spec": obj{"podSelector": obj{}, "policyTypes": []string{"Ingress"}},
	})

	for _, a := range apps {
		if a.Built {
			b.payload.SecretRefs = append(b.payload.SecretRefs, &agentv1.SecretRef{
				Namespace: e.Namespace, Name: pullSecret, Labels: labels, Type: "kubernetes.io/dockerconfigjson",
				Entries: map[string]string{".dockerconfigjson": e.RegistryKey},
			})
			break
		}
	}
	refs := lookup{}
	for _, a := range apps {
		refs[a.Name] = a
	}
	for _, a := range apps {
		b.app(e, a, refs)
	}
	sort.Strings(b.payload.Images)
	return b.payload, b.err
}

type builder struct {
	payload *agentv1.BundlePayload
	err     error
}

func (b *builder) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}

func (b *builder) add(o obj) {
	raw, err := json.Marshal(o)
	if err != nil {
		b.err = err
		return
	}
	b.payload.Manifests = append(b.payload.Manifests, raw)
}

func (b *builder) app(e Environment, a App, refs lookup) {
	labels := appLabels(e, a)
	s := a.Spec
	res := s.Resources

	b.add(obj{
		"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(a.Name, e.Namespace, labels),
		"automountServiceAccountToken": s.Security.AutomountServiceAccountToken,
	})

	envFrom := []obj{}
	all := a.variables()
	refEnv, refDigest, err := referenceEnv(a, refs, all)
	if err != nil && b.err == nil {
		b.err = err
	}
	vars := map[string]string{}
	for k, v := range all {
		if !HasRefs(v) {
			vars[k] = v
		}
	}
	if len(vars) > 0 {
		b.add(obj{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(a.Name, e.Namespace, labels), "data": vars})
		envFrom = append(envFrom, obj{"configMapRef": obj{"name": a.Name}})
	}
	if len(a.Secrets) > 0 {
		entries := map[string]string{}
		for _, sec := range a.Secrets {
			entries[sec.Name] = sec.SealedKey()
		}
		b.payload.SecretRefs = append(b.payload.SecretRefs, &agentv1.SecretRef{
			Namespace: e.Namespace, Name: a.Name, Labels: labels, Entries: entries,
		})
		envFrom = append(envFrom, obj{"secretRef": obj{"name": a.Name}})
	}

	selector := map[string]string{labelApp: a.Name}
	container := obj{
		"name": "app", "image": a.Image, "ports": containerPorts(s),
		"envFrom": envFrom,
		"resources": obj{
			"requests": obj{"cpu": res.CPU, "memory": res.Memory},
			"limits":   obj{"memory": res.Memory},
		},
		"securityContext": containerSecurity(s.Security),
	}
	if len(s.Command) > 0 {
		container["command"] = s.Command
	}
	if len(refEnv) > 0 {
		container["env"] = refEnv
	}
	// Readiness only: a failing check takes an instance out of rotation without restarting it.
	if probe := s.Health.readinessProbe(); probe != nil {
		container["readinessProbe"] = probe
	}
	deployment := obj{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(a.Name, e.Namespace, labels),
		"spec": obj{
			"selector": obj{"matchLabels": selector},
			"template": obj{
				"metadata": obj{"labels": labels, "annotations": podAnnotations(a, refDigest)},
				"spec":     podSpec(a.Name, s.Security, container),
			},
		},
	}
	if a.Built {
		deployment["spec"].(obj)["template"].(obj)["spec"].(obj)["imagePullSecrets"] = []obj{{"name": pullSecret}}
	}
	// With automatic scaling, the autoscaler owns the replica count.
	if s.Instances.Min == s.Instances.Max {
		deployment["spec"].(obj)["replicas"] = s.Instances.Min
	}
	b.add(deployment)
	b.payload.Images = appendUnique(b.payload.Images, a.Image)

	if s.Instances.Min != s.Instances.Max {
		b.add(obj{
			"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler", "metadata": meta(a.Name, e.Namespace, labels),
			"spec": obj{
				"scaleTargetRef": obj{"apiVersion": "apps/v1", "kind": "Deployment", "name": a.Name},
				"minReplicas":    s.Instances.Min, "maxReplicas": s.Instances.Max,
				"metrics": []obj{{"type": "Resource", "resource": obj{
					"name": "cpu", "target": obj{"type": "Utilization", "averageUtilization": 75},
				}}},
			},
		})
	}

	if s.Networking() {
		b.add(obj{
			"apiVersion": "v1", "kind": "Service", "metadata": meta(a.Name, e.Namespace, labels),
			"spec": obj{"selector": selector, "ports": servicePorts(s)},
		})
	}

	b.networkPolicies(e, a, labels, selector)

	routes := append([]Route{}, s.Routes...)
	for _, h := range a.CustomHosts {
		routes = append(routes, Route{Host: h, Path: "/"}) // Verified custom domains serve the whole app
	}
	if !s.Networking() {
		routes = nil // Nothing to send them to
	}
	if len(routes) > 0 {
		// One HTTPRoute per host, since a route's rules apply to all of its hostnames.
		// Routes for the same host from other apps, in any namespace, attach to the same
		// listener, and the longest matching path wins.
		byHost := map[string][]Route{}
		hosts := []string{}
		for _, r := range routes {
			if _, ok := byHost[r.Host]; !ok {
				hosts = append(hosts, r.Host)
			}
			byHost[r.Host] = append(byHost[r.Host], r)
		}
		sort.Strings(hosts)
		for _, host := range hosts {
			list := byHost[host]
			sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
			rules := []obj{}
			for _, r := range list {
				rule := obj{
					"matches":     []obj{{"path": obj{"type": "PathPrefix", "value": r.Path}}},
					"backendRefs": []obj{{"name": a.Name, "port": s.servicePortFor(r)}},
				}
				if r.StripPrefix {
					rule["filters"] = []obj{
						{"type": "URLRewrite", "urlRewrite": obj{"path": obj{"type": "ReplacePrefixMatch", "replacePrefixMatch": "/"}}},
						{"type": "RequestHeaderModifier", "requestHeaderModifier": obj{"set": []obj{{"name": "X-Forwarded-Prefix", "value": r.Path}}}},
					}
				}
				rules = append(rules, rule)
			}
			b.add(obj{
				"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute", "metadata": meta(a.Name+"-"+listenerID(host), e.Namespace, labels),
				"spec": obj{
					"parentRefs": []obj{{"name": gatewayName, "namespace": gatewayNamespace}},
					"hostnames":  []string{host},
					"rules":      rules,
				},
			})
		}
		b.add(obj{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(a.Name+"-public", e.Namespace, labels),
			"spec": obj{
				"podSelector": obj{"matchLabels": selector}, "policyTypes": []string{"Ingress"},
				"ingress": []obj{{
					"from":  []obj{{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": e.GatewayFrom}}}},
					"ports": s.publicPorts(routes),
				}},
			},
		})
	}
}

func containerPorts(s AppSpec) []obj {
	if !s.Networking() {
		return []obj{}
	}
	out := []obj{{"name": "http", "containerPort": s.Port}}
	for _, p := range s.Ports {
		out = append(out, obj{"name": p.Name, "containerPort": p.Port, "protocol": p.Protocol})
	}
	return out
}

// servicePorts gives every port the same number on the Service as on the container, so
// the number in a rule, a URL, and the app's settings is always the one that's used.
func servicePorts(s AppSpec) []obj {
	out := []obj{{"name": "http", "port": s.Port, "targetPort": "http"}}
	for _, p := range s.Ports {
		out = append(out, obj{"name": p.Name, "port": p.Port, "targetPort": p.Name, "protocol": p.Protocol})
	}
	return out
}

func podAnnotations(a App, refDigest string) map[string]string {
	out := map[string]string{"aduana.io/config-hash": configHash(a, refDigest)}
	if a.RestartedAt != "" {
		// The same annotation kubectl rollout restart sets.
		out["kubectl.kubernetes.io/restartedAt"] = a.RestartedAt
	}
	return out
}

func containerSecurity(sec SecuritySpec) obj {
	caps := obj{"drop": []string{"ALL"}}
	if len(sec.AddCapabilities) > 0 {
		caps["add"] = sec.AddCapabilities
	}
	seccomp := sec.SeccompProfile
	if seccomp == "" {
		seccomp = SeccompRuntimeDefault
	}
	out := obj{
		"allowPrivilegeEscalation": sec.AllowPrivilegeEscalation, "runAsNonRoot": !sec.RunAsRoot,
		"capabilities": caps, "seccompProfile": obj{"type": seccomp},
	}
	if sec.Privileged {
		out["privileged"] = true
	}
	if sec.ReadOnlyRootFilesystem {
		out["readOnlyRootFilesystem"] = true
	}
	if sec.RunAsUser != nil {
		out["runAsUser"] = *sec.RunAsUser
	}
	if sec.RunAsGroup != nil {
		out["runAsGroup"] = *sec.RunAsGroup
	}
	return out
}

func podSpec(name string, sec SecuritySpec, container obj) obj {
	spec := obj{"serviceAccountName": name, "containers": []obj{container}}
	if sec.AutomountServiceAccountToken {
		spec["automountServiceAccountToken"] = true
	}
	if sec.FSGroup != nil {
		spec["securityContext"] = obj{"fsGroup": *sec.FSGroup}
	}
	// A read-only root filesystem still needs somewhere to write temporary files.
	if sec.ReadOnlyRootFilesystem {
		container["volumeMounts"] = []obj{{"name": "tmp", "mountPath": "/tmp"}}
		spec["volumes"] = []obj{{"name": "tmp", "emptyDir": obj{}}}
	}
	return spec
}

// configHash changes whenever variables or secret versions change, which rolls the
// Deployment. It covers versions, not values, so it reveals nothing.
func configHash(a App, refDigest string) string {
	vars := a.variables()
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\x00", k, vars[k])
	}
	secrets := append([]Secret(nil), a.Secrets...)
	sort.Slice(secrets, func(i, j int) bool { return secrets[i].Name < secrets[j].Name })
	for _, s := range secrets {
		fmt.Fprintf(h, "%s@%s\x00", s.Name, strconv.Itoa(int(s.Version)))
	}
	h.Write([]byte(refDigest))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// EmptyBundle holds no objects, so applying it prunes everything in a scope.
func EmptyBundle(scope, clusterID string, revision int64) (*agentv1.BundlePayload, error) {
	return &agentv1.BundlePayload{Scope: scope, Revision: revision, ClusterId: clusterID}, nil
}

// ClusterBundle renders the shared Gateway, with one HTTPS listener per base domain.
func ClusterBundle(clusterID, gatewayClass, issuer string, domains, customHosts []string, revision int64) (*agentv1.BundlePayload, error) {
	b := &builder{payload: &agentv1.BundlePayload{Scope: ClusterScope, Revision: revision, ClusterId: clusterID}}
	labels := map[string]string{labelManaged: "true", labelScope: ClusterScope}
	b.add(obj{"apiVersion": "v1", "kind": "Namespace", "metadata": meta(gatewayNamespace, "", labels)})

	listeners := []obj{}
	listener := func(prefix, host, id string) {
		listeners = append(listeners, obj{
			"name": prefix + id, "hostname": host, "port": 443, "protocol": "HTTPS",
			"tls":           obj{"mode": "Terminate", "certificateRefs": []obj{{"name": "tls-" + id}}},
			"allowedRoutes": obj{"namespaces": obj{"from": "Selector", "selector": obj{"matchLabels": obj{labelManaged: "true"}}}},
		})
	}
	for _, d := range domains {
		listener("d-", "*."+d, listenerID(d))
	}
	for _, h := range customHosts {
		listener("c-", h, listenerID(h))
	}
	m := meta(gatewayName, gatewayNamespace, labels)
	m["annotations"] = map[string]string{"cert-manager.io/cluster-issuer": issuer}
	b.add(obj{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "Gateway", "metadata": m,
		"spec": obj{"gatewayClassName": gatewayClass, "listeners": listeners},
	})
	return b.payload, b.err
}

// listenerID stays the same for a domain, so that adding one never renames the others.
func listenerID(domain string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(domain)))
	return hex.EncodeToString(sum[:])[:10]
}

// LabelApp is the label every app's pods carry, with the app's name.
const LabelApp = labelApp

// Destination is an admin-kept network destination's addresses. Except lists blocks
// inside the CIDRs that stay closed.
type Destination struct {
	CIDRs  []string
	Except []string
}
