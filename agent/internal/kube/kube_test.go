package kube

import (
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestSwitchesToRecreate(t *testing.T) {
	deploy := func(kind, strategy string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"kind": kind, "spec": map[string]any{"strategy": map[string]any{"type": strategy}}}}
	}
	refused := apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "web", field.ErrorList{
		field.Forbidden(field.NewPath("spec", "strategy", "rollingUpdate"), "may not be specified when strategy `type` is 'Recreate'"),
	})
	for _, c := range []struct {
		obj  *unstructured.Unstructured
		err  error
		want bool
	}{
		{deploy("Deployment", "Recreate"), refused, true},
		{deploy("Deployment", "RollingUpdate"), refused, false},
		{deploy("StatefulSet", "Recreate"), refused, false},
		{deploy("Deployment", "Recreate"), errors.New("connection refused"), false},
	} {
		if got := switchesToRecreate(c.obj, c.err); got != c.want {
			t.Errorf("%s %v: got %v", c.obj.GetKind(), c.err, got)
		}
	}
}
