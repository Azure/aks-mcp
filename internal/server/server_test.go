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
	}{{"default", core.Settings{}, 18}, {"all", core.Settings{Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}}, 33}, {"aks", core.Settings{Toolsets: []string{"aks"}}, 6}} {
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
				if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
					t.Errorf("missing readonly hint %s", tool.Name)
				}
			}
			if !slices.IsSorted(names) {
				t.Fatal("tool list is not deterministically ordered")
			}
			for _, name := range []string{"call_az", "call_kubectl", "az_aks_operations", "call_helm", "collect_aks_node_logs"} {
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
	cs, ctx := connect(t, core.Settings{Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet"}})
	list, e := cs.ListTools(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	for _, tool := range list.Tools {
		t.Run(tool.Name, func(t *testing.T) {
			b, _ := json.Marshal(tool.InputSchema)
			var schema struct {
				Properties           map[string]any `json:"properties"`
				AdditionalProperties bool           `json:"additionalProperties"`
			}
			if e = json.Unmarshal(b, &schema); e != nil {
				t.Fatal(e)
			}
			got := []string{}
			for k := range schema.Properties {
				got = append(got, k)
			}
			want := strings.Fields(required[tool.Name])
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("parameters got %v, want %v", got, want)
			}
			if schema.AdditionalProperties {
				t.Fatal("unknown properties permitted")
			}
		})
	}
}
func TestEmptyRegistryAndPrompt(t *testing.T) {
	cs, ctx := connect(t, core.Settings{})
	r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets_list", Arguments: map[string]any{}})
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
