// Package apply turns a verified bundle into cluster state. Its rules hold whatever a
// bundle says: only known kinds, and only inside namespaces aduana owns.
package apply

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"aduana/agent/internal/bundle"
	agentv1 "aduana/proto/agent/v1"
)

const (
	labelManaged = "aduana.io/managed"
	labelScope   = "aduana.io/scope"
	// The cluster's own bundle, as opposed to an environment's, and the one namespace in
	// which it may run a DaemonSet.
	clusterScope       = "cluster"
	telemetryNamespace = "aduana-telemetry"
)

// Kind is one resource type aduana may touch.
type Kind struct {
	GVK        schema.GroupVersionKind
	Resource   string
	Namespaced bool
}

func gvk(group, version, kind string) schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: group, Version: version, Kind: kind}
}

// Kinds matches the agent's ClusterRole. Pruning walks it in order, so a Namespace goes last.
var Kinds = []Kind{
	{gvk("gateway.networking.k8s.io", "v1", "HTTPRoute"), "httproutes", true},
	{gvk("gateway.networking.k8s.io", "v1", "Gateway"), "gateways", true},
	{gvk("networking.k8s.io", "v1", "NetworkPolicy"), "networkpolicies", true},
	{gvk("autoscaling", "v2", "HorizontalPodAutoscaler"), "horizontalpodautoscalers", true},
	{gvk("policy", "v1", "PodDisruptionBudget"), "poddisruptionbudgets", true},
	{gvk("apps", "v1", "Deployment"), "deployments", true},
	{gvk("apps", "v1", "StatefulSet"), "statefulsets", true},
	{gvk("apps", "v1", "DaemonSet"), "daemonsets", true},
	{gvk("", "v1", "Service"), "services", true},
	{gvk("", "v1", "Secret"), "secrets", true},
	{gvk("", "v1", "ConfigMap"), "configmaps", true},
	{gvk("", "v1", "ServiceAccount"), "serviceaccounts", true},
	{gvk("", "v1", "LimitRange"), "limitranges", true},
	{gvk("", "v1", "ResourceQuota"), "resourcequotas", true},
	{gvk("", "v1", "Namespace"), "namespaces", false},
}

// Gateway is the Gateway API's Gateway, which the agent also reads for its status.
var Gateway, _ = kindOf(gvk("gateway.networking.k8s.io", "v1", "Gateway"))

func kindOf(v schema.GroupVersionKind) (Kind, bool) {
	for _, k := range Kinds {
		if k.GVK == v {
			return k, true
		}
	}
	return Kind{}, false
}

// Cluster is what applying needs from Kubernetes.
type Cluster interface {
	Get(ctx context.Context, k Kind, namespace, name string) (*unstructured.Unstructured, error) // nil if absent
	Apply(ctx context.Context, k Kind, obj *unstructured.Unstructured) error
	List(ctx context.Context, k Kind, labelSelector string) ([]unstructured.Unstructured, error)
	Delete(ctx context.Context, k Kind, namespace, name string) error
	// DeleteAndWait deletes an object and returns once it is gone. With keepOwned, what it
	// owns is left running; otherwise that goes first.
	DeleteAndWait(ctx context.Context, k Kind, namespace, name string, keepOwned bool) error
	MergePatch(ctx context.Context, k Kind, namespace, name string, patch []byte) error
}

// ImageResolver pins an image reference to a digest.
type ImageResolver func(ctx context.Context, image string) (string, error)

type planned struct {
	kind Kind
	obj  *unstructured.Unstructured
}

func problem(obj *unstructured.Unstructured, err error) *agentv1.ResourceError {
	return &agentv1.ResourceError{Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName(), Message: err.Error()}
}

// Run applies a verified bundle and removes what left it. Nothing is written unless
// every object passes the rules.
func Run(ctx context.Context, c Cluster, v *bundle.Verified, resolve ImageResolver) *agentv1.ApplyResult {
	p := v.Payload
	res := &agentv1.ApplyResult{Scope: p.Scope, Revision: p.Revision, ResolvedImages: map[string]string{}}

	objects, err := plan(p, v.Secrets)
	if err != nil {
		res.Errors = append(res.Errors, &agentv1.ResourceError{Kind: "Bundle", Name: p.Scope, Message: err.Error()})
		return res
	}
	for _, o := range objects {
		if err := checkRules(ctx, c, p.Scope, objects, o); err != nil {
			res.Errors = append(res.Errors, problem(o.obj, err))
		}
	}
	if len(res.Errors) > 0 {
		return res
	}

	for _, image := range p.Images {
		// An image that can't be resolved stays as it is. The cluster then reports the
		// pull failure for that one app, rather than a deploy failing for every app.
		if pinned, err := resolve(ctx, image); err == nil {
			res.ResolvedImages[image] = pinned
		}
	}
	for _, o := range objects {
		if err := pinImages(o.obj, res.ResolvedImages); err != nil {
			res.Errors = append(res.Errors, problem(o.obj, err))
		}
	}

	if errs := replaceStatefulSets(ctx, c, p.Scope, objects); len(errs) > 0 {
		res.Errors = append(res.Errors, errs...)
		return res
	}
	for _, o := range objects {
		if err := c.Apply(ctx, o.kind, o.obj); err != nil {
			res.Errors = append(res.Errors, problem(o.obj, err))
		}
	}
	if len(res.Errors) > 0 {
		return res // Prune only after a full apply, so a failure removes nothing.
	}
	prune(ctx, c, p.Scope, objects, res)
	pruneClaims(ctx, c, p, res)
	res.Ok = len(res.Errors) == 0
	return res
}

