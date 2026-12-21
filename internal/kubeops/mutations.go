package kubeops

// Kubernetes mutations in this file deliberately expose narrow, typed
// primitives to the operation layer.  They do not accept kubectl commands or
// arbitrary JSON patches.  The caller (core) is responsible for authorization,
// request idempotency and durable operation records.

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/Azure/aks-mcp/internal/core"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

type mutationTarget struct {
	Cluster         string `json:"cluster"`
	Namespace       string `json:"namespace,omitempty"`
	Name            string `json:"name"`
	ResourceVersion string `json:"resource_version"`
	UID             string `json:"uid,omitempty"`
}

type ScaleInput struct {
	core.MutationInput
	mutationTarget
	Kind     string `json:"kind"`
	Replicas int64  `json:"replicas"`
}
type RestartInput struct {
	core.MutationInput
	mutationTarget
	Kind string `json:"kind"`
}
type ImageSetInput struct {
	core.MutationInput
	mutationTarget
	Kind         string `json:"kind"`
	Container    string `json:"container"`
	ImageProfile string `json:"image_profile"`
}
type NodeCordonInput struct {
	Cluster, Name, ResourceVersion string
	Unschedulable                  bool
}

type mutationResult struct {
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	Namespace       string `json:"namespace,omitempty"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resource_version"`
}

var mutableProfileKinds = map[string]bool{
	"deployment": true, "statefulset": true, "daemonset": true, "job": true,
	"cronjob": true, "service": true, "ingress": true, "persistentvolumeclaim": true,
	"namespace": true,
}

func (s *service) mutationResource(in mutationTarget, kind string) (descriptor, string, error) {
	d, ok := kinds[strings.ToLower(kind)]
	if !ok || (!d.namespaced && in.Namespace != "") {
		return descriptor{}, "", core.Invalid("unsupported or invalid resource kind")
	}
	if e := validName(in.Name); e != nil {
		return descriptor{}, "", e
	}
	t, e := s.rt.Target(in.Cluster)
	if e != nil {
		return descriptor{}, "", e
	}
	ns := ""
	if d.namespaced {
		ns, e = s.rt.Namespace(t, in.Namespace)
		if e != nil {
			return descriptor{}, "", e
		}
	} else if !t.AllowClusterScoped {
		return descriptor{}, "", core.Error("scope_denied", "cluster-scoped mutations are disabled")
	}
	if in.ResourceVersion == "" {
		return descriptor{}, "", core.Invalid("resource_version is required for mutation")
	}
	return d, ns, nil
}

func checkCurrent(u metav1.Object, rv, uid string) error {
	if rv == "" || u.GetResourceVersion() != rv {
		return core.Error("conflict", "resource changed; refresh resource_version and retry")
	}
	if uid != "" && string(u.GetUID()) != uid {
		return core.Error("conflict", "resource identity changed; refresh uid and retry")
	}
	return nil
}

func (s *service) scale(ctx context.Context, in ScaleInput) (mutationResult, error) {
	if in.Kind != "deployment" && in.Kind != "statefulset" {
		return mutationResult{}, core.Invalid("scale supports Deployment and StatefulSet")
	}
	if in.Replicas < 0 || in.Replicas > 10000 {
		return mutationResult{}, core.Invalid("replicas must be between 0 and 10000")
	}
	d, ns, e := s.mutationResource(in.mutationTarget, in.Kind)
	if e != nil {
		return mutationResult{}, e
	}
	r, e := s.resource(ctx, in.Cluster, d, ns)
	if e != nil {
		return mutationResult{}, e
	}
	u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
		return mutationResult{}, e
	}
	patch := []map[string]any{{"op": "test", "path": "/metadata/resourceVersion", "value": in.ResourceVersion}, {"op": "add", "path": "/spec/replicas", "value": in.Replicas}}
	b, _ := json.Marshal(patch)
	v, e := r.Patch(ctx, in.Name, types.JSONPatchType, b, metav1.PatchOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	return mutationResult{Kind: d.kind, Name: v.GetName(), Namespace: v.GetNamespace(), UID: string(v.GetUID()), ResourceVersion: v.GetResourceVersion()}, nil
}

// The following aliases are intentionally kept as package-private handlers;
// registration lives beside the existing service and wraps them with the
// core mutation ledger.

func (s *service) restart(ctx context.Context, in RestartInput, image string) (mutationResult, error) {
	if in.Kind != "deployment" && in.Kind != "statefulset" && in.Kind != "daemonset" {
		return mutationResult{}, core.Invalid("restart supports Deployment, StatefulSet and DaemonSet")
	}
	d, ns, e := s.mutationResource(in.mutationTarget, in.Kind)
	if e != nil {
		return mutationResult{}, e
	}
	r, e := s.resource(ctx, in.Cluster, d, ns)
	if e != nil {
		return mutationResult{}, e
	}
	u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
		return mutationResult{}, e
	}
	path := "/spec/template/metadata/annotations/aks-mcp.microsoft.com~1restartedAt"
	patch := []map[string]any{{"op": "test", "path": "/metadata/resourceVersion", "value": in.ResourceVersion}}
	if _, ok, _ := unstructured.NestedMap(u.Object, "spec", "template", "metadata"); !ok {
		patch = append(patch, map[string]any{"op": "add", "path": "/spec/template/metadata", "value": map[string]any{"annotations": map[string]any{"aks-mcp.microsoft.com/restartedAt": image}}})
	} else if _, ok, _ := unstructured.NestedMap(u.Object, "spec", "template", "metadata", "annotations"); !ok {
		patch = append(patch, map[string]any{"op": "add", "path": "/spec/template/metadata/annotations", "value": map[string]any{"aks-mcp.microsoft.com/restartedAt": image}})
	} else {
		patch = append(patch, map[string]any{"op": "add", "path": path, "value": image})
	}
	b, _ := json.Marshal(patch)
	v, e := r.Patch(ctx, in.Name, types.JSONPatchType, b, metav1.PatchOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	return mutationResult{Kind: d.kind, Name: v.GetName(), Namespace: v.GetNamespace(), UID: string(v.GetUID()), ResourceVersion: v.GetResourceVersion()}, nil
}

