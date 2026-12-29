package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type forbiddenCredential struct{}

func (forbiddenCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{}, errors.New("credentials must not be used by protocol tests")
}
func connect(t *testing.T, settings core.Settings) (*mcp.ClientSession, context.Context) {
	t.Helper()
	ctx, c := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(c)
	s, e := New(settings, forbiddenCredential{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	a, b := mcp.NewInMemoryTransports()
	ss, e := s.MCP.Connect(ctx, a, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, e := client.Connect(ctx, b, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, ctx
}
func TestDefaultAndOptionalTools(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings core.Settings
		count    int
	}{{"default", core.Settings{}, 11}, {"all", core.Settings{Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}}, 10}, {"aks", core.Settings{Toolsets: []string{"aks"}}, 2},
		{"default-readwrite", core.Settings{AccessLevel: "readwrite", StateDir: t.TempDir()}, 14},
		{"default-admin", core.Settings{AccessLevel: "admin", StateDir: t.TempDir()}, 17},
		{"all-readwrite", core.Settings{AccessLevel: "readwrite", StateDir: t.TempDir(), Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}}, 13},
		{"all-admin", core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}}, 16}} {
		t.Run(tc.name, func(t *testing.T) {
			cs, ctx := connect(t, tc.settings)
			capabilityJSON, err := json.Marshal(cs.InitializeResult().Capabilities)
			if err != nil {
				t.Fatal(err)
			}
			var capabilities map[string]any
			if err = json.Unmarshal(capabilityJSON, &capabilities); err != nil {
				t.Fatal(err)
			}
			if _, ok := capabilities["logging"]; ok {
				t.Fatal("unimplemented protocol logging advertised")
			}
			list, e := cs.ListTools(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			if len(list.Tools) != tc.count {
				t.Fatalf("got %d tools, want %d", len(list.Tools), tc.count)
			}
			names := []string{}
			for _, tool := range list.Tools {
				names = append(names, tool.Name)
				if _, ok := core.Catalog[tool.Name]; !ok {
					t.Errorf("uncatalogued tool %s", tool.Name)
				}
				if tool.OutputSchema == nil {
					t.Errorf("missing output schema %s", tool.Name)
				}
				mutation := strings.HasSuffix(tool.Name, "_modify") || strings.HasSuffix(tool.Name, "_admin") || (tool.Name == "inspektor_gadget_observability" && tc.settings.AccessLevel != "" && tc.settings.AccessLevel != "readonly")
				if tool.Annotations == nil || tool.Annotations.ReadOnlyHint == mutation {
					t.Errorf("incorrect readonly hint %s", tool.Name)
				}
				if mutation && (tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || tool.Annotations.IdempotentHint) {
					t.Errorf("unsafe mutation hint %s", tool.Name)
				}
			}
			if !slices.IsSorted(names) {
				t.Fatal("tool list is not deterministically ordered")
			}
			for _, name := range []string{"call_az", "call_kubectl", "az_aks_operations", "call_helm", "collect_aks_node_logs", "aks_cluster_get", "aks_targets_list", "k8s_resources_list"} {
				r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
				if e == nil && !r.IsError {
					t.Fatalf("removed tool reachable: %s", name)
				}
			}
		})
	}
}
func TestPublicParameterCatalog(t *testing.T) {
	// This is an independently specified contract, not generated from implementation types.
	required := map[string]string{
		"aks_targets_list": "subscription page_size cursor", "aks_cluster_get": "cluster", "aks_nodepools_list": "cluster page_size cursor", "aks_nodepool_get": "cluster node_pool", "aks_network_get": "cluster resource_type page_size cursor", "aks_nodepool_compute_get": "cluster node_pool include_instances page_size cursor",
		"k8s_resources_list": "cluster kind namespaces labels page_size cursor", "k8s_resource_get": "cluster kind name namespace", "k8s_events_list": "cluster namespace involved_object event_type start_time end_time page_size cursor", "k8s_pod_logs_get": "cluster pod namespace container previous since_time tail_lines", "k8s_metrics_get": "cluster resource namespace name page_size cursor",
		"aks_metric_namespaces_list": "cluster metric_target node_pool page_size cursor", "aks_metric_definitions_list": "cluster metric_namespace metric_target node_pool page_size cursor", "aks_metrics_get": "cluster metric_namespace metric_names metric_target node_pool start_time end_time aggregations interval dimensions max_series", "aks_resource_health_events_list": "cluster start_time end_time health_status page_size cursor", "aks_diagnostic_settings_list": "cluster page_size cursor", "aks_control_plane_logs_get": "cluster category start_time end_time max_records level diagnostic_setting", "aks_app_telemetry_get": "cluster application template start_time end_time max_records role_name operation_id success minimum_severity",
		"aks_advisor_recommendations_list": "cluster category impact page_size cursor", "aks_advisor_report_get": "cluster category impact max_records", "aks_detectors_list": "cluster category page_size cursor", "aks_detector_report_get": "cluster detector start_time end_time max_records", "aks_detector_category_report_get": "cluster category start_time end_time max_records max_detectors",
		"aks_fleets_list": "subscription page_size cursor", "aks_fleet_get": "fleet", "aks_fleet_members_list": "fleet page_size cursor", "aks_fleet_member_get": "fleet member", "aks_fleet_update_runs_list": "fleet page_size cursor", "aks_fleet_update_run_get": "fleet update_run", "aks_fleet_update_strategies_list": "fleet page_size cursor", "aks_fleet_update_strategy_get": "fleet update_strategy", "aks_fleet_placements_list": "fleet labels page_size cursor", "aks_fleet_placement_get": "fleet placement",
	}

	required["aks_operations_list"] = "cluster status page_size cursor"
	required["k8s_operations_list"] = "cluster status page_size cursor"
	required["aks_fleet_operations_list"] = "fleet status page_size cursor"
	required["aks_operation_status"] = "cluster operation_id"
	required["aks_fleet_operation_status"] = "fleet operation_id"
	required["k8s_operation_status"] = "cluster operation_id"
	writes := map[string]string{
		"aks_nodepool_scale": "cluster node_pool count", "aks_autoscaler_set": "cluster node_pool enabled min_count max_count",
		"k8s_scale": "cluster namespace name resource_version uid kind replicas", "k8s_restart": "cluster namespace name resource_version uid kind", "k8s_image_set": "cluster namespace name resource_version uid kind container image_profile",
		"aks_fleet_member_group_set": "fleet member group", "aks_fleet_update_run_start": "fleet update_run", "aks_fleet_update_run_stop": "fleet update_run",
		"aks_cluster_create": "cluster profile", "aks_cluster_delete": "cluster", "aks_cluster_start": "cluster", "aks_cluster_stop": "cluster", "aks_cluster_upgrade": "cluster version",
		"aks_nodepool_create": "cluster node_pool profile", "aks_nodepool_delete": "cluster node_pool", "aks_nodepool_upgrade": "cluster node_pool version",
		"k8s_resource_create": "cluster profile name namespace replicas", "k8s_resource_delete": "cluster kind name namespace uid resource_version", "k8s_node_cordon": "cluster node resource_version", "k8s_node_uncordon": "cluster node resource_version",
		"aks_fleet_create": "fleet profile", "aks_fleet_delete": "fleet", "aks_fleet_member_add": "fleet member cluster group", "aks_fleet_member_delete": "fleet member",
		"aks_fleet_update_strategy_create": "fleet name profile", "aks_fleet_update_strategy_delete": "fleet update_strategy", "aks_fleet_update_run_create": "fleet name profile", "aks_fleet_update_run_delete": "fleet update_run", "aks_fleet_placement_create": "fleet name profile", "aks_fleet_placement_delete": "fleet placement",
	}
	for op, fields := range writes {
		required[op] = fields + " request_id dry_run"
	}
	cs, ctx := connect(t, core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}})
	list, e := cs.ListTools(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	seen := map[string]bool{}
	for _, tool := range list.Tools {
		raw, _ := json.Marshal(tool.InputSchema)
		var root map[string]any
		if e = json.Unmarshal(raw, &root); e != nil {
			t.Fatal(e)
		}
		branches, ok := root["oneOf"].([]any)
		if !ok {
			branches = []any{root}
		}
		defs, _ := root["$defs"].(map[string]any)
		for _, v := range branches {
			branch := resolveTestSchema(v, defs).(map[string]any)
			props := branch["properties"].(map[string]any)
			selector := "action"
			if tool.Name == "aks_targets" {
				selector = "kind"
			}
			action := ""
			if p, ok := props[selector].(map[string]any); ok {
				action, _ = p["const"].(string)
			}
			opID := ""
			for id, op := range core.Operations {
				if op.Tool == tool.Name && op.Action == action {
					opID = id
					break
				}
			}
			if opID == "" {
				t.Fatalf("unexpected %s/%s", tool.Name, action)
			}
			seen[opID] = true
			got := []string{}
			for k := range props {
				if k != selector {
					got = append(got, k)
				}
			}
			want := strings.Fields(required[opID])
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s parameters got %v want %v", opID, got, want)
			}
			additional := branch["additionalProperties"]
			if additional != false { // jsonschema-go also represents false as {not:{}}.
				b, _ := json.Marshal(additional)
				if string(b) != `{"not":{}}` {
					t.Errorf("%s permits unknown properties: %s", opID, b)
				}
			}
		}
	}
	for op := range required {
		if !seen[op] {
			t.Errorf("missing operation %s", op)
		}
	}
}
func resolveTestSchema(v any, defs map[string]any) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$ref"].(string); ok {
			return resolveTestSchema(defs[strings.TrimPrefix(ref, "#/$defs/")], defs)
		}
		out := map[string]any{}
		for k, v := range x {
			if k != "$defs" {
				out[k] = resolveTestSchema(v, defs)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = resolveTestSchema(v, defs)
		}
		return out
	default:
		return v
	}
}

