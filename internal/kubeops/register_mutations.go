package kubeops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kubejson "k8s.io/apimachinery/pkg/util/json"
)

// Mutation input structs intentionally contain only bounded, declarative
// fields.  They are not Kubernetes manifests and never carry arbitrary patch.
type resourceCreateInput struct {
	core.MutationInput
	Cluster   string `json:"cluster"`
	Profile   string `json:"profile"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Replicas  *int   `json:"replicas,omitempty"`
}
type resourceDeleteInput struct {
	core.MutationInput
	Cluster         string `json:"cluster"`
	Kind            string `json:"kind"`
	Name            string `json:"name"`
	Namespace       string `json:"namespace,omitempty"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resource_version"`
}
type nodeMutationInput struct {
	core.MutationInput
	Cluster         string `json:"cluster"`
	Node            string `json:"node"`
	ResourceVersion string `json:"resource_version"`
}
type operationStatusInput struct {
	Cluster     string `json:"cluster"`
	OperationID string `json:"operation_id"`
}

func mutationOutput(op string, mr mutationResult, changes []core.Change) core.MutationResult {
	resource := mr.Kind + "/" + mr.Name
	if mr.Namespace != "" {
		resource = mr.Namespace + "/" + resource
	}
	return core.MutationResult{OperationID: op, Status: "succeeded", Resource: resource, Changes: changes, ConcurrencyProtection: "resourceVersion"}
}

func (s *service) preflightTarget(cluster, kind, namespace, name, rv, uid string) (descriptor, string, error) {
	t, e := s.rt.Target(cluster)
	if e != nil {
		return descriptor{}, "", e
	}
	d, ok := kinds[strings.ToLower(kind)]
	if !ok {
		return descriptor{}, "", core.Invalid("unsupported resource kind")
	}
	if e = validName(name); e != nil {
		return descriptor{}, "", e
	}
	ns := ""
	if d.namespaced {
		ns, e = s.rt.Namespace(t, namespace)
	} else if namespace != "" {
		e = core.Invalid("cluster-scoped resources reject namespace")
	} else if !t.AllowClusterScoped {
		e = core.Error("scope_denied", "cluster-scoped mutations are disabled")
	}
	if e != nil {
		return descriptor{}, "", e
	}
	if rv == "" {
		return descriptor{}, "", core.Invalid("resource_version is required for mutation")
	}
	return d, ns, nil
}

func (s *service) registerMutationHandlers(srv *mcp.Server) error {
	if e := core.Register(srv, s.rt, "k8s_scale", "kubernetes", "Scale a Deployment or StatefulSet using resource-version concurrency protection.", withConnections(s.handleScale)); e != nil {
		return e
	}
	if e := core.Register(srv, s.rt, "k8s_restart", "kubernetes", "Restart a Deployment, StatefulSet or DaemonSet.", withConnections(s.handleRestart)); e != nil {
		return e
	}
	if e := core.Register(srv, s.rt, "k8s_image_set", "kubernetes", "Set the image of one named container from a trusted image profile.", withConnections(s.handleImageSet)); e != nil {
		return e
	}
	if e := core.Register(srv, s.rt, "k8s_resource_create", "kubernetes", "Create an approved resource from a trusted profile.", withConnections(s.handleCreate)); e != nil {
		return e
	}
	if e := core.Register(srv, s.rt, "k8s_resource_delete", "kubernetes", "Delete an approved resource with UID and resource-version preconditions.", withConnections(s.handleDelete)); e != nil {
		return e
	}
	if e := core.Register(srv, s.rt, "k8s_node_cordon", "kubernetes", "Cordon a node.", withConnections(s.handleCordon)); e != nil {
		return e
	}
	if e := core.Register(srv, s.rt, "k8s_node_uncordon", "kubernetes", "Uncordon a node.", withConnections(s.handleUncordon)); e != nil {
		return e
	}
	return core.Register(srv, s.rt, "k8s_operation_status", "kubernetes", "Read a Kubernetes mutation operation status.", withConnections(s.handleStatus))
}