// plan decodes the bundle into the order it must be applied: Namespaces, then Secrets,
// then everything else in bundle order.
func plan(p *agentv1.BundlePayload, secrets map[string][]byte) ([]planned, error) {
	var namespaces, rest []planned
	for _, raw := range p.Manifests {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("decoding manifest: %w", err)
		}
		obj := &unstructured.Unstructured{Object: m}
		k, ok := kindOf(obj.GroupVersionKind())
		if !ok {
			return nil, fmt.Errorf("refusing kind %s, which aduana does not manage", obj.GroupVersionKind())
		}
		if k.Resource == "secrets" {
			return nil, errors.New("refusing a Secret in a manifest; secrets only arrive sealed")
		}
		// A DaemonSet runs on every node, so only the platform's telemetry pod may be one:
		// in the cluster's own bundle and its own namespace, never in an environment's.
		if k.Resource == "daemonsets" && (p.Scope != clusterScope || obj.GetNamespace() != telemetryNamespace) {
			return nil, fmt.Errorf("refusing DaemonSet %s/%s: only the %s namespace of the cluster bundle may hold one", obj.GetNamespace(), obj.GetName(), telemetryNamespace)
		}
		labels := obj.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[labelManaged], labels[labelScope] = "true", p.Scope
		obj.SetLabels(labels)
		if k.Namespaced {
			rest = append(rest, planned{k, obj})
		} else {
			namespaces = append(namespaces, planned{k, obj})
		}
	}
	out := namespaces
	secretKind, _ := kindOf(gvk("", "v1", "Secret"))
	for _, ref := range p.SecretRefs {
		out = append(out, planned{secretKind, secretObject(ref, p.Scope, secrets)})
	}
	return append(out, rest...), nil
}

func secretObject(ref *agentv1.SecretRef, scope string, values map[string][]byte) *unstructured.Unstructured {
	data := map[string]any{}
	for name, key := range ref.Entries {
		if v, ok := values[key]; ok {
			data[name] = base64.StdEncoding.EncodeToString(v)
		}
	}
	labels := map[string]any{labelManaged: "true", labelScope: scope}
	for k, v := range ref.Labels {
		labels[k] = v
	}
	secretType := ref.Type
	if secretType == "" {
		secretType = "Opaque"
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": secretType, "data": data,
		"metadata": map[string]any{"name": ref.Name, "namespace": ref.Namespace, "labels": labels},
	}}
}

// checkRules enforces namespace ownership. A namespaced object must sit in a Namespace
// from this bundle, and that Namespace must be new or already belong to this scope.
func checkRules(ctx context.Context, c Cluster, scope string, all []planned, o planned) error {
	if !o.kind.Namespaced {
		existing, err := c.Get(ctx, o.kind, "", o.obj.GetName())
		if err != nil {
			return err
		}
		if existing == nil {
			return nil
		}
		labels := existing.GetLabels()
		if labels[labelManaged] != "true" {
			return fmt.Errorf("namespace %s already exists and aduana doesn't own it", o.obj.GetName())
		}
		if labels[labelScope] != scope {
			return fmt.Errorf("namespace %s belongs to another environment", o.obj.GetName())
		}
		return nil
	}
	ns := o.obj.GetNamespace()
	for _, other := range all {
		if !other.kind.Namespaced && other.obj.GetName() == ns {
			return nil
		}
	}
	return fmt.Errorf("namespace %q is not part of this bundle", ns)
}

func pinImages(obj *unstructured.Unstructured, resolved map[string]string) error {
	if k := obj.GetKind(); k != "Deployment" && k != "StatefulSet" {
		return nil
	}
	containers, found, err := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "containers")
	if err != nil || !found {
		return err
	}
	for i := range containers {
		c, ok := containers[i].(map[string]any)
		if !ok {
			continue
		}
		if image, ok := c["image"].(string); ok {
			if pinned, ok := resolved[image]; ok {
				c["image"] = pinned
			}
		}
	}
	return unstructured.SetNestedSlice(obj.Object, containers, "spec", "template", "spec", "containers")
}

func key(k Kind, namespace, name string) string { return k.Resource + "/" + namespace + "/" + name }

func prune(ctx context.Context, c Cluster, scope string, objects []planned, res *agentv1.ApplyResult) {
	keep := map[string]bool{}
	for _, o := range objects {
		keep[key(o.kind, o.obj.GetNamespace(), o.obj.GetName())] = true
	}
	planned := map[string]bool{}
	for _, o := range objects {
		planned[o.kind.Resource] = true
	}
	selector := labelManaged + "=true," + labelScope + "=" + scope
	for _, k := range Kinds {
		items, err := c.List(ctx, k, selector)
		if err != nil {
			// A cluster installed before a kind was added can't list it yet. It can't
			// have any of that kind to prune either, unless this bundle has some, and then
			// applying them has already failed and said why.
			if apierrors.IsForbidden(err) && !planned[k.Resource] {
				continue
			}
			res.Errors = append(res.Errors, &agentv1.ResourceError{Kind: k.GVK.Kind, Message: err.Error()})
			continue
		}
		sort.Slice(items, func(i, j int) bool { return items[i].GetName() < items[j].GetName() })
		for i := range items {
			item := &items[i]
			if keep[key(k, item.GetNamespace(), item.GetName())] {
				continue
			}
			if err := c.Delete(ctx, k, item.GetNamespace(), item.GetName()); err != nil {
				res.Errors = append(res.Errors, problem(item, err))
			}
		}
	}
}
