package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPublishedSelectorsExplainDiscovery(t *testing.T) {
	cs, ctx := connect(t, core.Settings{AccessLevel: "admin", StateDir: t.TempDir()})
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	selectors := map[string]string{
		"cluster": "alias", "fleet": "alias", "profile": "profiles[].alias",
		"image_profile": "kind=image", "application": "applications", "subscription": "Omit",
	}
	seen := map[string]bool{}
	for _, tool := range list.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err = json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		defs, _ := schema["$defs"].(map[string]any)
		expanded := resolveTestSchema(schema, defs).(map[string]any)
		branches, ok := expanded["oneOf"].([]any)
		if !ok {
			branches = []any{expanded}
		}
		for _, branch := range branches {
			props := branch.(map[string]any)["properties"].(map[string]any)
			for field, want := range selectors {
				p, ok := props[field].(map[string]any)
				if !ok {
					continue
				}
				seen[field] = true
				description, _ := p["description"].(string)
				if !strings.Contains(description, want) || (field != "subscription" && !strings.Contains(description, "aks_targets")) {
					t.Errorf("%s.%s does not explain selector discovery: %q", tool.Name, field, description)
				}
			}
		}
	}
	for field := range selectors {
		if !seen[field] {
			t.Errorf("selector not exercised: %s", field)
		}
	}
	for _, phrase := range []string{"aks_targets({})", "data.items[].alias", "kube_context", "operator startup configuration", "known alias"} {
		if !strings.Contains(cs.InitializeResult().Instructions, phrase) {
			t.Errorf("initialize instructions omit %q", phrase)
		}
	}
}

func TestDiscoveryIdentifiesTargetsAndExplainsEmptyResults(t *testing.T) {
	settings := core.Settings{
		Kubeconfig: filepath.Join(t.TempDir(), "absent-kubeconfig"),
		Clusters: map[string]core.ClusterTarget{
			"cloud": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/actual-cluster"},
			"local": {KubeContext: "selected-context"},
		},
		Fleets: map[string]core.FleetTarget{
			"hub": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/actual-fleet"},
		},
		Subscriptions: map[string]string{"unused": "other-subscription"},
	}
	cs, ctx := connect(t, settings)
	// Page through the actual discovery result; no Azure token or API call is needed.
	cursor := ""
	for _, alias := range []string{"cloud", "local"} {
		args := map[string]any{"page_size": 1}
		if cursor != "" {
			args["cursor"] = cursor
		}
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets", Arguments: args})
		if err != nil || out.IsError {
			t.Fatal(out, err)
		}
		var result core.Result[core.Page[map[string]any]]
		raw, _ := json.Marshal(out.StructuredContent)
		if err = json.Unmarshal(raw, &result); err != nil || len(result.Data.Items) != 1 || len(result.Warnings) != 0 {
			t.Fatal(string(raw), err)
		}
		item := result.Data.Items[0]
		if item["alias"] != alias {
			t.Fatalf("unexpected alias: %v", item)
		}
		if alias == "local" {
			if item["kube_context"] != "selected-context" || item["has_azure"] != false || item["connection_mode"] != "kubeconfig" {
				t.Fatalf("local target is not identifiable: %v", item)
			}
		} else if _, ok := item["kube_context"]; ok || item["name"] != "actual-cluster" || item["has_azure"] != true {
			t.Fatalf("Azure and local identities conflated: %v", item)
		}
		if strings.Contains(string(raw), settings.Kubeconfig) {
			t.Fatal("discovery exposed a kubeconfig path")
		}
		cursor = result.Data.NextCursor
		if (alias == "cloud") != (cursor != "") {
			t.Fatal("incorrect discovery pagination", result.Data)
		}
	}
	for _, kind := range []string{"cluster", "fleet"} {
		t.Run(kind, func(t *testing.T) {
			for _, filtered := range []bool{false, true} {
				client, callCtx := cs, ctx
				args := map[string]any{"kind": kind}
				want := "no_matching_targets"
				guidance := "without subscription"
				if filtered {
					args["subscription"] = "unused"
				} else {
					client, callCtx = connect(t, core.Settings{})
					want, guidance = "no_targets_configured", "--config"
				}
				out, err := client.CallTool(callCtx, &mcp.CallToolParams{Name: "aks_targets", Arguments: args})
				if err != nil || out.IsError {
					t.Fatal(out, err)
				}
				var result core.Result[core.Page[map[string]any]]
				raw, _ := json.Marshal(out.StructuredContent)
				if err = json.Unmarshal(raw, &result); err != nil || len(result.Data.Items) != 0 || result.Partial || len(result.Warnings) != 1 || result.Warnings[0].Code != want || !strings.Contains(result.Warnings[0].Message, guidance) {
					t.Fatalf("empty discovery needs actionable guidance: %s (%v)", raw, err)
				}
			}
		})
	}
}

func TestUnknownSelectorsPointToDiscoveryWithoutEchoingInput(t *testing.T) {
	cs, ctx := connect(t, core.Settings{})
	const secret = "never-echo-this-sensitive-value"
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"aks_inspect", map[string]any{"action": "cluster_get", "cluster": secret}},
		{"k8s_logs", map[string]any{"cluster": secret, "pod": "pod"}},
		{"aks_fleet_inspect", map[string]any{"action": "fleet_get", "fleet": secret}},
		{"aks_targets", map[string]any{"subscription": secret}},
		{"aks_targets", map[string]any{"kind": "fleet", "subscription": secret}},
	} {
		out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err != nil || !out.IsError {
			t.Fatal(out, err)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "target_not_configured") || !strings.Contains(string(raw), "aks_targets") {
			t.Fatalf("unsafe or unhelpful target error: %s", raw)
		}
	}
}