func (s *service) handleScale(ctx context.Context, in ScaleInput) (core.Result[core.MutationResult], error) {
	if e := s.rt.Authorize("k8s_scale", in.Cluster); e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	if in.Kind != "deployment" && in.Kind != "statefulset" {
		return core.Result[core.MutationResult]{}, core.Invalid("scale supports Deployment and StatefulSet")
	}
	if in.Replicas < 0 || in.Replicas > 10000 {
		return core.Result[core.MutationResult]{}, core.Invalid("replicas must be between 0 and 10000")
	}
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		d, ns, e := s.preflightTarget(in.Cluster, in.Kind, in.Namespace, in.Name, in.ResourceVersion, in.UID)
		if e != nil {
			return core.MutationPlan{}, e
		}
		r, e := s.resource(ctx, in.Cluster, d, ns)
		if e != nil {
			return core.MutationPlan{}, e
		}
		u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
		if e != nil {
			return core.MutationPlan{}, kubeError(e)
		}
		if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
			return core.MutationPlan{}, e
		}
		before := number(u.Object, "spec", "replicas")
		if _, ok, _ := unstructured.NestedInt64(u.Object, "spec", "replicas"); !ok {
			before = 1
		}
		return core.MutationPlan{Resource: d.kind + "/" + in.Name, Changes: []core.Change{{Field: "spec.replicas", Before: fmt.Sprint(before), After: fmt.Sprint(in.Replicas)}}, ConcurrencyProtection: "resourceVersion", Private: in}, nil
	}
	apply := func(ctx context.Context, p core.MutationPlan) (core.MutationResult, string, error) {
		v, e := s.scale(ctx, p.Private.(ScaleInput))
		if e != nil {
			return core.MutationResult{}, "", e
		}
		return mutationOutput("", v, p.Changes), "", nil
	}
	return core.RunMutation(ctx, s.rt, "k8s_scale", in.Cluster, in.MutationInput, in, prepare, apply)
}

func (s *service) handleRestart(ctx context.Context, in RestartInput) (core.Result[core.MutationResult], error) {
	return s.handleRestartWith(ctx, in, time.Now().UTC().Format(time.RFC3339Nano))
}
func (s *service) handleRestartWith(ctx context.Context, in RestartInput, stamp string) (core.Result[core.MutationResult], error) {
	if e := s.rt.Authorize("k8s_restart", in.Cluster); e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	if in.Kind != "deployment" && in.Kind != "statefulset" && in.Kind != "daemonset" {
		return core.Result[core.MutationResult]{}, core.Invalid("restart supports Deployment, StatefulSet and DaemonSet")
	}
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		d, ns, e := s.preflightTarget(in.Cluster, in.Kind, in.Namespace, in.Name, in.ResourceVersion, in.UID)
		if e != nil {
			return core.MutationPlan{}, e
		}
		r, e := s.resource(ctx, in.Cluster, d, ns)
		if e != nil {
			return core.MutationPlan{}, e
		}
		u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
		if e != nil {
			return core.MutationPlan{}, kubeError(e)
		}
		if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
			return core.MutationPlan{}, e
		}
		return core.MutationPlan{Resource: d.kind + "/" + in.Name, Changes: []core.Change{{Field: "restart", After: "true"}}, ConcurrencyProtection: "resourceVersion", Private: in}, nil
	}
	apply := func(ctx context.Context, p core.MutationPlan) (core.MutationResult, string, error) {
		v, e := s.restart(ctx, p.Private.(RestartInput), stamp)
		if e != nil {
			return core.MutationResult{}, "", e
		}
		return mutationOutput("", v, p.Changes), "", nil
	}
	return core.RunMutation(ctx, s.rt, "k8s_restart", in.Cluster, in.MutationInput, in, prepare, apply)
}

func (s *service) handleImageSet(ctx context.Context, in ImageSetInput) (core.Result[core.MutationResult], error) {
	if e := s.rt.Authorize("k8s_image_set", in.Cluster); e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	if in.Kind != "deployment" && in.Kind != "statefulset" && in.Kind != "daemonset" {
		return core.Result[core.MutationResult]{}, core.Invalid("image_set supports Deployment, StatefulSet and DaemonSet")
	}
	if in.Container == "" {
		return core.Result[core.MutationResult]{}, core.Invalid("container is required")
	}
	p, e := s.rt.Profile(in.ImageProfile, "image", in.Cluster)
	if e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	var spec struct {
		Image string `json:"image"`
	}
	if json.Unmarshal(p.Spec, &spec) != nil || spec.Image == "" {
		return core.Result[core.MutationResult]{}, core.Invalid("invalid image profile")
	}
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		d, ns, e := s.preflightTarget(in.Cluster, in.Kind, in.Namespace, in.Name, in.ResourceVersion, in.UID)
		if e != nil {
			return core.MutationPlan{}, e
		}
		r, e := s.resource(ctx, in.Cluster, d, ns)
		if e != nil {
			return core.MutationPlan{}, e
		}
		u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
		if e != nil {
			return core.MutationPlan{}, kubeError(e)
		}
		if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
			return core.MutationPlan{}, e
		}
		containers, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
		found := false
		var before string
		for _, raw := range containers {
			if m, ok := raw.(map[string]any); ok && text(m, "name") == in.Container {
				found = true
				before = text(m, "image")
			}
		}
		if !found {
			return core.MutationPlan{}, core.Invalid("container does not belong to workload")
		}
		return core.MutationPlan{Resource: d.kind + "/" + in.Name, Changes: []core.Change{{Field: "image", Before: before, After: spec.Image}}, ConcurrencyProtection: "resourceVersion", Private: struct {
			In    ImageSetInput
			Image string
		}{in, spec.Image}}, nil
	}
	apply := func(ctx context.Context, p core.MutationPlan) (core.MutationResult, string, error) {
		x := p.Private.(struct {
			In    ImageSetInput
			Image string
		})
		v, e := s.imageSet(ctx, x.In, x.Image)
		if e != nil {
			return core.MutationResult{}, "", e
		}
		return mutationOutput("", v, p.Changes), "", nil
	}
	return core.RunMutation(ctx, s.rt, "k8s_image_set", in.Cluster, in.MutationInput, in, prepare, apply)
}

