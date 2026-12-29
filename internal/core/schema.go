package core

import (
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

// Contract enums are enforced by the protocol and independently checked by
// domain handlers. A caller cannot turn a resource kind into an API path.
func operationSchema(s *jsonschema.Schema, name string) {
	// Describe how callers obtain selectors without embedding deployment-specific
	// aliases in every tool. Group compaction shares repeated descriptions.
	for field, description := range map[string]string{
		"cluster":       "Target alias: aks_targets({}).",
		"fleet":         "Fleet alias: aks_targets({\"kind\":\"fleet\"}).",
		"profile":       "Target profiles[].alias from aks_targets; match kind.",
		"image_profile": "This cluster's profiles[].alias with kind=image from aks_targets.",
		"application":   "Alias from this cluster's applications in aks_targets.",
		"subscription":  "Configured subscription alias. Omit for all targets.",
	} {
		if p := s.Properties[field]; p != nil {
			p.Description = description
		}
	}
	enums := map[string][]string{
		"status":        {"preparing", "dispatched", "running", "succeeded", "failed", "unknown"},
		"gadget_name":   {"observe_dns", "observe_tcp", "observe_file_open", "observe_process_execution", "observe_signal", "observe_system_calls", "top_file", "top_tcp", "top_blockio", "profile_blockio", "tcpdump"},
		"metric_target": {"cluster", "nodepool_vmss"},
		"aggregations":  {"Average", "Minimum", "Maximum", "Total", "Count"},
		"interval":      {"PT1M", "PT5M", "PT15M", "PT30M", "PT1H"},
		"health_status": {"Available", "Unavailable", "Degraded", "Unknown"},
		"impact":        {"High", "Medium", "Low"},
		"level":         {"info", "warning", "error"},
		"template":      {"requests", "dependencies", "exceptions", "traces"},
		"event_type":    {"Normal", "Warning"},
		"resource":      {"pod", "node"},
		"resource_type": {"all", "vnet", "subnet", "nsg", "route_table", "load_balancer", "private_endpoint"},
		"kind":          {"pod", "deployment", "statefulset", "daemonset", "replicaset", "job", "cronjob", "service", "endpointslice", "ingress", "node", "namespace", "persistentvolume", "persistentvolumeclaim"},
	}
	if name == "aks_nodepool_scale" {
		if p := s.Properties["count"]; p != nil {
			p.Maximum = fptr(1000)
		}
	}
	if name == "aks_autoscaler_set" {
		for _, key := range []string{"min_count", "max_count"} {
			if p := s.Properties[key]; p != nil {
				p.Maximum = fptr(1000)
			}
		}
	}
	if name == "aks_fleet_member_group_set" {
		if p := s.Properties["group"]; p != nil {
			p.MinLength = ptr(1)
			p.MaxLength = ptr(50)
			p.Pattern = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
		}
	}
	if name == "gadget_run" || name == "gadget_start" {
		if p := s.Properties["duration_seconds"]; p != nil {
			p.Minimum = fptr(1)
			p.Maximum = fptr(300)
			if name == "gadget_run" {
				p.Maximum = fptr(30)
			}
		}
	}
	switch name {
	case "k8s_scale":
		enums["kind"] = []string{"deployment", "statefulset"}
	case "k8s_restart", "k8s_image_set":
		enums["kind"] = []string{"deployment", "statefulset", "daemonset"}
	case "k8s_resource_delete":
		enums["kind"] = []string{"pod", "deployment", "statefulset", "daemonset", "replicaset", "job", "cronjob", "service", "ingress", "persistentvolumeclaim", "namespace"}

	case "aks_advisor_recommendations_list", "aks_advisor_report_get":
		enums["category"] = []string{"Cost", "HighAvailability", "Performance", "Security"}
	case "aks_detectors_list", "aks_detector_category_report_get":
		enums["category"] = []string{"Best Practices", "Cluster and Control Plane Availability and Performance", "Connectivity Issues", "Create/Upgrade/Delete and Scale", "Deprecations", "Identity and Security", "Node Health", "Storage"}
	case "aks_control_plane_logs_get":
		enums["category"] = []string{"kube-apiserver", "kube-audit", "kube-audit-admin", "kube-controller-manager", "kube-scheduler", "cluster-autoscaler", "cloud-controller-manager", "guard", "csi-azuredisk-controller", "csi-azurefile-controller", "csi-snapshot-controller", "fleet-member-agent", "fleet-member-net-controller-manager", "fleet-mcs-controller-manager"}
	}
	var walk func(*jsonschema.Schema)
	walk = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		for field, p := range s.Properties {
			if values, ok := enums[field]; ok {
				dest := p
				if p.Type == "array" || slices.Contains(p.Types, "array") {
					dest = p.Items
				}
				if dest != nil {
					dest.Enum = []any{}
					for _, v := range values {
						dest.Enum = append(dest.Enum, v)
					}
				}
			}
			walk(p)
		}
		for _, d := range s.Defs {
			walk(d)
		}
		walk(s.Items)
	}
	walk(s)
}
