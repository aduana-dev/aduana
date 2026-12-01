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
	labelSlot    = "aduana.io/slot"
	// labelVolume is on a stateful app's claims: the volume they were made for.
	labelVolume = "aduana.io/volume"
	// labelRevision is on a blue/green workload's Deployment, not its pods, so changing it
	// restarts nothing. The agent reports it, which says what a status is about.
	labelRevision = "aduana.io/revision"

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
	ProjectID   string
	ProjectName string
	Name        string
	Namespace   string
	GatewayFrom string // Namespace the Gateway's proxy pods run in
	RegistryKey string // Sealed value holding the registry's pull credentials
	// PullSecrets are registry sources' pull secrets that apps in this Environment use.
	PullSecrets []PullSecret
	// Destinations maps the ID of each admin-kept network destination to its addresses.
	Destinations map[string]Destination
	// RestorableApps are IDs of apps deleted but still restorable, whose claims are kept.
	RestorableApps []string
}

// Secret is a secret reference. It carries a version, never a value.
type Secret struct {
	ID      string
	Name    string
	Version int32
}

// SealedKey names this exact version among the sealed values sent with a bundle.
func (s Secret) SealedKey() string { return s.ID + ":" + strconv.Itoa(int(s.Version)) }

// PullSecret is a registry source's pull secret, sealed as Key and named Name.
type PullSecret struct {
	Name string
	Key  string
}

// App is one app at its deployed revision.
type App struct {
	ID          string
	Name        string
	Spec        AppSpec
	Image       string // Pinned image if already resolved, otherwise the spec's image
	Secrets     []Secret
	CustomHosts []string // Verified custom domains
	Built       bool     // Its image comes from aduana builds, so it pulls with registry credentials
	PullSecrets []string // Pull secrets of the registry sources that cover its image
	RestartedAt string   // Set by a rolling restart. A new value replaces the pods
	// Stopped is an app someone shut down: every workload runs no instances, and nothing
	// scales it back up, until it is started again.
	Stopped bool

	// Workloads are the app's Deployments when it runs more than one revision, for a
	// blue/green rollout. Nil is one Deployment of Spec, Image and Secrets. Spec is then
	// the primary revision: its values back the app's own ConfigMap and Secret, and it
	// shapes everything shared, such as the Service, routes and autoscaler.
	Workloads []Workload
	// ServeSlot is the slot the Service sends traffic to. Empty reaches every workload.
	ServeSlot string
	// PreviewSlot is the slot the preview Service and routes reach. Empty is none.
	PreviewSlot string
}

// Blue/green slots.
const (
	SlotBlue  = "blue"
	SlotGreen = "green"
)

// OtherSlot is the slot that isn't s.
func OtherSlot(s string) string {
	if s == SlotBlue {
		return SlotGreen
	}
	return SlotBlue
}

// Workload is one Deployment of an app at one revision.
type Workload struct {
	// Slot is blue or green, or empty for the Deployment named after the app.
	Slot    string
	Spec    AppSpec
	Image   string
	Secrets []Secret
	// Replicas overrides the count, such as 0 for a slot that is kept but stopped. Nil
	// follows the spec, or the autoscaler for the workload that serves.
	Replicas *int32
	// Revision labels the Deployment, so status reports say which revision they're about.
	Revision int32
}

