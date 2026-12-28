package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSchemaErrorsGuideCorrectionWithoutEchoingInput(t *testing.T) {
	cs, ctx := connect(t, core.Settings{AccessLevel: "admin", StateDir: t.TempDir()})
	const secret = "never-echo-this-sensitive-value"
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing", map[string]any{"action": "resource_get", "cluster": "dev", "kind": "pod"}, "arguments.name is required"},
		{"unknown-field", map[string]any{"action": "resource_get", "cluster": "dev", "kind": "pod", "name": "pod", secret: secret}, "allowed fields:"},
		{"enum", map[string]any{"action": "resource_get", "cluster": "dev", "kind": secret, "name": "pod"}, "arguments.kind is invalid"},
		{"nested", map[string]any{"action": "resources_list", "cluster": "dev", "kind": "pod", "labels": []any{map[string]any{"key": "app", "value": 123}}}, "arguments.labels[0].value"},
		{"number", map[string]any{"action": "resources_list", "cluster": "dev", "kind": "pod", "page_size": 0}, "minimum=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "k8s_inspect", Arguments: tc.args})
			if err != nil || !out.IsError {
				t.Fatal(out, err)
			}
			data, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), secret) || !strings.Contains(string(data), tc.want) {
				t.Fatalf("unsafe or unhelpful schema error: %s", data)
			}
		})
	}
}

func TestRecoveryListsAreAvailableInExistingToolsWithoutProviderCalls(t *testing.T) {
	settings := core.Settings{AccessLevel: "readonly", StateDir: t.TempDir(), Toolsets: []string{"aks", "kubernetes", "fleet", "gadget"},
		Clusters: map[string]core.ClusterTarget{"dev": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/dev", Gadget: &core.GadgetSettings{}}},
		Fleets:   map[string]core.FleetTarget{"f": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/f"}}}
	cs, ctx := connect(t, settings)
	for _, tool := range []string{"aks_inspect", "k8s_inspect", "aks_fleet_inspect", "inspektor_gadget_observability"} {
		args := map[string]any{"action": "operations_list", "cluster": "dev"}
		if tool == "aks_fleet_inspect" {
			delete(args, "cluster")
			args["fleet"] = "f"
		}
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || out.IsError {
			t.Fatalf("%s: %v %v", tool, out, err)
		}
	}
}

func TestFleetDiscoveryDescribesConfiguredCapabilities(t *testing.T) {
	cfg := core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"fleet"}, Fleets: map[string]core.FleetTarget{
		"hub": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/hub", KubeContext: "hub", AccessLevel: "readonly"},
		"arm": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/arm"},
	}, Profiles: map[string]core.Profile{"approved": {Kind: "fleet/fleet", Targets: []string{"arm"}, Description: "Approved regional fleet", Spec: []byte(`{"location":"australiaeast","properties":{}}`)}}}
	cs, ctx := connect(t, cfg)
	out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets", Arguments: map[string]any{"kind": "fleet"}})
	if err != nil || out.IsError {
		t.Fatal(out, err)
	}
	var result core.Result[core.Page[struct {
		Alias    string                `json:"alias"`
		Mode     string                `json:"connection_mode"`
		Access   string                `json:"effective_access_level"`
		Profiles []core.ProfileSummary `json:"profiles"`
	}]]
	raw, _ := json.Marshal(out.StructuredContent)
	if err = json.Unmarshal(raw, &result); err != nil || len(result.Data.Items) != 2 {
		t.Fatal(string(raw), err)
	}
	for _, item := range result.Data.Items {
		if item.Alias == "hub" {
			if item.Mode != "kubeconfig" || item.Access != "readonly" {
				t.Fatal(item)
			}
		} else {
			if item.Mode != "disabled" || item.Access != "admin" || len(item.Profiles) != 1 || item.Profiles[0].Description != "Approved regional fleet" {
				t.Fatal(item)
			}
		}
	}
	if strings.Contains(string(raw), `"spec"`) {
		t.Fatal("profile body leaked")
	}
}

func TestDiscoveryAllowsOmittedArgumentsButRejectsNonObjects(t *testing.T) {
	cs, ctx := connect(t, core.Settings{})
	out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets"})
	if err != nil || out.IsError {
		t.Fatal("omitted optional arguments rejected", out, err)
	}
	for _, raw := range []json.RawMessage{json.RawMessage(`null`), json.RawMessage(`[]`), json.RawMessage(`"value"`)} {
		out, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets", Arguments: raw})
		if err == nil && !out.IsError {
			t.Fatal("non-object arguments accepted", string(raw))
		}
	}
	out, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "k8s_inspect"})
	if err == nil && !out.IsError {
		t.Fatal("required action lost")
	}
}