func (s *service) imageSet(ctx context.Context, in ImageSetInput, image string) (mutationResult, error) {
	if image == "" || len(image) > 2048 || strings.ContainsAny(image, "\r\n") || in.Container == "" {
		return mutationResult{}, core.Invalid("invalid image profile")
	}
	if in.Kind != "deployment" && in.Kind != "statefulset" && in.Kind != "daemonset" {
		return mutationResult{}, core.Invalid("image_set supports Deployment, StatefulSet and DaemonSet")
	}
	d, ns, e := s.mutationResource(in.mutationTarget, in.Kind)
	if e != nil {
		return mutationResult{}, e
	}
	r, e := s.resource(ctx, in.Cluster, d, ns)
	if e != nil {
		return mutationResult{}, e
	}
	u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
		return mutationResult{}, e
	}
	containers, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
	if len(containers) == 0 {
		return mutationResult{}, core.Invalid("workload has no containers")
	}
	patch := []map[string]any{{"op": "test", "path": "/metadata/resourceVersion", "value": in.ResourceVersion}}
	found := false
	for i, raw := range containers {
		m, _ := raw.(map[string]any)
		if text(m, "name") != in.Container {
			continue
		}
		found = true
		patch = append(patch, map[string]any{"op": "replace", "path": "/spec/template/spec/containers/" + strconv.Itoa(i) + "/image", "value": image})
	}
	if !found {
		return mutationResult{}, core.Invalid("container does not belong to workload")
	}
	b, _ := json.Marshal(patch)
	v, e := r.Patch(ctx, in.Name, types.JSONPatchType, b, metav1.PatchOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	return mutationResult{Kind: d.kind, Name: v.GetName(), Namespace: v.GetNamespace(), UID: string(v.GetUID()), ResourceVersion: v.GetResourceVersion()}, nil
}

func (s *service) delete(ctx context.Context, in mutationTarget, kind string) error {
	if !mutableProfileKinds[strings.ToLower(kind)] && strings.ToLower(kind) != "pod" && strings.ToLower(kind) != "replicaset" {
		return core.Invalid("resource kind is not deleteable")
	}
	d, ns, e := s.mutationResource(in, kind)
	if e != nil {
		return e
	}
	if strings.EqualFold(kind, "namespace") {
		t, te := s.rt.Target(in.Cluster)
		if te != nil {
			return te
		}
		if _, te = s.rt.Namespace(t, in.Name); te != nil {
			return te
		}
	}
	if in.UID == "" {
		return core.Invalid("uid is required for deletion")
	}
	r, e := s.resource(ctx, in.Cluster, d, ns)
	if e != nil {
		return e
	}
	uid := types.UID(in.UID)
	rv := in.ResourceVersion
	e = r.Delete(ctx, in.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv}})
	if e != nil {
		if apierrors.IsConflict(e) {
			return core.RejectedMutation(core.Error("conflict", "resource changed; refresh uid and resource_version and retry"))
		}
		return kubeMutationError(e)
	}
	return nil
}

func (s *service) nodeCordon(ctx context.Context, in NodeCordonInput) (mutationResult, error) {
	if e := validName(in.Name); e != nil {
		return mutationResult{}, e
	}
	t, e := s.rt.Target(in.Cluster)
	if e != nil {
		return mutationResult{}, e
	}
	if !t.AllowClusterScoped {
		return mutationResult{}, core.Error("scope_denied", "cluster-scoped mutations are disabled")
	}
	if in.ResourceVersion == "" {
		return mutationResult{}, core.Invalid("resource_version is required for mutation")
	}
	d := kinds["node"]
	r, e := s.resource(ctx, in.Cluster, d, "")
	if e != nil {
		return mutationResult{}, e
	}
	u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	if e = checkCurrent(u, in.ResourceVersion, ""); e != nil {
		return mutationResult{}, e
	}
	patch := []map[string]any{{"op": "test", "path": "/metadata/resourceVersion", "value": in.ResourceVersion}, {"op": "add", "path": "/spec/unschedulable", "value": in.Unschedulable}}
	b, _ := json.Marshal(patch)
	v, e := r.Patch(ctx, in.Name, types.JSONPatchType, b, metav1.PatchOptions{})
	if e != nil {
		return mutationResult{}, kubeMutationError(e)
	}
	return mutationResult{Kind: "Node", Name: v.GetName(), UID: string(v.GetUID()), ResourceVersion: v.GetResourceVersion()}, nil
}

func validMutationName(name string) error {
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		return core.Invalid("invalid Kubernetes resource name")
	}
	return nil
}

func kubeMutationError(e error) error {
	var status apierrors.APIStatus
	safe := kubeError(e)
	if errors.As(e, &status) && status.Status().Code >= 400 && status.Status().Code < 500 && status.Status().Code != 408 {
		return core.RejectedMutation(safe)
	}
	return safe
}
