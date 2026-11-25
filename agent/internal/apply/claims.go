package apply

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	agentv1 "aduana/proto/agent/v1"
)

const (
	labelAppID  = "aduana.io/app-id"
	labelVolume = "aduana.io/volume"
)

// claimKind is the claims a stateful app's volume makes. Bundles never carry them: the
// StatefulSet controller creates them, the agent grows them and deletes those no longer kept.
var claimKind = Kind{gvk("", "v1", "PersistentVolumeClaim"), "persistentvolumeclaims", true}

// claimTemplate is what decides whether a StatefulSet's claim templates changed. Kubernetes
// doesn't allow changing them on an existing StatefulSet.
type claimTemplate struct {
	Name        string
	Labels      map[string]string
	AccessModes []string
	Storage     string
}

func claimTemplates(obj *unstructured.Unstructured) []claimTemplate {
	items, _, _ := unstructured.NestedSlice(obj.Object, "spec", "volumeClaimTemplates")
	out := make([]claimTemplate, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var t claimTemplate
		t.Name, _, _ = unstructured.NestedString(m, "metadata", "name")
		t.Labels, _, _ = unstructured.NestedStringMap(m, "metadata", "labels")
		if len(t.Labels) == 0 {
			t.Labels = nil
		}
		t.AccessModes, _, _ = unstructured.NestedStringSlice(m, "spec", "accessModes")
		t.Storage, _, _ = unstructured.NestedString(m, "spec", "resources", "requests", "storage")
		if q, err := resource.ParseQuantity(t.Storage); err == nil {
			t.Storage = q.String()
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// replaceStatefulSets prepares StatefulSets whose claim templates changed, which
// Kubernetes doesn't allow in place.
//
// A volume that only grew: its claims are grown, then the StatefulSet is deleted while its
// pods keep running, and the new one adopts them. Their volumes are the same claims, so
// nothing restarts.
//
// A changed start order (podManagementPolicy) is replaced the same way, keeping the pods.
//
// A volume attached or detached: the pods must be recreated, since a pod's volumes can't
// change, and a StatefulSet that adopts a pod without its claim tries to add it to the pod
// and stays stuck. So the StatefulSet goes with its pods, and the new one starts them again.
func replaceStatefulSets(ctx context.Context, c Cluster, scope string, objects []planned) []*agentv1.ResourceError {
	var errs []*agentv1.ResourceError
	for _, o := range objects {
		if o.obj.GetKind() != "StatefulSet" {
			continue
		}
		existing, err := c.Get(ctx, o.kind, o.obj.GetNamespace(), o.obj.GetName())
		if err != nil {
			errs = append(errs, problem(o.obj, err))
			continue
		}
		if existing == nil {
			continue
		}
		want, have := claimTemplates(o.obj), claimTemplates(existing)
		if reflect.DeepEqual(want, have) && podManagement(o.obj) == podManagement(existing) {
			continue
		}
		if err := growClaims(ctx, c, scope, o.obj, want); err != nil {
			errs = append(errs, problem(o.obj, err))
			continue
		}
		if err := c.DeleteAndWait(ctx, o.kind, o.obj.GetNamespace(), o.obj.GetName(), sameClaims(want, have)); err != nil {
			errs = append(errs, problem(o.obj, fmt.Errorf("replacing it to change its volume: %w", err)))
		}
	}
	return errs
}

// podManagement is how a StatefulSet starts its pods, which can't change in place either.
// Changing it alone keeps the pods: the new StatefulSet adopts them as they are.
func podManagement(obj *unstructured.Unstructured) string {
	p, _, _ := unstructured.NestedString(obj.Object, "spec", "podManagementPolicy")
	if p == "" {
		return "OrderedReady"
	}
	return p
}

// sameClaims tells whether two sets of claim templates name the same claims, so pods made
// from one already mount what the other makes.
func sameClaims(a, b []claimTemplate) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return false
		}
	}
	return true
}

// growClaims enlarges each existing claim of the app's volumes to its template's size.
// Claims never shrink.
func growClaims(ctx context.Context, c Cluster, scope string, sts *unstructured.Unstructured, templates []claimTemplate) error {
	appID := sts.GetLabels()[labelAppID]
	if appID == "" {
		return nil
	}
	for _, t := range templates {
		want, err := resource.ParseQuantity(t.Storage)
		if err != nil {
			return fmt.Errorf("volume %s: %w", t.Name, err)
		}
		claims, err := c.List(ctx, claimKind, labelManaged+"=true,"+labelScope+"="+scope+","+labelAppID+"="+appID+","+labelVolume+"="+t.Name)
		if err != nil {
			return err
		}
		for i := range claims {
			claim := &claims[i]
			if claim.GetNamespace() != sts.GetNamespace() {
				continue
			}
			size, _, _ := unstructured.NestedString(claim.Object, "spec", "resources", "requests", "storage")
			have, err := resource.ParseQuantity(size)
			if err == nil && have.Cmp(want) >= 0 {
				continue
			}
			patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": want.String()}}}})
			if err := c.MergePatch(ctx, claimKind, claim.GetNamespace(), claim.GetName(), patch); err != nil {
				return fmt.Errorf("growing %s to %s (the cluster's storage may not allow growing volumes): %w", claim.GetName(), want.String(), err)
			}
		}
	}
	return nil
}

// pruneClaims deletes this scope's claims that the bundle no longer keeps: those of a
// detached volume, or of an app deleted for good. A claim a pod still uses goes once that
// pod stops.
func pruneClaims(ctx context.Context, c Cluster, p *agentv1.BundlePayload, res *agentv1.ApplyResult) {
	if !p.PruneClaims {
		return
	}
	keep := map[string]bool{}
	for _, k := range p.KeepClaims {
		keep[k] = true
	}
	claims, err := c.List(ctx, claimKind, labelManaged+"=true,"+labelScope+"="+p.Scope)
	if err != nil {
		res.Errors = append(res.Errors, &agentv1.ResourceError{Kind: "PersistentVolumeClaim", Message: err.Error()})
		return
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].GetName() < claims[j].GetName() })
	for i := range claims {
		claim := &claims[i]
		labels := claim.GetLabels()
		app := labels[labelAppID]
		if app == "" || keep[app+"/*"] || keep[app+"/"+labels[labelVolume]] {
			continue
		}
		if err := c.Delete(ctx, claimKind, claim.GetNamespace(), claim.GetName()); err != nil {
			res.Errors = append(res.Errors, problem(claim, err))
		}
	}
}
