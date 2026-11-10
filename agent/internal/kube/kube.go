// Package kube is the agent's only connection to the Kubernetes API.
package kube

import (
	"context"
	"encoding/json"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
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
	_, err = c.resource(k, obj.GetNamespace()).Patch(ctx, obj.GetName(), types.ApplyPatchType, raw,
		metav1.PatchOptions{FieldManager: fieldManager, Force: &force})
	return err
}

func (c *Client) List(ctx context.Context, k apply.Kind, labelSelector string) ([]unstructured.Unstructured, error) {
	list, err := c.resource(k, "").List(ctx, metav1.ListOptions{LabelSelector: labelSelector})
	if apierrors.IsNotFound(err) {
		return nil, nil // The kind isn't installed on this cluster, so there's nothing to prune.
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
