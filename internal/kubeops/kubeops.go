// Package kubeops exposes fixed Kubernetes diagnostic operations, never commands.
package kubeops

import (
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validate/content"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type resourcesInput struct {
	Cluster    string            `json:"cluster"`
	Kind       string            `json:"kind"`
	Namespaces []string          `json:"namespaces,omitempty"`
	Labels     []core.LabelMatch `json:"labels,omitempty"`
	core.Pagination
}
type resourceGetInput struct {
	Cluster   string `json:"cluster"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}
type ObjectReference struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}
type eventsInput struct {
	Cluster        string           `json:"cluster"`
	Namespace      string           `json:"namespace,omitempty"`
	InvolvedObject *ObjectReference `json:"involved_object,omitempty"`
	EventType      string           `json:"event_type,omitempty"`
	core.TimeRange
	core.Pagination
}
type logsInput struct {
	Cluster   string `json:"cluster"`
	Namespace string `json:"namespace,omitempty"`
	Pod       string `json:"pod"`
	Container string `json:"container,omitempty"`
	Previous  bool   `json:"previous,omitempty"`
	SinceTime string `json:"since_time,omitempty"`
	TailLines int    `json:"tail_lines,omitempty"`
}
type metricsInput struct {
	Cluster   string `json:"cluster"`
	Resource  string `json:"resource"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	core.Pagination
}
type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}
type ResourceView struct {
	Kind              string            `json:"kind"`
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace,omitempty"`
	UID               string            `json:"uid,omitempty"`
	ResourceVersion   string            `json:"resource_version,omitempty"`
	Phase             string            `json:"phase,omitempty"`
	Ready             *int64            `json:"ready,omitempty"`
	Desired           *int64            `json:"desired,omitempty"`
	Images            []string          `json:"images,omitempty"`
	Containers        []ContainerView   `json:"containers,omitempty"`
	InitContainers    []ContainerView   `json:"init_containers,omitempty"`
	Owners            []OwnerView       `json:"owners,omitempty"`
	Conditions        []Condition       `json:"conditions,omitempty"`
	ServiceType       string            `json:"service_type,omitempty"`
	ClusterIP         string            `json:"cluster_ip,omitempty"`
	Volume            string            `json:"volume,omitempty"`
	Selector          map[string]string `json:"selector,omitempty"`
	ProjectionPartial bool              `json:"projection_partial,omitempty"`
}
type ContainerView struct {
	Name                   string `json:"name"`
	Image                  string `json:"image,omitempty"`
	Ready                  *bool  `json:"ready,omitempty"`
	RestartCount           *int32 `json:"restart_count,omitempty"`
	WaitingReason          string `json:"waiting_reason,omitempty"`
	WaitingMessage         string `json:"waiting_message,omitempty"`
	LastTerminatedReason   string `json:"last_terminated_reason,omitempty"`
	LastTerminatedExitCode *int32 `json:"last_terminated_exit_code,omitempty"`
}
type OwnerView struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}
type EventView struct {
	Name          string          `json:"name"`
	Namespace     string          `json:"namespace"`
	Type          string          `json:"type"`
	Reason        string          `json:"reason,omitempty"`
	Message       string          `json:"message,omitempty"`
	LastTimestamp time.Time       `json:"last_timestamp"`
	Object        ObjectReference `json:"involved_object"`
}
type LogsResult struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}
type MetricContainer struct {
	Name   string `json:"name"`
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
}
type MetricItem struct {
	Name       string            `json:"name"`
	Namespace  string            `json:"namespace,omitempty"`
	Timestamp  string            `json:"timestamp"`
	Window     string            `json:"window"`
	CPU        string            `json:"cpu,omitempty"`
	Memory     string            `json:"memory,omitempty"`
	Containers []MetricContainer `json:"containers,omitempty"`
}
type descriptor struct {
	gvr        schema.GroupVersionResource
	kind       string
	namespaced bool
}

