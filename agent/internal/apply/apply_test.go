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
	objects map[string]*unstructured.Unstructured
	writes  int
	failOn  string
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
