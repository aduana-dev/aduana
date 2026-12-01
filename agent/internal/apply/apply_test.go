package apply

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"aduana/agent/internal/bundle"
	agentv1 "aduana/proto/agent/v1"
)

type fakeCluster struct {
	objects  map[string]*unstructured.Unstructured
	writes   int
	failOn   string
	orphaned []string
	replaced []string
	patches  []string
}

func newFake() *fakeCluster { return &fakeCluster{objects: map[string]*unstructured.Unstructured{}} }

func (f *fakeCluster) Get(_ context.Context, k Kind, ns, name string) (*unstructured.Unstructured, error) {
	return f.objects[key(k, ns, name)], nil
}

func (f *fakeCluster) Apply(_ context.Context, k Kind, obj *unstructured.Unstructured) error {
	f.writes++
	if obj.GetName() == f.failOn {
		return errors.New("apply failed")
	}
	f.objects[key(k, obj.GetNamespace(), obj.GetName())] = obj
	return nil
}

func (f *fakeCluster) List(_ context.Context, k Kind, selector string) ([]unstructured.Unstructured, error) {
	var out []unstructured.Unstructured
	for id, o := range f.objects {
		if !strings.HasPrefix(id, k.Resource+"/") {
			continue
		}
		match := true
		for _, term := range strings.Split(selector, ",") {
			name, want, _ := strings.Cut(term, "=")
			if o.GetLabels()[name] != want {
				match = false
			}
		}
		if match {
			out = append(out, *o)
		}
	}
	return out, nil
}

func (f *fakeCluster) Delete(_ context.Context, k Kind, ns, name string) error {
	f.writes++
	delete(f.objects, key(k, ns, name))
	return nil
}

func (f *fakeCluster) DeleteAndWait(_ context.Context, k Kind, ns, name string, keepOwned bool) error {
	f.writes++
	if keepOwned {
		f.orphaned = append(f.orphaned, key(k, ns, name))
	} else {
		f.replaced = append(f.replaced, key(k, ns, name))
	}
	delete(f.objects, key(k, ns, name))
	return nil
}

func (f *fakeCluster) MergePatch(_ context.Context, k Kind, ns, name string, patch []byte) error {
	f.writes++
	f.patches = append(f.patches, key(k, ns, name)+" "+string(patch))
	return nil
}