func (s *service) handleCreate(ctx context.Context, in resourceCreateInput) (core.Result[core.MutationResult], error) {
	if e := s.rt.Authorize("k8s_resource_create", in.Cluster); e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	p, e := s.rt.Profile(in.Profile, "kubernetes/*", in.Cluster)
	if e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	kind := strings.TrimPrefix(p.Kind, "kubernetes/")
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		obj, d, ns, e := s.creationObject(in, p)
		if e != nil {
			return core.MutationPlan{}, e
		}
		changes, err := creationChanges(obj, kind, in.Profile)
		if err != nil {
			return core.MutationPlan{}, err
		}
		r, e := s.resource(ctx, in.Cluster, d, ns)
		if e != nil {
			return core.MutationPlan{}, e
		}
		if _, e = r.Get(ctx, in.Name, metav1.GetOptions{}); e == nil {
			return core.MutationPlan{}, core.Error("already_exists", "resource already exists")
		} else if !apierrors.IsNotFound(e) {
			return core.MutationPlan{}, kubeError(e)
		}
		resource := kind + "/" + in.Name
		if ns != "" {
			resource = ns + "/" + resource
		}
		return core.MutationPlan{Resource: resource, Changes: changes, ConcurrencyProtection: "atomic named create; existing resources are never replaced", Private: obj}, nil
	}
	apply := func(ctx context.Context, p core.MutationPlan) (core.MutationResult, string, error) {
		obj := p.Private.(*unstructured.Unstructured)
		r, e := s.resource(ctx, in.Cluster, kinds[strings.ToLower(kind)], obj.GetNamespace())
		if e != nil {
			return core.MutationResult{}, "", e
		}
		if _, e = r.Create(ctx, obj, metav1.CreateOptions{}); e != nil {
			return core.MutationResult{}, "", kubeMutationError(e)
		}
		return core.MutationResult{Status: "succeeded", Resource: p.Resource, Changes: p.Changes, ConcurrencyProtection: p.ConcurrencyProtection}, "", nil
	}
	return core.RunMutation(ctx, s.rt, "k8s_resource_create", in.Cluster, in.MutationInput, in, prepare, apply)
}

// creationChanges is a bounded confirmation summary. It intentionally omits
// arbitrary profile fields while exposing the values users need to approve.
func creationChanges(obj *unstructured.Unstructured, kind, profile string) ([]core.Change, error) {
	if len(profile) > 128 {
		return nil, core.Invalid("profile summary exceeds the bounded preview")
	}
	changes := []core.Change{{Field: "create", After: kind}, {Field: "profile", After: profile}}
	if n, ok, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); ok {
		changes = append(changes, core.Change{Field: "replicas", After: fmt.Sprint(n)})
	}
	paths := [][]string{{"spec", "template", "spec", "containers"}, {"spec", "template", "spec", "initContainers"}}
	if kind == "CronJob" {
		paths = [][]string{{"spec", "jobTemplate", "spec", "template", "spec", "containers"}, {"spec", "jobTemplate", "spec", "template", "spec", "initContainers"}}
	}
	for _, path := range paths {
		containerField, imagePrefix := "container", "image/"
		if path[len(path)-1] == "initContainers" {
			containerField, imagePrefix = "init_container", "init_image/"
		}
		items, _, _ := unstructured.NestedSlice(obj.Object, path...)
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			name, image := text(m, "name"), text(m, "image")
			if len(imagePrefix+name) > 128 || len(image) > 4096 {
				return nil, core.Invalid("container preview exceeds the bounded limit")
			}
			if name != "" {
				changes = append(changes, core.Change{Field: containerField, After: name})
			}
			if image != "" {
				changes = append(changes, core.Change{Field: imagePrefix + name, After: image})
			}
			if len(changes) > 32 {
				return nil, core.Invalid("creation preview exceeds the bounded limit")
			}
		}
	}
	return changes, nil
}