var kinds = map[string]descriptor{
	"pod":                   {schema.GroupVersionResource{Group: "", Version: "v1", Resource: "pods"}, "Pod", true},
	"service":               {schema.GroupVersionResource{Group: "", Version: "v1", Resource: "services"}, "Service", true},
	"node":                  {schema.GroupVersionResource{Group: "", Version: "v1", Resource: "nodes"}, "Node", false},
	"namespace":             {schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}, "Namespace", false},
	"persistentvolume":      {schema.GroupVersionResource{Group: "", Version: "v1", Resource: "persistentvolumes"}, "PersistentVolume", false},
	"persistentvolumeclaim": {schema.GroupVersionResource{Group: "", Version: "v1", Resource: "persistentvolumeclaims"}, "PersistentVolumeClaim", true},
	"deployment":            {schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, "Deployment", true},
	"statefulset":           {schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}, "StatefulSet", true},
	"daemonset":             {schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}, "DaemonSet", true},
	"replicaset":            {schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}, "ReplicaSet", true},
	"job":                   {schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}, "Job", true},
	"cronjob":               {schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}, "CronJob", true},
	"endpointslice":         {schema.GroupVersionResource{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}, "EndpointSlice", true},
	"ingress":               {schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}, "Ingress", true},
}

type clients struct {
	dynamic dynamic.Interface
	typed   kubernetes.Interface
	err     error
}
type service struct {
	rt      *core.Runtime
	clients map[string]clients
	resolve func(context.Context, core.ClusterTarget) (*rest.Config, error)
}

func kubeError(err error) error {
	if err == nil {
		return nil
	}
	var safe *core.ToolError
	if errors.As(err, &safe) {
		return safe
	}
	switch {
	case apierrors.IsConflict(err):
		return core.Error("conflict", "Kubernetes resource changed")
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return core.Error("upstream_rejected", "Kubernetes rejected the resource change")
	case apierrors.IsNotFound(err):
		return core.Error("not_found", "Kubernetes resource was not found")
	case apierrors.IsForbidden(err):
		return core.Error("upstream_forbidden", "Kubernetes authorization denied")
	case apierrors.IsUnauthorized(err):
		return core.Error("upstream_unauthorized", "Kubernetes authentication failed")
	case apierrors.IsTooManyRequests(err):
		return core.Error("rate_limited", "Kubernetes API rate limit exceeded")
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return core.Error("upstream_unavailable", "Kubernetes API timed out")
	default:
		return core.Error("upstream_unavailable", "Kubernetes API request failed")
	}
}

func Register(s *mcp.Server, rt *core.Runtime) error {
	return RegisterWithConnections(s, rt, nil)
}