func manifest(t *testing.T, apiVersion, kind, ns, name string) []byte {
	t.Helper()
	meta := map[string]any{"name": name}
	if ns != "" {
		meta["namespace"] = ns
	}
	b, err := json.Marshal(map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func noResolve(context.Context, string) (string, error) { return "", errors.New("offline") }

func verified(manifests ...[]byte) *bundle.Verified {
	return &bundle.Verified{Payload: &agentv1.BundlePayload{Scope: "env", Revision: 1, Manifests: manifests}}
}

func TestAppliesAndLabelsObjects(t *testing.T) {
	f := newFake()
	res := Run(context.Background(), f, verified(
		manifest(t, "v1", "Namespace", "", "shop"),
		manifest(t, "v1", "Service", "shop", "web"),
	), noResolve)
	if !res.Ok {
		t.Fatalf("failed: %v", res.Errors)
	}
	svc := f.objects["services/shop/web"]
	if svc == nil || svc.GetLabels()[labelScope] != "env" {
		t.Fatalf("service: %+v", svc)
	}
}

func TestRefusesKindsOutsideTheAllowList(t *testing.T) {
	for _, m := range [][]string{
		{"rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "evil"},
		{"apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "evil"},
		{"apps/v1", "DaemonSet", "shop", "evil"},
		{"v1", "Pod", "shop", "evil"},
	} {
		f := newFake()
		res := Run(context.Background(), f, verified(
			manifest(t, "v1", "Namespace", "", "shop"), manifest(t, m[0], m[1], m[2], m[3]),
		), noResolve)
		if res.Ok || f.writes != 0 {
			t.Errorf("%s: ok=%v writes=%d", m[1], res.Ok, f.writes)
		}
	}
}

func TestDaemonSetOnlyInTheClusterBundlesTelemetryNamespace(t *testing.T) {
	run := func(scope, ns string) (*agentv1.ApplyResult, *fakeCluster) {
		f := newFake()
		v := verified(manifest(t, "v1", "Namespace", "", ns), manifest(t, "apps/v1", "DaemonSet", ns, "aduana-telemetry"))
		v.Payload.Scope = scope
		return Run(context.Background(), f, v, noResolve), f
	}
	if res, f := run("cluster", "aduana-telemetry"); !res.Ok || f.objects["daemonsets/aduana-telemetry/aduana-telemetry"] == nil {
		t.Fatalf("the telemetry DaemonSet wasn't applied: %v", res.Errors)
	}
	for _, c := range [][2]string{{"env", "aduana-telemetry"}, {"cluster", "aduana-gateway"}, {"env", "shop"}} {
		if res, f := run(c[0], c[1]); res.Ok || f.writes != 0 {
			t.Errorf("scope %s, namespace %s: ok=%v writes=%d", c[0], c[1], res.Ok, f.writes)
		}
	}
}

func TestRefusesPlainSecretManifests(t *testing.T) {
	f := newFake()
	res := Run(context.Background(), f, verified(
		manifest(t, "v1", "Namespace", "", "shop"), manifest(t, "v1", "Secret", "shop", "x"),
	), noResolve)
	if res.Ok || f.writes != 0 {
		t.Fatal("a Secret outside the sealed path was applied")
	}
}

func TestRefusesNamespacesOutsideTheBundle(t *testing.T) {
	f := newFake()
	res := Run(context.Background(), f, verified(
		manifest(t, "v1", "Namespace", "", "shop"),
		manifest(t, "v1", "ConfigMap", "kube-system", "evil"),
	), noResolve)
	if res.Ok || f.writes != 0 {
		t.Fatalf("wrote into another namespace: %v", res.Errors)
	}
}

func TestRefusesToAdoptExistingNamespace(t *testing.T) {
	f := newFake()
	f.objects["namespaces//kube-system"] = &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "kube-system"},
	}}
	before := f.writes
	res := Run(context.Background(), f, verified(
		manifest(t, "v1", "Namespace", "", "kube-system"), manifest(t, "v1", "ConfigMap", "kube-system", "evil"),
	), noResolve)
	if res.Ok || f.writes != before {
		t.Fatal("adopted an unmanaged namespace")
	}
	if !strings.Contains(res.Errors[0].Message, "doesn't own it") {
		t.Fatalf("message: %v", res.Errors[0])
	}
}

func TestRefusesNamespaceOfAnotherScope(t *testing.T) {
	f := newFake()
	o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace"}}
	o.SetName("shop")
	o.SetLabels(map[string]string{labelManaged: "true", labelScope: "other-env"})
	f.objects["namespaces//shop"] = o
	res := Run(context.Background(), f, verified(manifest(t, "v1", "Namespace", "", "shop")), noResolve)
	if res.Ok {
		t.Fatal("took over another environment's namespace")
	}
}

func TestPrunesWhatLeftTheBundleAndNothingElse(t *testing.T) {
	f := newFake()
	ns := manifest(t, "v1", "Namespace", "", "shop")
	Run(context.Background(), f, verified(ns, manifest(t, "v1", "Service", "shop", "a"), manifest(t, "v1", "Service", "shop", "b")), noResolve)

	foreign := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service"}}
	foreign.SetName("theirs")
	foreign.SetNamespace("shop")
	f.objects["services/shop/theirs"] = foreign

	second := verified(ns, manifest(t, "v1", "Service", "shop", "a"))
	second.Payload.Revision = 2
	if res := Run(context.Background(), f, second, noResolve); !res.Ok {
		t.Fatalf("failed: %v", res.Errors)
	}
	if f.objects["services/shop/b"] != nil {
		t.Fatal("removed app's service survived")
	}
	if f.objects["services/shop/a"] == nil || f.objects["services/shop/theirs"] == nil {
		t.Fatal("pruned the wrong object")
	}
}

func TestFailedApplyPrunesNothing(t *testing.T) {
	f := newFake()
	ns := manifest(t, "v1", "Namespace", "", "shop")
	Run(context.Background(), f, verified(ns, manifest(t, "v1", "Service", "shop", "old")), noResolve)
	f.failOn = "new"
	res := Run(context.Background(), f, verified(ns, manifest(t, "v1", "Service", "shop", "new")), noResolve)
	if res.Ok {
		t.Fatal("reported success")
	}
	if f.objects["services/shop/old"] == nil {
		t.Fatal("pruned after a failed apply")
	}
}

func TestEmptyBundleRemovesTheWholeScope(t *testing.T) {
	f := newFake()
	Run(context.Background(), f, verified(manifest(t, "v1", "Namespace", "", "shop"), manifest(t, "v1", "Service", "shop", "a")), noResolve)
	if res := Run(context.Background(), f, verified(), noResolve); !res.Ok {
		t.Fatalf("failed: %v", res.Errors)
	}
	if len(f.objects) != 0 {
		t.Fatalf("left behind: %v", f.objects)
	}
}

func TestSecretsAreBuiltFromSealedValues(t *testing.T) {
	f := newFake()
	v := verified(manifest(t, "v1", "Namespace", "", "shop"))
	v.Payload.SecretRefs = []*agentv1.SecretRef{{Namespace: "shop", Name: "web", Entries: map[string]string{"API_KEY": "s1:2"}}}
	v.Secrets = map[string][]byte{"s1:2": []byte("hunter2")}
	if res := Run(context.Background(), f, v, noResolve); !res.Ok {
		t.Fatalf("failed: %v", res.Errors)
	}
	data := f.objects["secrets/shop/web"].Object["data"].(map[string]any)
	if data["API_KEY"] != base64.StdEncoding.EncodeToString([]byte("hunter2")) {
		t.Fatalf("data: %v", data)
	}
}

func deployment(t *testing.T, image string) []byte {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "app", "image": image}},
		}}},
	})
	return b
}