// creationObject fixes the identity and validates all supported overrides before
// any provider call, including previews. Template bodies never come from MCP.
func (s *service) creationObject(in resourceCreateInput, p core.Profile) (*unstructured.Unstructured, descriptor, string, error) {
	kind := strings.ToLower(strings.TrimPrefix(p.Kind, "kubernetes/"))
	d, ok := kinds[kind]
	fail := func(e error) (*unstructured.Unstructured, descriptor, string, error) { return nil, descriptor{}, "", e }
	if !ok || !mutableProfileKinds[kind] {
		return fail(core.Invalid("resource kind is not createable"))
	}
	if e := validMutationName(in.Name); e != nil {
		return fail(e)
	}
	t, e := s.rt.Target(in.Cluster)
	if e != nil {
		return fail(e)
	}
	ns := ""
	if d.namespaced {
		ns, e = s.rt.Namespace(t, in.Namespace)
		if e != nil {
			return fail(e)
		}
	} else {
		if in.Namespace != "" || !t.AllowClusterScoped {
			return fail(core.Error("scope_denied", "cluster-scoped resource is outside scope"))
		}
		if kind == "namespace" {
			if _, e = s.rt.Namespace(t, in.Name); e != nil {
				return fail(e)
			}
		}
	}
	var obj unstructured.Unstructured
	if e = kubejson.Unmarshal(p.Spec, &obj.Object); e != nil || obj.Object == nil {
		return fail(core.Invalid("profile contains invalid Kubernetes JSON"))
	}
	if metadata, exists := obj.Object["metadata"]; exists {
		if _, ok := metadata.(map[string]any); !ok {
			return fail(core.Invalid("profile metadata must be an object"))
		}
	}
	obj.SetName(in.Name)
	obj.SetNamespace(ns)
	obj.SetKind(d.kind)
	obj.SetAPIVersion(d.gvr.GroupVersion().String())
	delete(obj.Object, "status")
	for _, key := range []string{"generateName", "uid", "resourceVersion", "generation", "creationTimestamp", "deletionTimestamp", "deletionGracePeriodSeconds", "managedFields", "selfLink"} {
		unstructured.RemoveNestedField(obj.Object, "metadata", key)
	}
	if in.Replicas != nil && kind != "deployment" && kind != "statefulset" {
		return fail(core.Invalid("replicas is only supported for Deployment and StatefulSet"))
	}
	if kind == "deployment" || kind == "statefulset" {
		count, exists, e := unstructured.NestedInt64(obj.Object, "spec", "replicas")
		if e != nil {
			return fail(core.Invalid("profile replicas must be an integer"))
		}
		if !exists {
			count = 1
		}
		if in.Replicas != nil {
			count = int64(*in.Replicas)
		}
		if count < 0 || count > 10000 || p.MinReplicas != nil && count < int64(*p.MinReplicas) || p.MaxReplicas != nil && count > int64(*p.MaxReplicas) {
			return fail(core.Invalid("replicas is outside profile limits"))
		}
		if e = unstructured.SetNestedField(obj.Object, count, "spec", "replicas"); e != nil {
			return fail(core.Invalid("profile spec must be an object"))
		}
	}
	return &obj, d, ns, nil
}

