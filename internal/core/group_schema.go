package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

var groupDescriptions = map[string]string{
	"inspektor_gadget_observability": "Manage Inspektor Gadget and bounded eBPF captures on opted-in targets. catalog lists capture types; list_gadgets lists local sessions. Writes require request_id. Capture windows are limited to five minutes.",
	"aks_targets":                    "Discover startup targets and profiles: {} for clusters, kind=fleet for Fleets. Pass data.items[].alias as cluster/fleet. Follow data.next_cursor; omit subscription to see all targets. If still absent, operator setup is required. No cloud scan.",
	"aks_inspect":                    "Inspect AKS cluster, node pool, network, compute or operation history/status.",
	"k8s_inspect":                    "Read scoped Kubernetes resources, events, metrics or operation history/status.",
	"k8s_logs":                       "Read bounded pod container logs in a permitted namespace.",
	"aks_metrics":                    "Read Azure metric namespaces, definitions or values.",
	"aks_monitor":                    "Read resource health, diagnostic settings or control-plane logs.",
	"aks_app_telemetry":              "Query an approved application telemetry template.",
	"aks_advisor":                    "Read Azure Advisor recommendations or a summary report.",
	"aks_detectors":                  "Read AKS detectors and bounded diagnostic reports.",
	"aks_fleet_inspect":              "Inspect configured Fleet resources or operation history/status.",
	"aks_modify":                     "Scale node pools or configure autoscaling. Requires request_id; dry_run previews without writing.",
	"k8s_modify":                     "Scale, restart or set a container image from a profile. Requires request_id and resource_version.",
	"aks_fleet_modify":               "Change member groups or start/stop update runs. Requires request_id; dry_run previews without writing.",
	"aks_admin":                      "Manage configured AKS clusters and node pools. Creates require profiles. Requires request_id.",
	"k8s_admin":                      "Create from profiles, delete resources or cordon/uncordon nodes. Requires request_id; dry_run previews without writing.",
	"aks_fleet_admin":                "Manage configured Fleets, members, update resources and placements. Creates require profiles; request_id is required.",
}

// The public envelope is intentionally small. Register independently validates
// each action's complete typed Result schema before returning structured content.
var publicOutputSchema = json.RawMessage(`{"type":"object","properties":{"data":{},"partial":{"type":"boolean"},"warnings":{"type":"array","items":{"type":"object","properties":{"code":{"type":"string"},"message":{"type":"string"}},"required":["code","message"],"additionalProperties":false}},"fetched_at":{"type":"string","format":"date-time"}},"required":["data","partial","warnings","fetched_at"],"additionalProperties":false}`)

func groupSchema(name string, actions map[string]registeredOperation) (*jsonschema.Schema, error) {
	keys := make([]string, 0, len(actions))
	for k := range actions {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	root := &jsonschema.Schema{Type: "object"}
	for _, action := range keys {
		b, e := json.Marshal(actions[action].schema)
		if e != nil {
			return nil, e
		}
		var leaf map[string]any
		if e = json.Unmarshal(b, &leaf); e != nil {
			return nil, e
		}
		defs, _ := leaf["$defs"].(map[string]any)
		expanded, e := expandSchemaRefs(leaf, defs, 0)
		if e != nil {
			return nil, e
		}
		b, e = json.Marshal(expanded)
		if e != nil {
			return nil, e
		}
		var branch jsonschema.Schema
		if e = json.Unmarshal(b, &branch); e != nil {
			return nil, e
		}
		if action == "" {
			root = &branch
			continue
		}
		selector := "action"
		if name == "aks_targets" {
			selector = "kind"
		}
		if branch.Properties == nil {
			branch.Properties = map[string]*jsonschema.Schema{}
		}
		branch.Properties[selector] = &jsonschema.Schema{Type: "string", Const: ptr[any](action)}
		if name == "aks_targets" && action == "cluster" {
			branch.Properties[selector].Default = json.RawMessage(`"cluster"`)
		} else {
			branch.Required = append(branch.Required, selector)
		}
		root.OneOf = append(root.OneOf, &branch)
	}
	compactSchema(root)
	if _, e := root.Resolve(nil); e != nil {
		return nil, e
	}
	return root, nil
}

// Leaf definitions are inlined before combining, so same-named Go DTOs from
// different operations cannot resolve to another operation's definitions.
func expandSchemaRefs(value any, defs map[string]any, depth int) (any, error) {
	if depth > 64 {
		return nil, fmt.Errorf("recursive input schema is unsupported")
	}
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		if ref, ok := v["$ref"].(string); ok {
			key := strings.TrimPrefix(ref, "#/$defs/")
			definition, exists := defs[key]
			if !strings.HasPrefix(ref, "#/$defs/") || !exists {
				return nil, fmt.Errorf("unresolved input schema reference")
			}
			expanded, e := expandSchemaRefs(definition, defs, depth+1)
			if e != nil {
				return nil, e
			}
			for k, x := range expanded.(map[string]any) {
				out[k] = x
			}
		}
		for k, x := range v {
			if k == "$ref" || k == "$defs" || k == "$schema" {
				continue
			}
			expanded, e := expandSchemaRefs(x, defs, depth+1)
			if e != nil {
				return nil, e
			}
			out[k] = expanded
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			var e error
			out[i], e = expandSchemaRefs(x, defs, depth+1)
			if e != nil {
				return nil, e
			}
		}
		return out, nil
	default:
		return value, nil
	}
}

// Reuse identical schema nodes without loosening validation. Compact JSON bytes
// of the resulting tools/list are covered by protocol regression tests.
func compactSchema(root *jsonschema.Schema) {
	counts := map[string]int{}
	nodes := map[string]*jsonschema.Schema{}
	var count func(*jsonschema.Schema)
	count = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		b, _ := json.Marshal(s)
		k := string(b)
		counts[k]++
		nodes[k] = s
		schemaChildren(s, count)
	}
	schemaChildren(root, count)
	keys := []string{}
	for k, n := range counts {
		if n > 1 && (n-1)*len(k) > n*26+20 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	defs := map[string]*jsonschema.Schema{}
	refs := map[string]string{}
	for i, k := range keys {
		key := "s" + strconv.Itoa(i)
		refs[k] = "#/$defs/" + key
		var copy jsonschema.Schema
		b, _ := json.Marshal(nodes[k])
		_ = json.Unmarshal(b, &copy)
		defs[key] = &copy
	}
	var replace func(*jsonschema.Schema)
	replace = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		b, _ := json.Marshal(s)
		if ref, ok := refs[string(b)]; ok {
			*s = jsonschema.Schema{Ref: ref}
			return
		}
		schemaChildren(s, replace)
	}
	schemaChildren(root, replace)
	// Only keep referenced definitions; a larger shared node can subsume smaller ones.
	used := map[string]bool{}
	var collect func(*jsonschema.Schema)
	collect = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		if s.Ref != "" {
			used[strings.TrimPrefix(s.Ref, "#/$defs/")] = true
		}
		schemaChildren(s, collect)
	}
	collect(root)
	for k := range defs {
		if !used[k] {
			delete(defs, k)
		}
	}
	if len(defs) > 0 {
		root.Defs = defs
	}
}
func schemaChildren(s *jsonschema.Schema, f func(*jsonschema.Schema)) {
	for _, p := range s.Properties {
		f(p)
	}
	f(s.Items)
	f(s.AdditionalProperties)
	for _, p := range s.OneOf {
		f(p)
	}
	for _, p := range s.AnyOf {
		f(p)
	}
	for _, p := range s.AllOf {
		f(p)
	}
	f(s.Not)
}