// RegisterWithConnections installs a private AKS connection resolver. No connection
// is fetched until a scoped operation needs Kubernetes access.
func RegisterWithConnections(s *mcp.Server, rt *core.Runtime, resolve func(context.Context, core.ClusterTarget) (*rest.Config, error)) error {
	svc := &service{rt: rt, clients: make(map[string]clients), resolve: resolve}
	if !rt.Enabled("kubernetes") {
		return nil
	}
	cfg := rt.Settings()
	for alias, target := range cfg.Clusters {
		c := clients{err: core.Error("capability_unavailable", "cluster has no Kubernetes binding")}
		if target.KubernetesMode() == "kubeconfig" {
			rules := clientcmd.NewDefaultClientConfigLoadingRules()
			if cfg.Kubeconfig != "" {
				rules.ExplicitPath = cfg.Kubeconfig
			}
			config, e := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: target.KubeContext}).ClientConfig()
			if e == nil {
				c, e = makeClients(config, cfg.TimeoutSeconds)
			}
			if e != nil {
				c.err = core.Error("capability_unavailable", "configured Kubernetes context is unavailable")
			} else {
				c.err = nil
			}
		}
		svc.clients[alias] = c
	}
	if e := core.Register(s, rt, "k8s_resources_list", "kubernetes", "List projected resource status in authorized namespaces.", withConnections(svc.list)); e != nil {
		return e
	}
	if e := core.Register(s, rt, "k8s_resource_get", "kubernetes", "Read one projected resource status.", withConnections(svc.get)); e != nil {
		return e
	}
	if e := core.Register(s, rt, "k8s_events_list", "kubernetes", "Read bounded events within a namespace and time range.", withConnections(svc.events)); e != nil {
		return e
	}
	if e := core.Register(s, rt, "k8s_pod_logs_get", "kubernetes", "Read bounded logs from one Pod container.", withConnections(svc.logs)); e != nil {
		return e
	}
	if e := core.Register(s, rt, "k8s_metrics_get", "kubernetes", "Read current CPU and memory usage from the Metrics API.", withConnections(svc.metrics)); e != nil {
		return e
	}
	return svc.registerMutationHandlers(s)
}
func validName(s string) error {
	if s == "" || len(validation.IsDNS1123Subdomain(s)) != 0 {
		return core.Invalid("invalid Kubernetes resource name")
	}
	return nil
}
func selector(ls []core.LabelMatch) (string, error) {
	if len(ls) > 16 {
		return "", core.Invalid("too many labels")
	}
	m := labels.Set{}
	for _, p := range ls {
		if len(content.IsLabelKey(p.Key)) != 0 || len(content.IsLabelValue(p.Value)) != 0 {
			return "", core.Invalid("invalid label match")
		}
		if _, ok := m[p.Key]; ok {
			return "", core.Invalid("duplicate label key")
		}
		m[p.Key] = p.Value
	}
	return labels.SelectorFromSet(m).String(), nil
}
func (s *service) resource(ctx context.Context, alias string, d descriptor, namespace string) (dynamic.ResourceInterface, error) {
	c, err := s.connection(ctx, alias)
	if err != nil {
		return nil, err
	}
	r := c.dynamic.Resource(d.gvr)
	if d.namespaced {
		return r.Namespace(namespace), nil
	}
	return r, nil
}
func (s *service) scope(alias, kind string, ns []string) (descriptor, []string, error) {
	t, e := s.rt.Target(alias)
	if e != nil {
		return descriptor{}, nil, e
	}
	d, ok := kinds[kind]
	if !ok {
		return d, nil, core.Invalid("unsupported resource kind")
	}
	if !d.namespaced {
		if len(ns) != 0 {
			return d, nil, core.Invalid("cluster-scoped resources reject namespaces")
		}
		if !t.AllowClusterScoped {
			return d, nil, core.Error("scope_denied", "cluster-scoped reads are disabled")
		}
		return d, []string{""}, nil
	}
	allowed, e := s.rt.Namespaces(t, ns)
	return d, allowed, e
}
func optionalNS(ns string) []string {
	if ns == "" {
		return nil
	}
	return []string{ns}
}
func (s *service) list(ctx context.Context, in resourcesInput) (core.Result[core.Page[ResourceView]], error) {
	d, nss, e := s.scope(in.Cluster, in.Kind, in.Namespaces)
	if e != nil {
		return core.Result[core.Page[ResourceView]]{}, e
	}
	sel, e := selector(in.Labels)
	if e != nil {
		return core.Result[core.Page[ResourceView]]{}, e
	}
	if _, e = in.Size(); e != nil {
		return core.Result[core.Page[ResourceView]]{}, e
	}
	out := []ResourceView{}
	inventoryPartial := false
	if in.Cursor == "" {
		for nsIndex, ns := range nss {
			r, e := s.resource(ctx, in.Cluster, d, ns)
			if e != nil {
				return core.Result[core.Page[ResourceView]]{}, e
			}
			cont := ""
			for {
				list, le := r.List(ctx, metav1.ListOptions{Limit: 1000, Continue: cont, LabelSelector: sel})
				if le != nil {
					return core.Result[core.Page[ResourceView]]{}, kubeError(le)
				}
				for _, u := range list.Items {
					if len(out) >= 1000 {
						inventoryPartial = true
						break
					}
					view := project(u, d.kind)
					out = append(out, view)
				}
				if inventoryPartial {
					break
				}
				if list.GetContinue() != "" {
					if len(out) >= 1000 {
						inventoryPartial = true
						break
					}
					cont = list.GetContinue()
					continue
				}
				break
			}
			if inventoryPartial || len(out) >= 1000 {
				if nsIndex < len(nss)-1 {
					inventoryPartial = true
				}
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Namespace+"/"+out[i].Name < out[j].Namespace+"/"+out[j].Name })
	p, e := core.Paginate(ctx, s.rt, in.Pagination, in, out, inventoryPartial)
	res := core.Success(p)
	res.Partial = p.Partial
	for _, item := range p.Items {
		if item.ProjectionPartial {
			res.Partial = true
			res.Warnings = append(res.Warnings, core.Warning{Code: "projection_truncated", Message: "Some resource fields exceeded the bounded projection"})
			break
		}
	}
	if p.Partial {
		res.Partial = true
		res.Warnings = append(res.Warnings, core.Warning{Code: "inventory_truncated", Message: "Inventory exceeds the collection budget; narrow namespaces or labels"})
	}
	return res, e
}
func (s *service) get(ctx context.Context, in resourceGetInput) (core.Result[ResourceView], error) {
	d, nss, e := s.scope(in.Cluster, in.Kind, optionalNS(in.Namespace))
	if e != nil {
		return core.Result[ResourceView]{}, e
	}
	if e = validName(in.Name); e != nil {
		return core.Result[ResourceView]{}, e
	}
	r, e := s.resource(ctx, in.Cluster, d, nss[0])
	if e != nil {
		return core.Result[ResourceView]{}, e
	}
	u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
	if e != nil {
		return core.Result[ResourceView]{}, kubeError(e)
	}
	view := project(*u, d.kind)
	result := core.Success(view)
	if view.ProjectionPartial {
		result.Partial = true
		result.Warnings = append(result.Warnings, core.Warning{Code: "projection_truncated", Message: "Some resource fields exceeded the bounded projection; inspect the resource in Kubernetes directly if needed"})
	}
	return result, nil
}
func text(u map[string]any, path ...string) string {
	v, _, _ := unstructured.NestedString(u, path...)
	return v
}
func number(u map[string]any, path ...string) int64 {
	v, _, _ := unstructured.NestedInt64(u, path...)
	return v
}
func pointer[T any](v T) *T { return &v }
func boundedInt32(v int64) (*int32, bool) {
	if v < math.MinInt32 || v > math.MaxInt32 {
		return nil, false
	}
	n := int32(v)
	return &n, true
}
func project(u unstructured.Unstructured, kind string) ResourceView {
	v := ResourceView{Kind: kind, Name: u.GetName(), Namespace: u.GetNamespace(), UID: string(u.GetUID()), ResourceVersion: u.GetResourceVersion(), Phase: text(u.Object, "status", "phase")}
	if n, ok, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas"); ok {
		v.Ready = pointer(n)
	}
	if n, ok, _ := unstructured.NestedInt64(u.Object, "spec", "replicas"); ok {
		v.Desired = pointer(n)
	}
	if kind == "DaemonSet" {
		if n, ok, _ := unstructured.NestedInt64(u.Object, "status", "numberReady"); ok {
			v.Ready = pointer(n)
		}
		if n, ok, _ := unstructured.NestedInt64(u.Object, "status", "desiredNumberScheduled"); ok {
			v.Desired = pointer(n)
		}
	}
	if v.Ready == nil && (kind == "Deployment" || kind == "StatefulSet" || kind == "DaemonSet" || kind == "ReplicaSet") {
		z := int64(0)
		v.Ready = &z
	}
	if v.Desired == nil {
		switch kind {
		case "Deployment", "StatefulSet", "ReplicaSet":
			v.Desired = pointer(int64(1))
		case "DaemonSet":
			v.Desired = pointer(int64(0))
		}
	}
	conditions, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, item := range conditions {
		if len(v.Conditions) >= 64 {
			v.ProjectionPartial = true
			break
		}
		if c, ok := item.(map[string]any); ok {
			v.Conditions = append(v.Conditions, Condition{boundedString(text(c, "type"), &v.ProjectionPartial), boundedString(text(c, "status"), &v.ProjectionPartial), boundedString(text(c, "reason"), &v.ProjectionPartial), boundedString(text(c, "message"), &v.ProjectionPartial)})
		}
	}
	containerPath := []string{"spec", "containers"}
	initPath := []string{"spec", "initContainers"}
	if kind != "Pod" {
		containerPath = []string{"spec", "template", "spec", "containers"}
		initPath = []string{"spec", "template", "spec", "initContainers"}
	}
	if kind == "CronJob" {
		containerPath = []string{"spec", "jobTemplate", "spec", "template", "spec", "containers"}
		initPath = []string{"spec", "jobTemplate", "spec", "template", "spec", "initContainers"}
	}
	v.Containers = projectContainers(u.Object, &v.ProjectionPartial, containerPath...)
	v.InitContainers = projectContainers(u.Object, &v.ProjectionPartial, initPath...)
	if kind == "Pod" {
		enrichContainerStatus(u.Object, "containerStatuses", &v.Containers, &v.ProjectionPartial)
		enrichContainerStatus(u.Object, "initContainerStatuses", &v.InitContainers, &v.ProjectionPartial)
	}
	for _, c := range append(append([]ContainerView{}, v.Containers...), v.InitContainers...) {
		if c.Image != "" {
			v.Images = append(v.Images, c.Image)
		}
	}
	owners, _, _ := unstructured.NestedSlice(u.Object, "metadata", "ownerReferences")
	for _, item := range owners {
		if len(v.Owners) >= 64 {
			v.ProjectionPartial = true
			break
		}
		if m, ok := item.(map[string]any); ok {
			k, n := boundedString(text(m, "kind"), &v.ProjectionPartial), boundedString(text(m, "name"), &v.ProjectionPartial)
			if k != "" && n != "" {
				v.Owners = append(v.Owners, OwnerView{Kind: k, Name: n})
			}
		}
	}
	if labels, ok, _ := unstructured.NestedStringMap(u.Object, "spec", "selector", "matchLabels"); ok {
		v.Selector = boundedStringMap(labels, &v.ProjectionPartial)
	}
	if expressions, _, _ := unstructured.NestedSlice(u.Object, "spec", "selector", "matchExpressions"); len(expressions) > 0 {
		v.ProjectionPartial = true
	}
	if kind == "Service" {
		if labels, ok, _ := unstructured.NestedStringMap(u.Object, "spec", "selector"); ok {
			v.Selector = boundedStringMap(labels, &v.ProjectionPartial)
		}
		v.ServiceType = text(u.Object, "spec", "type")
		v.ClusterIP = text(u.Object, "spec", "clusterIP")
	}
	if kind == "PersistentVolumeClaim" {
		v.Volume = text(u.Object, "spec", "volumeName")
	}
	return v
}
func boundedString(s string, partial *bool) string {
	if len(s) > 4096 {
		*partial = true
		n := 4096
		for n > 0 && !utf8.ValidString(s[:n]) {
			n--
		}
		return s[:n]
	}
	return s
}
func boundedStringMap(in map[string]string, partial *bool) map[string]string {
	out := map[string]string{}
	keys := make([]string, 0, len(in))
	for key := range in {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := in[k]
		if len(out) >= 64 {
			*partial = true
			break
		}
		if len(k) > 253 {
			*partial = true
			continue
		}
		out[k] = boundedString(v, partial)
	}
	return out
}
func projectContainers(obj map[string]any, partial *bool, path ...string) []ContainerView {
	items, _, _ := unstructured.NestedSlice(obj, path...)
	out := make([]ContainerView, 0, min(len(items), 64))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		c := ContainerView{Name: boundedString(text(m, "name"), partial), Image: boundedString(text(m, "image"), partial)}
		if c.Name == "" {
			continue
		}
		if len(out) >= 64 {
			*partial = true
			break
		}
		out = append(out, c)
	}
	return out
}
func enrichContainerStatus(obj map[string]any, field string, containers *[]ContainerView, partial *bool) {
	items, _, _ := unstructured.NestedSlice(obj, "status", field)
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := text(m, "name")
		for i := range *containers {
			if (*containers)[i].Name != name {
				continue
			}
			if ready, ok, _ := unstructured.NestedBool(m, "ready"); ok {
				(*containers)[i].Ready = pointer(ready)
			}
			if n, ok, _ := unstructured.NestedInt64(m, "restartCount"); ok {
				if value, valid := boundedInt32(n); valid {
					(*containers)[i].RestartCount = value
				} else {
					*partial = true
				}
			}
			if state, ok, _ := unstructured.NestedMap(m, "state", "waiting"); ok {
				(*containers)[i].WaitingReason = boundedString(text(state, "reason"), partial)
				(*containers)[i].WaitingMessage = boundedString(text(state, "message"), partial)
			}
			if state, ok, _ := unstructured.NestedMap(m, "lastState", "terminated"); ok {
				(*containers)[i].LastTerminatedReason = boundedString(text(state, "reason"), partial)
				if n, ok, _ := unstructured.NestedInt64(state, "exitCode"); ok {
					if value, valid := boundedInt32(n); valid {
						(*containers)[i].LastTerminatedExitCode = value
					} else {
						*partial = true
					}
				}
			}
		}
	}
}
func (s *service) events(ctx context.Context, in eventsInput) (core.Result[core.Page[EventView]], error) {
	t, e := s.rt.Target(in.Cluster)
	if e != nil {
		return core.Result[core.Page[EventView]]{}, e
	}
	ns, e := s.rt.Namespace(t, in.Namespace)
	if e != nil {
		return core.Result[core.Page[EventView]]{}, e
	}
	start, end, e := in.Resolve()
	if e != nil {
		return core.Result[core.Page[EventView]]{}, e
	}
	if _, e = in.Size(); e != nil {
		return core.Result[core.Page[EventView]]{}, e
	}
	selectFields := fields.Set{}
	if in.EventType != "" {
		if !slices.Contains([]string{"Normal", "Warning"}, in.EventType) {
			return core.Result[core.Page[EventView]]{}, core.Invalid("invalid event type")
		}
		selectFields["type"] = in.EventType
	}
	if in.InvolvedObject != nil {
		d, ok := kinds[in.InvolvedObject.Kind]
		if !ok {
			return core.Result[core.Page[EventView]]{}, core.Invalid("unsupported involved object")
		}
		if e = validName(in.InvolvedObject.Name); e != nil {
			return core.Result[core.Page[EventView]]{}, e
		}
		selectFields["involvedObject.name"] = in.InvolvedObject.Name
		selectFields["involvedObject.kind"] = d.kind
	}
	out := []EventView{}
	partial := false
	if in.Cursor == "" {
		c, err := s.connection(ctx, in.Cluster)
		if err != nil {
			return core.Result[core.Page[EventView]]{}, err
		}
		cont := ""
		for {
			list, le := c.typed.CoreV1().Events(ns).List(ctx, metav1.ListOptions{Limit: 1000, Continue: cont, FieldSelector: selectFields.AsSelector().String()})
			if le != nil {
				return core.Result[core.Page[EventView]]{}, kubeError(le)
			}
			for _, v := range list.Items {
				if len(out) >= 1000 {
					partial = true
					break
				}
				stamp := v.LastTimestamp.Time
				if stamp.IsZero() {
					stamp = v.EventTime.Time
				}
				if v.Series != nil && !v.Series.LastObservedTime.IsZero() {
					stamp = v.Series.LastObservedTime.Time
				}
				if stamp.IsZero() {
					stamp = v.CreationTimestamp.Time
				}
				if stamp.Before(start) || stamp.After(end) {
					continue
				}
				out = append(out, EventView{v.Name, v.Namespace, v.Type, v.Reason, v.Message, stamp, ObjectReference{v.InvolvedObject.Kind, v.InvolvedObject.Name}})
			}
			if len(out) >= 1000 && list.Continue != "" {
				partial = true
			}
			if partial || list.Continue == "" {
				break
			}
			cont = list.Continue
		}
		sort.Slice(out, func(i, j int) bool { return out[i].LastTimestamp.After(out[j].LastTimestamp) })
	}
	p, e := core.Paginate(ctx, s.rt, in.Pagination, in, out, partial)
	res := core.Success(p)
	res.Partial = p.Partial
	if p.Partial {
		res.Warnings = append(res.Warnings, core.Warning{Code: "inventory_truncated", Message: "Events exceed the collection budget; narrow the involved object"})
	}
	return res, e
}
func (s *service) logs(ctx context.Context, in logsInput) (core.Result[LogsResult], error) {
	t, e := s.rt.Target(in.Cluster)
	if e != nil {
		return core.Result[LogsResult]{}, e
	}
	ns, e := s.rt.Namespace(t, in.Namespace)
	if e != nil {
		return core.Result[LogsResult]{}, e
	}
	if e = validName(in.Pod); e != nil {
		return core.Result[LogsResult]{}, e
	}
	tail := in.TailLines
	if tail == 0 {
		tail = 500
	}
	if tail < 1 || tail > 2000 {
		return core.Result[LogsResult]{}, core.Invalid("tail_lines must be 1..2000")
	}
	opts := &corev1.PodLogOptions{Container: in.Container, Previous: in.Previous, TailLines: ptr(int64(tail))}
	if in.SinceTime != "" {
		stamp, e := time.Parse(time.RFC3339, in.SinceTime)
		if e != nil || stamp.After(time.Now()) {
			return core.Result[LogsResult]{}, core.Invalid("invalid since_time")
		}
		opts.SinceTime = &metav1.Time{Time: stamp}
	}
	c, err := s.connection(ctx, in.Cluster)
	if err != nil {
		return core.Result[LogsResult]{}, err
	}
	pod, e := c.typed.CoreV1().Pods(ns).Get(ctx, in.Pod, metav1.GetOptions{})
	if e != nil {
		return core.Result[LogsResult]{}, kubeError(e)
	}
	if opts.Container == "" {
		if len(pod.Spec.Containers) != 1 {
			names := []string{}
			for _, c := range pod.Spec.Containers {
				names = append(names, c.Name)
			}
			return core.Result[LogsResult]{}, core.Error("container_required", "select a container: "+strings.Join(names, ", "))
		}
		opts.Container = pod.Spec.Containers[0].Name
	}
	found := false
	for _, c := range append(pod.Spec.Containers, pod.Spec.InitContainers...) {
		if c.Name == opts.Container {
			found = true
		}
	}
	for _, c := range pod.Spec.EphemeralContainers {
		if c.Name == opts.Container {
			found = true
		}
	}
	if !found {
		return core.Result[LogsResult]{}, core.Invalid("container does not belong to Pod")
	}
	stream, e := c.typed.CoreV1().Pods(ns).GetLogs(in.Pod, opts).Stream(ctx)
	if e != nil {
		return core.Result[LogsResult]{}, kubeError(e)
	}
	defer func() { _ = stream.Close() }()
	// Logs are represented twice in an MCP response (structured JSON and text)
	// and JSON escaping can expand every input byte. Keep a conservative raw
	// cap so core's final wire-budget pass never has to silently rewrite this
	// field and lose the Truncated signal.
	const logsRawLimit = 64 << 10
	b, e := io.ReadAll(io.LimitReader(stream, logsRawLimit+1))
	if e != nil {
		return core.Result[LogsResult]{}, e
	}
	truncated := len(b) > logsRawLimit
	if truncated {
		b = b[:logsRawLimit]
	}
	res := core.Success(LogsResult{in.Pod, opts.Container, strings.ToValidUTF8(string(b), "�"), truncated})
	res.Partial = truncated
	if truncated {
		res.Warnings = append(res.Warnings, core.Warning{Code: "output_truncated", Message: "Log output exceeded the byte budget"})
	}
	return res, nil
}
func (s *service) metrics(ctx context.Context, in metricsInput) (core.Result[core.Page[MetricItem]], error) {
	if in.Resource != "pod" && in.Resource != "node" {
		return core.Result[core.Page[MetricItem]]{}, core.Invalid("resource must be pod or node")
	}
	d, nss, e := s.scope(in.Cluster, in.Resource, optionalNS(in.Namespace))
	if e != nil {
		return core.Result[core.Page[MetricItem]]{}, e
	}
	if in.Name != "" {
		if e = validName(in.Name); e != nil {
			return core.Result[core.Page[MetricItem]]{}, e
		}
	}
	if _, e = in.Size(); e != nil {
		return core.Result[core.Page[MetricItem]]{}, e
	}
	d.gvr = schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: in.Resource + "s"}
	out := []MetricItem{}
	partial := false
	if in.Cursor == "" {
		r, e := s.resource(ctx, in.Cluster, d, nss[0])
		if e != nil {
			return core.Result[core.Page[MetricItem]]{}, e
		}
		objects := []unstructured.Unstructured{}
		if in.Name != "" {
			u, e := r.Get(ctx, in.Name, metav1.GetOptions{})
			if e != nil {
				return core.Result[core.Page[MetricItem]]{}, mapMetricsError(e)
			}
			objects = append(objects, *u)
		} else {
			cont := ""
			for {
				list, le := r.List(ctx, metav1.ListOptions{Limit: 1000, Continue: cont})
				if le != nil {
					return core.Result[core.Page[MetricItem]]{}, mapMetricsError(le)
				}
				for _, item := range list.Items {
					if len(objects) >= 1000 {
						partial = true
						break
					}
					objects = append(objects, item)
				}
				if len(objects) >= 1000 && list.GetContinue() != "" {
					partial = true
				}
				if partial || list.GetContinue() == "" {
					break
				}
				cont = list.GetContinue()
			}
		}
		for _, u := range objects {
			v := MetricItem{Name: u.GetName(), Namespace: u.GetNamespace(), Timestamp: text(u.Object, "timestamp"), Window: text(u.Object, "window"), CPU: text(u.Object, "usage", "cpu"), Memory: text(u.Object, "usage", "memory")}
			containers, _, _ := unstructured.NestedSlice(u.Object, "containers")
			for _, raw := range containers {
				c, ok := raw.(map[string]any)
				if ok {
					v.Containers = append(v.Containers, MetricContainer{text(c, "name"), text(c, "usage", "cpu"), text(c, "usage", "memory")})
				}
			}
			out = append(out, v)
		}
	}
	p, e := core.Paginate(ctx, s.rt, in.Pagination, in, out, partial)
	res := core.Success(p)
	res.Partial = p.Partial
	if p.Partial {
		res.Warnings = append(res.Warnings, core.Warning{Code: "inventory_truncated", Message: "Metrics exceed the collection budget; narrow the query"})
	}
	return res, e
}

func mapMetricsError(err error) error {
	if apierrors.IsNotFound(err) {
		if status, ok := err.(apierrors.APIStatus); ok {
			if details := status.Status().Details; details != nil && details.Name != "" {
				return core.Error("not_found", "Kubernetes resource metrics were not found")
			}
		}
	}
	if apierrors.IsNotFound(err) || apierrors.IsMethodNotSupported(err) {
		return core.Error("capability_unavailable", "Kubernetes Metrics API is unavailable")
	}
	return kubeError(err)
}
func ptr[T any](v T) *T { return &v }
