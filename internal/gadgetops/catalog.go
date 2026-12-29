// Package gadgetops exposes reviewed, bounded Inspektor Gadget operations.
package gadgetops

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/apimachinery/pkg/api/validate/content"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
)

type TargetInput struct {
	Cluster string `json:"cluster"`
}
type CaptureInput struct {
	core.MutationInput
	core.RecordLimit
	Cluster         string            `json:"cluster"`
	GadgetName      string            `json:"gadget_name"`
	Namespace       string            `json:"namespace,omitempty"`
	Pod             string            `json:"pod,omitempty"`
	Container       string            `json:"container,omitempty"`
	Node            string            `json:"node,omitempty"`
	Labels          []core.LabelMatch `json:"labels,omitempty"`
	DurationSeconds int               `json:"duration_seconds,omitempty"`
}
type SessionInput struct {
	Cluster   string `json:"cluster"`
	SessionID string `json:"session_id"`
}
type StopInput struct {
	core.MutationInput
	SessionInput
}
type ExtensionInput struct {
	core.MutationInput
	TargetInput
}
type OperationInput struct {
	Cluster     string `json:"cluster"`
	OperationID string `json:"operation_id"`
}

type GadgetDefinition struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	NodeScoped  bool   `json:"node_scoped"`
	image       string
}

func gadgetCatalog() []GadgetDefinition {
	return []GadgetDefinition{
		{"observe_dns", "DNS queries and responses", false, "trace_dns"},
		{"observe_tcp", "TCP connection events", false, "trace_tcp"},
		{"observe_file_open", "File open metadata without file contents", false, "trace_open"},
		{"observe_process_execution", "Process metadata without command arguments", false, "trace_exec"},
		{"observe_signal", "Signals delivered to processes", false, "trace_signal"},
		{"observe_system_calls", "System call metadata without argument contents", false, "traceloop"},
		{"top_file", "File IO counters", false, "top_file"},
		{"top_tcp", "TCP traffic counters", false, "top_tcp"},
		{"top_blockio", "Node block IO counters; requires explicit node observation and admin", true, "top_blockio"},
		{"profile_blockio", "Node block IO latency histogram; requires explicit node observation and admin", true, "profile_blockio"},
		{"tcpdump", "Packet header summary without packet payload", false, "tcpdump"},
	}
}

func prepareSpec(rt *core.Runtime, in *CaptureInput, background bool) (core.ClusterTarget, CaptureSpec, int, error) {
	t, err := rt.Target(in.Cluster)
	if err != nil {
		return t, CaptureSpec{}, 0, err
	}
	if t.Gadget == nil {
		return t, CaptureSpec{}, 0, core.Error("scope_denied", "Gadget observation is not enabled for this target")
	}
	if t.KubernetesMode() == "disabled" {
		return t, CaptureSpec{}, 0, core.Error("capability_unavailable", "Kubernetes access is disabled for this target")
	}
	var definition *GadgetDefinition
	for _, g := range gadgetCatalog() {
		if g.Name == in.GadgetName {
			definition = &g
			break
		}
	}
	if definition == nil {
		return t, CaptureSpec{}, 0, core.Invalid("unknown gadget_name")
	}
	for _, n := range []string{in.Pod, in.Container, in.Node} {
		if n != "" && len(validation.IsDNS1123Subdomain(n)) != 0 {
			return t, CaptureSpec{}, 0, core.Invalid("invalid pod, container, or node name")
		}
	}
	if in.Container != "" && in.Pod == "" {
		return t, CaptureSpec{}, 0, core.Invalid("container requires pod")
	}
	if definition.NodeScoped {
		if !t.AllowClusterScoped || !t.Gadget.AllowNodeObservation {
			return t, CaptureSpec{}, 0, core.Error("scope_denied", "node observation requires explicit target authorization")
		}
		if err = rt.RequireTargetAccess(in.Cluster, "admin"); err != nil {
			return t, CaptureSpec{}, 0, err
		}
		if in.Node == "" || in.Namespace != "" || in.Pod != "" || in.Container != "" || len(in.Labels) != 0 {
			return t, CaptureSpec{}, 0, core.Invalid("node-scoped gadgets require node and cannot use workload scope")
		}
	} else {
		in.Namespace, err = rt.Namespace(t, in.Namespace)
		if err != nil {
			return t, CaptureSpec{}, 0, err
		}
	}
	limit, err := in.Limit()
	if err != nil {
		return t, CaptureSpec{}, 0, err
	}
	maximum, def := 30, 10
	if background {
		maximum, def = 300, 60
	}
	if in.DurationSeconds == 0 {
		in.DurationSeconds = def
	}
	if in.DurationSeconds < 1 || in.DurationSeconds > maximum {
		return t, CaptureSpec{}, 0, core.Invalid("duration_seconds must be 1..%d", maximum)
	}
	in.Labels = slices.Clone(in.Labels)
	selector, err := captureSelector(in.Labels)
	if err != nil {
		return t, CaptureSpec{}, 0, err
	}
	params := map[string]string{
		"operator.KubeManager.all-namespaces": "false",
		"operator.KubeManager.namespace":      in.Namespace,
	}
	if definition.NodeScoped {
		params["operator.KubeManager.all-namespaces"] = "true"
	}
	if in.Pod != "" {
		params["operator.KubeManager.podname"] = in.Pod
	}
	if in.Container != "" {
		params["operator.KubeManager.containername"] = in.Container
	}
	if selector != "" {
		params["operator.KubeManager.selector"] = selector
	}
	if strings.HasPrefix(in.GadgetName, "top_") {
		params["operator.limiter.max-entries"] = "20"
		params["operator.oci.ebpf.map-fetch-interval"] = "1s"
		switch in.GadgetName {
		case "top_file":
			params["operator.sort.sort"] = "-wbytes_raw"
		case "top_tcp":
			params["operator.sort.sort"] = "-sent_raw,-received_raw"
		case "top_blockio":
			params["operator.sort.sort"] = "-bytes"
		}
	}
	if in.GadgetName == "tcpdump" {
		params["operator.oci.ebpf.snaplen"] = "96"
	}
	if in.GadgetName == "observe_system_calls" {
		params["operator.oci.wasm.syscall-filters"] = ""
	}
	return t, CaptureSpec{RuntimeNamespace: t.Gadget.RuntimeNamespace, Namespace: in.Namespace, Pod: in.Pod, Container: in.Container, Node: in.Node, Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/" + definition.image + ":" + t.Gadget.ImageVersion, Params: params, Duration: time.Duration(in.DurationSeconds) * time.Second}, limit, nil
}

func captureSelector(in []core.LabelMatch) (string, error) {
	if len(in) > 16 {
		return "", core.Invalid("at most 16 label matches are allowed")
	}
	values := labels.Set{}
	for _, label := range in {
		if len(content.IsLabelKey(label.Key)) != 0 || len(content.IsLabelValue(label.Value)) != 0 {
			return "", core.Invalid("invalid label match")
		}
		if _, exists := values[label.Key]; exists {
			return "", core.Invalid("duplicate label key")
		}
		values[label.Key] = label.Value
	}
	// Canonicalize the caller-owned slice for stable idempotency hashes.
	sort.Slice(in, func(i, j int) bool { return in[i].Key < in[j].Key })
	return values.String(), nil
}