func TestImagesArePinnedToDigests(t *testing.T) {
	f := newFake()
	v := verified(manifest(t, "v1", "Namespace", "", "shop"), deployment(t, "nginx:1"))
	v.Payload.Images = []string{"nginx:1"}
	res := Run(context.Background(), f, v, func(_ context.Context, image string) (string, error) {
		return image + "@sha256:abc", nil
	})
	if !res.Ok || res.ResolvedImages["nginx:1"] != "nginx:1@sha256:abc" {
		t.Fatalf("res: %+v", res)
	}
	containers, _, _ := unstructured.NestedSlice(f.objects["deployments/shop/web"].Object, "spec", "template", "spec", "containers")
	if containers[0].(map[string]any)["image"] != "nginx:1@sha256:abc" {
		t.Fatalf("image not pinned: %v", containers)
	}
}

func TestUnresolvableImageDoesNotFailTheBundle(t *testing.T) {
	f := newFake()
	v := verified(manifest(t, "v1", "Namespace", "", "shop"), deployment(t, "private/app:1"))
	v.Payload.Images = []string{"private/app:1"}
	if res := Run(context.Background(), f, v, noResolve); !res.Ok {
		t.Fatalf("one bad image failed the bundle: %v", res.Errors)
	}
}

func statefulSet(t *testing.T, size string) []byte {
	t.Helper()
	sts := map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
		"metadata": map[string]any{"name": "db", "namespace": "ns", "labels": map[string]any{labelAppID: "app-1"}},
		"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "postgres:17"}}}}}}
	if size != "" {
		sts["spec"].(map[string]any)["volumeClaimTemplates"] = []any{map[string]any{
			"metadata": map[string]any{"name": "data-aaaaaa", "labels": map[string]any{labelAppID: "app-1", labelVolume: "data-aaaaaa"}},
			"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"}, "resources": map[string]any{"requests": map[string]any{"storage": size}}},
		}}
	}
	b, err := json.Marshal(sts)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func claim(name, app, volume, size string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": map[string]any{"name": name, "namespace": "ns", "labels": map[string]any{
			labelManaged: "true", labelScope: "env", labelAppID: app, labelVolume: volume}},
		"spec": map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": size}}}}}
}