// variables is a copy of the app's variables, with its own system variables written as
// ${{ E_NAME }} turned into references to itself.
func (a App) variables() map[string]string {
	out := map[string]string{}
	for k, v := range a.Spec.Variables {
		out[k] = Qualify(v, a.Name)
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
	for _, ps := range e.PullSecrets {
		b.payload.SecretRefs = append(b.payload.SecretRefs, &agentv1.SecretRef{
			Namespace: e.Namespace, Name: ps.Name, Labels: labels, Type: "kubernetes.io/dockerconfigjson",
			Entries: map[string]string{".dockerconfigjson": ps.Key},
		})
	}
	refs := lookup{env: e, apps: map[string]App{}}
	for _, a := range apps {
		refs.apps[a.Name] = a
	}
	for _, a := range apps {
		b.app(e, a, refs)
	}
	b.payload.PruneClaims = true
	b.payload.KeepClaims = keepClaims(e, apps)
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

// workloadName is the Deployment, ConfigMap and Secret name of one workload.
func workloadName(app, slot string) string {
	if slot == "" {
		return app
	}
	return app + "-" + slot
}

// workloads are the app's Deployments. Without slots it is the one Deployment of Spec.
func (a App) workloads() []Workload {
	if a.Workloads != nil {
		return a.Workloads
	}
	return []Workload{{Spec: a.Spec, Image: a.Image, Secrets: a.Secrets}}
}

// as is the app at one workload's revision, for what is rendered per workload.
func (a App) as(w Workload) App {
	c := a
	c.Spec, c.Image, c.Secrets = w.Spec, w.Image, w.Secrets
	return c
}

// config renders a workload's ConfigMap and Secret under name, and returns how the
// container reads them.
func (b *builder) config(e Environment, a App, name string, labels map[string]string) []obj {
	envFrom := []obj{}
	vars := map[string]string{}
	for k, v := range a.variables() {
		if !HasRefs(v) {
			vars[k] = v
		}
	}
	if len(vars) > 0 {
		b.add(obj{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, e.Namespace, labels), "data": vars})
		envFrom = append(envFrom, obj{"configMapRef": obj{"name": name}})
	}
	if len(a.Secrets) > 0 {
		entries := map[string]string{}
		for _, sec := range a.Secrets {
			entries[sec.Name] = sec.SealedKey()
		}
		b.payload.SecretRefs = append(b.payload.SecretRefs, &agentv1.SecretRef{
			Namespace: e.Namespace, Name: name, Labels: labels, Entries: entries,
		})
		envFrom = append(envFrom, obj{"secretRef": obj{"name": name}})
	}
	return envFrom
}

func (b *builder) app(e Environment, a App, refs lookup) {
	labels := appLabels(e, a)
	s := a.Spec

	b.add(obj{
		"apiVersion": "v1", "kind": "ServiceAccount", "metadata": meta(a.Name, e.Namespace, labels),
		"automountServiceAccountToken": s.Security.AutomountServiceAccountToken,
	})

	// The app's own ConfigMap and Secret always hold the primary revision's values, since
	// other apps' references read them by the app's name.
	primaryEnv := b.config(e, a, a.Name, labels)

	appSelector := map[string]string{labelApp: a.Name}
	selector := appSelector // What the Service and the disruption budget reach
	if a.Workloads != nil && a.ServeSlot != "" {
		selector = map[string]string{labelApp: a.Name, labelSlot: a.ServeSlot}
	}
	for _, w := range a.workloads() {
		b.workload(e, a, w, refs, primaryEnv)
	}

	// The autoscaler follows the workload that serves. A stopped app has none, since it
	// would start instances again.
	if hpa := s.Instances.autoscaler(workloadKind(s), workloadName(a.Name, a.ServeSlot)); hpa != nil && !a.Stopped {
		b.add(obj{
			"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler", "metadata": meta(a.Name, e.Namespace, labels),
			"spec": hpa,
		})
	}
	if pdb := s.Instances.budget(selector); pdb != nil && !a.Stopped {
		b.add(obj{
			"apiVersion": "policy/v1", "kind": "PodDisruptionBudget", "metadata": meta(a.Name, e.Namespace, labels),
			"spec": pdb,
		})
	}

	if s.Networking() {
		b.add(obj{
			"apiVersion": "v1", "kind": "Service", "metadata": meta(a.Name, e.Namespace, labels),
			"spec": obj{"selector": selector, "ports": servicePorts(s)},
		})
	}
	if s.Deploy.IsStateful() {
		// Gives each instance its own DNS name, such as shop-0.shop-headless, whether or
		// not it is ready, so peers can find each other while they start.
		spec := obj{"clusterIP": "None", "publishNotReadyAddresses": true, "selector": appSelector}
		if s.Networking() {
			spec["ports"] = servicePorts(s)
		}
		b.add(obj{"apiVersion": "v1", "kind": "Service", "metadata": meta(headlessName(a.Name), e.Namespace, labels), "spec": spec})
	}
	preview, previewing := a.preview()
	if previewing {
		b.add(obj{
			"apiVersion": "v1", "kind": "Service", "metadata": meta(previewName(a.Name), e.Namespace, labels),
			"spec": obj{"selector": map[string]string{labelApp: a.Name, labelSlot: a.PreviewSlot}, "ports": servicePorts(preview.Spec)},
		})
	}

	b.networkPolicies(e, a, labels, appSelector)

	routes := append([]Route{}, s.Routes...)
	for _, h := range a.CustomHosts {
		routes = append(routes, Route{Host: h, Path: "/"}) // Verified custom domains serve the whole app
	}
	if !s.Networking() {
		routes = nil // Nothing to send them to
	}
	// The candidate is reached on its own revision's routes.
	var previewRoutes []Route
	mode := ""
	if previewing && preview.Spec.Deploy.IsBlueGreen() && preview.Spec.Deploy.BlueGreen.Preview.Mode != PreviewNone {
		mode = preview.Spec.Deploy.BlueGreen.Preview.Mode
		previewRoutes = append([]Route{}, preview.Spec.Routes...)
		if mode == PreviewHeader {
			for _, h := range a.CustomHosts {
				previewRoutes = append(previewRoutes, Route{Host: h, Path: "/"})
			}
		}
	}
	if len(routes) > 0 {
		// One HTTPRoute per host, since a route's rules apply to all of its hostnames.
		// Routes for the same host from other apps, in any namespace, attach to the same
		// listener, and the longest matching path wins.
		byHost, hosts := groupByHost(routes)
		var header obj
		previewByHost := map[string][]Route{}
		if mode == PreviewHeader {
			p := preview.Spec.Deploy.BlueGreen.Preview
			header = obj{"type": "Exact", "name": p.HeaderName, "value": p.HeaderValue}
			previewByHost, _ = groupByHost(previewRoutes)
		}
		for _, host := range hosts {
			rules := []obj{}
			// With a header preview, a request that carries the header reaches the
			// candidate: a header match ranks above a bare path match of the same length.
			for _, r := range previewByHost[host] {
				rules = append(rules, routeRule(r, previewName(a.Name), preview.Spec.servicePortFor(r), header))
			}
			for _, r := range byHost[host] {
				rules = append(rules, routeRule(r, a.Name, s.servicePortFor(r), nil))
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
	}
	if mode == PreviewSubdomain {
		// Each route's host with the suffix on its first label stays one name under the
		// base domain, so the wildcard listener and its certificate already cover it.
		suffix := preview.Spec.Deploy.BlueGreen.Preview.Suffix
		byHost, hosts := groupByHost(previewRoutes)
		for _, host := range hosts {
			rules := []obj{}
			for _, r := range byHost[host] {
				rules = append(rules, routeRule(r, previewName(a.Name), preview.Spec.servicePortFor(r), nil))
			}
			ph := PreviewHost(host, suffix)
			b.add(obj{
				"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute", "metadata": meta(previewName(a.Name)+"-"+listenerID(ph), e.Namespace, labels),
				"spec": obj{
					"parentRefs": []obj{{"name": gatewayName, "namespace": gatewayNamespace}},
					"hostnames":  []string{ph},
					"rules":      rules,
				},
			})
		}
	}
	if len(routes) > 0 || len(previewRoutes) > 0 {
		ports := s.publicPorts(routes)
		if previewing {
			ports = mergePorts(ports, preview.Spec.publicPorts(previewRoutes))
		}
		b.add(obj{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(a.Name+"-public", e.Namespace, labels),
			"spec": obj{
				"podSelector": obj{"matchLabels": appSelector}, "policyTypes": []string{"Ingress"},
				"ingress": []obj{{
					"from":  []obj{{"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": e.GatewayFrom}}}},
					"ports": ports,
				}},
			},
		})
	}
}

// workloadKind is the kind of object an app's instances run under.
func workloadKind(s AppSpec) string {
	if s.Deploy.IsStateful() {
		return "StatefulSet"
	}
	return "Deployment"
}

// headlessName is the headless Service of a stateful app, which names each instance.
func headlessName(app string) string { return app + "-headless" }

// workload renders one Deployment, or StatefulSet, of the app, and for a slot, its own ConfigMap and Secret.
func (b *builder) workload(e Environment, app App, w Workload, refs lookup, primaryEnv []obj) {
	a := app.as(w)
	s := a.Spec
	res := s.Resources
	labels := appLabels(e, a)
	selector := map[string]string{labelApp: a.Name}
	name := workloadName(a.Name, w.Slot)
	envFrom := primaryEnv
	if w.Slot != "" {
		labels[labelSlot] = w.Slot
		selector[labelSlot] = w.Slot
		envFrom = b.config(e, a, name, labels)
	}

	refEnv, refDigest, err := referenceEnv(a, refs, a.variables())
	if err != nil && b.err == nil {
		b.err = err
	}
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
	// System variables come first, so references can't be shadowed by them, and only
	// literal values: they never read another object.
	if env := append(systemEnv(e, a), refEnv...); len(env) > 0 {
		container["env"] = env
	}
	// Readiness only: a failing check takes an instance out of rotation without restarting it.
	if probe := s.Health.readinessProbe(); probe != nil {
		container["readinessProbe"] = probe
	}
	strategy := s.Deploy.strategy()
	if w.Slot != "" {
		strategy = DeploySpec{}.strategy()
	}
	deploymentLabels := labels
	if w.Revision > 0 {
		deploymentLabels = map[string]string{labelRevision: strconv.Itoa(int(w.Revision))}
		for k, v := range labels {
			deploymentLabels[k] = v
		}
	}
	workloadSpec := obj{
		"selector": obj{"matchLabels": selector},
		"template": obj{
			"metadata": obj{"labels": labels, "annotations": podAnnotations(a, refDigest)},
			"spec":     podSpec(a.Name, s.Security, container),
		},
	}
	b.addConfigFiles(e, name, labels, workloadSpec["template"].(obj)["spec"].(obj), s.ConfigFiles)
	if s.Deploy.IsStateful() {
		workloadSpec["serviceName"] = headlessName(a.Name)
		workloadSpec["podManagementPolicy"] = s.Deploy.podManagementPolicy()
		workloadSpec["updateStrategy"] = s.Deploy.updateStrategy()
		if v := s.Volume; v != nil {
			addVolume(workloadSpec, e, a, *v, s.Security)
		}
	} else {
		workloadSpec["strategy"] = strategy
	}
	deployment := obj{
		"apiVersion": "apps/v1", "kind": workloadKind(s), "metadata": meta(name, e.Namespace, deploymentLabels),
		"spec": workloadSpec,
	}
	var pullWith []obj
	if a.Built {
		pullWith = append(pullWith, obj{"name": pullSecret})
	}
	for _, name := range a.PullSecrets {
		pullWith = append(pullWith, obj{"name": name})
	}
	if len(pullWith) > 0 {
		deployment["spec"].(obj)["template"].(obj)["spec"].(obj)["imagePullSecrets"] = pullWith
	}
	switch {
	case app.Stopped:
		deployment["spec"].(obj)["replicas"] = 0
	case w.Replicas != nil:
		deployment["spec"].(obj)["replicas"] = *w.Replicas
	case !app.Spec.Instances.Autoscale || w.Slot != app.ServeSlot:
		// With automatic scaling, the autoscaler owns the replica count of the workload it follows.
		deployment["spec"].(obj)["replicas"] = s.Instances.Min
	}
	b.add(deployment)
	b.payload.Images = appendUnique(b.payload.Images, a.Image)
}

// preview is the workload the preview reaches, if the app has one with a preview mode.
func (a App) preview() (Workload, bool) {
	if a.Workloads == nil || a.PreviewSlot == "" {
		return Workload{}, false
	}
	for _, w := range a.Workloads {
		if w.Slot == a.PreviewSlot {
			if !w.Spec.Networking() || !w.Spec.Deploy.IsBlueGreen() || w.Spec.Deploy.BlueGreen.Preview.Mode == PreviewNone {
				return w, w.Spec.Networking() // The in-cluster preview Service still helps
			}
			return w, true
		}
	}
	return Workload{}, false
}

func previewName(app string) string { return app + "-preview" }

func groupByHost(routes []Route) (map[string][]Route, []string) {
	byHost := map[string][]Route{}
	hosts := []string{}
	for _, r := range routes {
		if _, ok := byHost[r.Host]; !ok {
			hosts = append(hosts, r.Host)
		}
		byHost[r.Host] = append(byHost[r.Host], r)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		list := byHost[h]
		sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	}
	return byHost, hosts
}

func routeRule(r Route, service string, port int32, header obj) obj {
	match := obj{"path": obj{"type": "PathPrefix", "value": r.Path}}
	if header != nil {
		match["headers"] = []obj{header}
	}
	rule := obj{
		"matches":     []obj{match},
		"backendRefs": []obj{{"name": service, "port": port}},
	}
	if r.StripPrefix {
		rule["filters"] = []obj{
			{"type": "URLRewrite", "urlRewrite": obj{"path": obj{"type": "ReplacePrefixMatch", "replacePrefixMatch": "/"}}},
			{"type": "RequestHeaderModifier", "requestHeaderModifier": obj{"set": []obj{{"name": "X-Forwarded-Prefix", "value": r.Path}}}},
		}
	}
	return rule
}

func mergePorts(a, b []obj) []obj {
	seen := map[string]bool{}
	out := []obj{}
	for _, p := range append(append([]obj{}, a...), b...) {
		k := fmt.Sprint(p)
		if !seen[k] {
			seen[k] = true
			out = append(out, p)
		}
	}
	return out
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

// keepClaims are the claims the agent must leave alone: each app's volume, and every claim
// of an app that can still be restored. A claim not listed belongs to a volume that was
// detached or an app deleted for good, and the agent deletes it.
func keepClaims(e Environment, apps []App) []string {
	out := []string{}
	for _, a := range apps {
		if v := a.Spec.Volume; v != nil {
			out = append(out, a.ID+"/"+v.Name)
		}
	}
	for _, id := range e.RestorableApps {
		out = append(out, id+"/*")
	}
	sort.Strings(out)
	return out
}

// addVolume gives a StatefulSet a claim template for the volume and mounts it. Claims are
// kept when the StatefulSet is scaled down or deleted (the default retention), so a
// restored app finds its data; the agent removes them once the app is gone for good.
func addVolume(workloadSpec obj, e Environment, a App, v Volume, sec SecuritySpec) {
	// Only labels that never change: Kubernetes doesn't allow editing a claim template.
	labels := map[string]string{labelManaged: "true", labelScope: e.ID, labelApp: a.Name, labelAppID: a.ID, labelVolume: v.Name}
	workloadSpec["volumeClaimTemplates"] = []obj{{
		"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": obj{"name": v.Name, "labels": labels},
		"spec": obj{
			"accessModes": []string{"ReadWriteOnce"},
			"resources":   obj{"requests": obj{"storage": v.Quantity()}},
		},
	}}
	pod := workloadSpec["template"].(obj)["spec"].(obj)
	container := pod["containers"].([]obj)[0]
	mounts, _ := container["volumeMounts"].([]obj)
	container["volumeMounts"] = append(mounts, obj{"name": v.Name, "mountPath": v.MountPath})
	// A new volume belongs to root. The filesystem group lets an app that runs as a normal
	// user write to it, and is only applied when the volume's root doesn't match already.
	fsGroup := int64(1000)
	if sec.FSGroup != nil {
		fsGroup = *sec.FSGroup
	} else if sec.RunAsGroup != nil {
		fsGroup = *sec.RunAsGroup
	}
	pod["securityContext"] = obj{"fsGroup": fsGroup, "fsGroupChangePolicy": "OnRootMismatch"}
}

// configHash changes whenever variables, secret versions or config files change, which
// rolls the Deployment. It covers secret versions, not values, so it reveals nothing.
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
	// subPath mounts never see ConfigMap updates, so a file's content is in the hash and
	// an edit rolls the app.
	for _, f := range a.Spec.ConfigFiles {
		sum := sha256.Sum256([]byte(f.Content))
		fmt.Fprintf(h, "\x00file:%s=%x", f.Path, sum)
	}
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

// ClusterBundle renders the shared Gateway, with one HTTPS listener per base domain, and
// the telemetry pod when the cluster is observed (telemetry is nil when it isn't).
func ClusterBundle(clusterID, gatewayClass, issuer string, domains, customHosts []string, telemetry *TelemetryTarget, revision int64) (*agentv1.BundlePayload, error) {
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
	if telemetry != nil && telemetry.Settings.Enabled {
		b.addTelemetry(*telemetry)
	}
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