func (s *service) handleDelete(ctx context.Context, in resourceDeleteInput) (core.Result[core.MutationResult], error) {
	if e := s.rt.Authorize("k8s_resource_delete", in.Cluster); e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		if !mutableProfileKinds[in.Kind] && in.Kind != "pod" && in.Kind != "replicaset" {
			return core.MutationPlan{}, core.Invalid("resource kind is not deletable")
		}
		if in.UID == "" || in.ResourceVersion == "" {
			return core.MutationPlan{}, core.Invalid("uid and resource_version are required")
		}
		d, ns, e := s.mutationResource(mutationTarget{Cluster: in.Cluster, Namespace: in.Namespace, Name: in.Name, ResourceVersion: in.ResourceVersion, UID: in.UID}, in.Kind)
		if e != nil {
			return core.MutationPlan{}, e
		}
		if strings.EqualFold(in.Kind, "namespace") {
			t, te := s.rt.Target(in.Cluster)
			if te != nil {
				return core.MutationPlan{}, te
			}
			if _, te = s.rt.Namespace(t, in.Name); te != nil {
				return core.MutationPlan{}, te
			}
		}
		r, e := s.resource(ctx, in.Cluster, d, ns)
		if e != nil {
			return core.MutationPlan{}, e
		}
		u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
		if e != nil {
			return core.MutationPlan{}, kubeError(e)
		}
		if e = checkCurrent(u, in.ResourceVersion, in.UID); e != nil {
			return core.MutationPlan{}, e
		}
		return core.MutationPlan{Resource: in.Kind + "/" + in.Name, ConcurrencyProtection: "uid,resourceVersion", Private: in}, nil
	}
	apply := func(ctx context.Context, p core.MutationPlan) (core.MutationResult, string, error) {
		x := p.Private.(resourceDeleteInput)
		if e := s.delete(ctx, mutationTarget{Cluster: x.Cluster, Namespace: x.Namespace, Name: x.Name, UID: x.UID, ResourceVersion: x.ResourceVersion}, x.Kind); e != nil {
			return core.MutationResult{}, "", e
		}
		return core.MutationResult{Status: "succeeded", Resource: p.Resource}, "", nil
	}
	return core.RunMutation(ctx, s.rt, "k8s_resource_delete", in.Cluster, in.MutationInput, in, prepare, apply)
}

func (s *service) handleCordon(ctx context.Context, in nodeMutationInput) (core.Result[core.MutationResult], error) {
	return s.handleNode(ctx, in, true)
}
func (s *service) handleUncordon(ctx context.Context, in nodeMutationInput) (core.Result[core.MutationResult], error) {
	return s.handleNode(ctx, in, false)
}
func (s *service) handleNode(ctx context.Context, in nodeMutationInput, cordon bool) (core.Result[core.MutationResult], error) {
	op := "k8s_node_uncordon"
	if cordon {
		op = "k8s_node_cordon"
	}
	if e := s.rt.Authorize(op, in.Cluster); e != nil {
		return core.Result[core.MutationResult]{}, e
	}
	return core.RunMutation(ctx, s.rt, op, in.Cluster, in.MutationInput, in, func(ctx context.Context) (core.MutationPlan, error) {
		t, e := s.rt.Target(in.Cluster)
		if e != nil {
			return core.MutationPlan{}, e
		}
		if !t.AllowClusterScoped {
			return core.MutationPlan{}, core.Error("scope_denied", "cluster-scoped mutations are disabled")
		}
		if in.ResourceVersion == "" {
			return core.MutationPlan{}, core.Invalid("resource_version is required")
		}
		if e = validName(in.Node); e != nil {
			return core.MutationPlan{}, e
		}
		d := kinds["node"]
		r, e := s.resource(ctx, in.Cluster, d, "")
		if e != nil {
			return core.MutationPlan{}, e
		}
		u, e := r.Get(ctx, in.Node, metav1.GetOptions{})
		if e != nil {
			return core.MutationPlan{}, kubeError(e)
		}
		if e = checkCurrent(u, in.ResourceVersion, ""); e != nil {
			return core.MutationPlan{}, e
		}
		return core.MutationPlan{Resource: "Node/" + in.Node, Changes: []core.Change{{Field: "spec.unschedulable", Before: fmt.Sprint(nodeUnschedulable(u)), After: fmt.Sprint(cordon)}}, ConcurrencyProtection: "resourceVersion", Private: NodeCordonInput{Cluster: in.Cluster, Name: in.Node, ResourceVersion: in.ResourceVersion, Unschedulable: cordon}}, nil
	}, func(ctx context.Context, p core.MutationPlan) (core.MutationResult, string, error) {
		v, e := s.nodeCordon(ctx, p.Private.(NodeCordonInput))
		if e != nil {
			return core.MutationResult{}, "", e
		}
		return mutationOutput("", v, nil), "", nil
	})
}
func (s *service) handleStatus(ctx context.Context, in operationStatusInput) (core.Result[core.MutationResult], error) {
	return s.rt.OperationStatus(ctx, "kubernetes", in.Cluster, in.OperationID, nil)
}

func nodeUnschedulable(u *unstructured.Unstructured) bool {
	v, _, _ := unstructured.NestedBool(u.Object, "spec", "unschedulable")
	return v
}