func TestGrowingAVolumeGrowsClaimsAndReplacesTheStatefulSet(t *testing.T) {
	f := newFake()
	ns := manifest(t, "v1", "Namespace", "", "ns")
	if res := Run(context.Background(), f, verified(ns, statefulSet(t, "5Gi")), noResolve); !res.Ok {
		t.Fatalf("first apply: %v", res.Errors)
	}
	f.objects[key(claimKind, "ns", "data-aaaaaa-db-0")] = claim("data-aaaaaa-db-0", "app-1", "data-aaaaaa", "5Gi")

	// Unchanged templates leave the StatefulSet in place.
	if res := Run(context.Background(), f, verified(ns, statefulSet(t, "5Gi")), noResolve); !res.Ok || len(f.orphaned) != 0 {
		t.Fatalf("same size: %v, orphaned %v", res.Errors, f.orphaned)
	}
	if res := Run(context.Background(), f, verified(ns, statefulSet(t, "10Gi")), noResolve); !res.Ok {
		t.Fatalf("grow: %v", res.Errors)
	}
	if len(f.patches) != 1 || !strings.Contains(f.patches[0], "data-aaaaaa-db-0") || !strings.Contains(f.patches[0], `"storage":"10Gi"`) {
		t.Fatalf("patches: %v", f.patches)
	}
	if len(f.orphaned) != 1 || f.objects["statefulsets/ns/db"] == nil {
		t.Fatalf("the StatefulSet wasn't replaced: orphaned %v", f.orphaned)
	}
}

func TestClaimsOfDetachedVolumesAndPurgedAppsArePruned(t *testing.T) {
	f := newFake()
	for _, c := range []*unstructured.Unstructured{
		claim("kept-0", "app-1", "data-aaaaaa", "5Gi"),
		claim("detached-0", "app-1", "data-bbbbbb", "5Gi"),
		claim("restorable-0", "app-2", "data-cccccc", "5Gi"),
		claim("purged-0", "app-3", "data-dddddd", "5Gi"),
	} {
		f.objects[key(claimKind, "ns", c.GetName())] = c
	}
	b := verified(manifest(t, "v1", "Namespace", "", "ns"))
	// A platform from before volumes asks for nothing to be deleted.
	if res := Run(context.Background(), f, b, noResolve); !res.Ok || len(f.objects) != 5 {
		t.Fatalf("without prune_claims: %v, %d objects", res.Errors, len(f.objects))
	}
	b.Payload.PruneClaims = true
	b.Payload.KeepClaims = []string{"app-1/data-aaaaaa", "app-2/*"}
	if res := Run(context.Background(), f, b, noResolve); !res.Ok {
		t.Fatal(res.Errors)
	}
	for name, want := range map[string]bool{"kept-0": true, "detached-0": false, "restorable-0": true, "purged-0": false} {
		if got := f.objects[key(claimKind, "ns", name)] != nil; got != want {
			t.Errorf("%s kept: %v, want %v", name, got, want)
		}
	}
}

func TestAttachingAVolumeRecreatesThePods(t *testing.T) {
	f := newFake()
	ns := manifest(t, "v1", "Namespace", "", "ns")
	if res := Run(context.Background(), f, verified(ns, statefulSet(t, "")), noResolve); !res.Ok {
		t.Fatal(res.Errors)
	}
	if res := Run(context.Background(), f, verified(ns, statefulSet(t, "5Gi")), noResolve); !res.Ok {
		t.Fatal(res.Errors)
	}
	// Adopted pods can't gain a volume, so they go with the StatefulSet.
	if len(f.replaced) != 1 || len(f.orphaned) != 0 {
		t.Fatalf("replaced %v, orphaned %v", f.replaced, f.orphaned)
	}
}

func TestChangingTheStartOrderKeepsThePods(t *testing.T) {
	f := newFake()
	ns := manifest(t, "v1", "Namespace", "", "ns")
	if res := Run(context.Background(), f, verified(ns, statefulSet(t, "5Gi")), noResolve); !res.Ok {
		t.Fatal(res.Errors)
	}
	var sts map[string]any
	_ = json.Unmarshal(statefulSet(t, "5Gi"), &sts)
	sts["spec"].(map[string]any)["podManagementPolicy"] = "Parallel"
	raw, _ := json.Marshal(sts)
	if res := Run(context.Background(), f, verified(ns, raw), noResolve); !res.Ok {
		t.Fatal(res.Errors)
	}
	if len(f.orphaned) != 1 || len(f.replaced) != 0 {
		t.Fatalf("orphaned %v, replaced %v", f.orphaned, f.replaced)
	}
}