func TestEmptyRegistryAndPrompt(t *testing.T) {
	cs, ctx := connect(t, core.Settings{})
	r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets", Arguments: map[string]any{}})
	if e != nil || r.IsError {
		t.Fatal(r, e)
	}
	p, e := cs.GetPrompt(ctx, &mcp.GetPromptParams{Name: "check_cluster_health"})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(p)
	for _, bad := range []string{"call_az", "call_kubectl", "confirm: true"} {
		if strings.Contains(string(b), bad) {
			t.Fatal("prompt references removed surface")
		}
	}
}

func TestToolCatalogByteBudget(t *testing.T) {
	for _, tc := range []struct {
		level        string
		count, limit int
	}{{"readonly", 10, 30 << 10}, {"admin", 16, 40 << 10}} {
		t.Run(tc.level, func(t *testing.T) {
			cs, ctx := connect(t, core.Settings{AccessLevel: tc.level, StateDir: t.TempDir(), Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}})
			result, e := cs.ListTools(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			b, e := json.Marshal(result.Tools)
			if e != nil {
				t.Fatal(e)
			}
			t.Logf("%s: %d tools, %d compact JSON bytes", tc.level, len(result.Tools), len(b))
			if len(result.Tools) != tc.count || len(b) > tc.limit {
				t.Fatalf("catalog exceeds contract: count=%d, bytes=%d, limit=%d", len(result.Tools), len(b), tc.limit)
			}
		})
	}
}
