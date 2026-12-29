// Package kube is the agent's only connection to the Kubernetes API.
package kube

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"aduana/agent/internal/apply"
)

const fieldManager = "aduana-agent"

// Client talks to the cluster the agent runs in.
type Client struct {
	Typed   kubernetes.Interface
	dynamic dynamic.Interface
}

func InCluster() (*Client, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	cfg.Wrap(measure)
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{Typed: typed, dynamic: dyn}, nil
}

func (c *Client) resource(k apply.Kind, namespace string) dynamic.ResourceInterface {
	gvr := schema.GroupVersionResource{Group: k.GVK.Group, Version: k.GVK.Version, Resource: k.Resource}
	if k.Namespaced && namespace != "" {
		return c.dynamic.Resource(gvr).Namespace(namespace)
	}
	return c.dynamic.Resource(gvr)
}

func (c *Client) Get(ctx context.Context, k apply.Kind, namespace, name string) (*unstructured.Unstructured, error) {
	obj, err := c.resource(k, namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	return obj, err
}

// Apply uses server-side apply, so re-applying a bundle is always safe.
func (c *Client) Apply(ctx context.Context, k apply.Kind, obj *unstructured.Unstructured) error {
	raw, err := json.Marshal(obj.Object)
	if err != nil {
		return err
	}
	force := true
	res := c.resource(k, obj.GetNamespace())
	_, err = res.Patch(ctx, obj.GetName(), types.ApplyPatchType, raw, metav1.PatchOptions{FieldManager: fieldManager, Force: &force})
	if err != nil && switchesToRecreate(obj, err) {
		// A Deployment created without a strategy got rollingUpdate from the API server's
		// defaults, which no field manager owns, so apply can't remove it and Recreate is
		// refused. Clearing it with a merge patch first lets the apply go through.
		clear := []byte(`{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}`)
		if _, perr := res.Patch(ctx, obj.GetName(), types.MergePatchType, clear, metav1.PatchOptions{FieldManager: fieldManager}); perr != nil {
			return err
		}
		_, err = res.Patch(ctx, obj.GetName(), types.ApplyPatchType, raw, metav1.PatchOptions{FieldManager: fieldManager, Force: &force})
	}
	return err
}

// switchesToRecreate tells whether err is a Deployment refusing a Recreate strategy because
// it still holds rollingUpdate settings.
func switchesToRecreate(obj *unstructured.Unstructured, err error) bool {
	if obj.GetKind() != "Deployment" || !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.strategy.rollingUpdate") {
		return false
	}
	t, _, _ := unstructured.NestedString(obj.Object, "spec", "strategy", "type")
	return t == "Recreate"
}

func (c *Client) List(ctx context.Context, k apply.Kind, labelSelector string) ([]unstructured.Unstructured, error) {
	list, err := c.resource(k, "").List(ctx, metav1.ListOptions{LabelSelector: labelSelector})
	if apierrors.IsNotFound(err) {
		return nil, nil // The kind isn't installed on this cluster, so there's nothing to prune.
	}
	if apierrors.IsForbidden(err) && (k.Resource == "statefulsets" || k.Resource == "persistentvolumeclaims") {
		// The agent's role predates stateful apps or volumes, so it can't have created any.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

func (c *Client) Delete(ctx context.Context, k apply.Kind, namespace, name string) error {
	err := c.resource(k, namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// DeleteAndWait deletes an object and returns once it is gone, so a replacement can be
// created. With keepOwned, what it owns keeps running for the replacement to adopt;
// otherwise that is deleted first.
func (c *Client) DeleteAndWait(ctx context.Context, k apply.Kind, namespace, name string, keepOwned bool) error {
	policy := metav1.DeletePropagationForeground
	if keepOwned {
		policy = metav1.DeletePropagationOrphan
	}
	err := c.resource(k, namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &policy})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return wait.PollUntilContextTimeout(ctx, time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		obj, err := c.Get(ctx, k, namespace, name)
		return obj == nil, err
	})
}

// MergePatch changes some fields of an object, such as a claim's size.
func (c *Client) MergePatch(ctx context.Context, k apply.Kind, namespace, name string, patch []byte) error {
	_, err := c.resource(k, namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: fieldManager})
	return err
}

// HasGroup reports whether an API group version is installed.
func (c *Client) HasGroup(groupVersion string) bool {
	_, err := c.Typed.Discovery().ServerResourcesForGroupVersion(groupVersion)
	return err == nil
}

// Version returns the cluster's Kubernetes version.
func (c *Client) Version() string {
	v, err := c.Typed.Discovery().ServerVersion()
	if err != nil {
		return ""
	}
	return v.GitVersion
}
