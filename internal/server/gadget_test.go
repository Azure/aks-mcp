package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOptionalGadgetToolContract(t *testing.T) {
	for _, level := range []string{"readonly", "readwrite", "admin"} {
		t.Run(level, func(t *testing.T) {
			cs, ctx := connect(t, core.Settings{AccessLevel: level, StateDir: t.TempDir(), Toolsets: []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet", "gadget"}})
			list, err := cs.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			counts := map[string]int{"readonly": 11, "readwrite": 14, "admin": 17}
			if len(list.Tools) != counts[level] {
				t.Fatalf("tool count %d", len(list.Tools))
			}
			raw, _ := json.Marshal(list.Tools)
			if len(raw) > 46<<10 {
				t.Fatalf("catalog too large: %d", len(raw))
			}
			t.Logf("%s tools=%d bytes=%d", level, len(list.Tools), len(raw))
			var gadget *mcp.Tool
			for _, tool := range list.Tools {
				if tool.Name == "inspektor_gadget_observability" {
					gadget = tool
				}
			}
			if gadget == nil {
				t.Fatal("missing Gadget tool")
			}
			if gadget.Annotations.ReadOnlyHint != (level == "readonly") {
				t.Fatal("incorrect mutation annotation")
			}
			raw, _ = json.Marshal(gadget.InputSchema)
			var root map[string]any
			_ = json.Unmarshal(raw, &root)
			defs, _ := root["$defs"].(map[string]any)
			got := []string{}
			expectedFields := map[string]string{"catalog": "", "is_deployed": "cluster", "get_results": "cluster session_id", "list_gadgets": "cluster", "operation_status": "cluster operation_id", "operations_list": "cluster status page_size cursor", "deploy": "cluster request_id dry_run", "undeploy": "cluster request_id dry_run", "stop": "cluster session_id request_id dry_run", "run": "cluster gadget_name namespace pod container node labels duration_seconds max_records request_id dry_run", "start": "cluster gadget_name namespace pod container node labels duration_seconds max_records request_id dry_run"}
			for _, branch := range root["oneOf"].([]any) {
				b := resolveTestSchema(branch, defs).(map[string]any)
				props := b["properties"].(map[string]any)
				action := props["action"].(map[string]any)["const"].(string)
				got = append(got, action)
				actual := []string{}
				for field := range props {
					if field != "action" {
						actual = append(actual, field)
					}
				}
				want := strings.Fields(expectedFields[action])
				slices.Sort(actual)
				slices.Sort(want)
				if !slices.Equal(actual, want) {
					t.Fatalf("%s fields %v want %v", action, actual, want)
				}
			}
			want := []string{"catalog", "get_results", "is_deployed", "list_gadgets", "operation_status", "operations_list"}
			if level != "readonly" {
				want = append(want, "run", "start", "stop")
			}
			if level == "admin" {
				want = append(want, "deploy", "undeploy")
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("actions %v", got)
			}
			catalog, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: gadget.Name, Arguments: map[string]any{"action": "catalog"}})
			if err != nil || catalog.IsError {
				t.Fatalf("catalog %+v %v", catalog, err)
			}
			for _, arguments := range []map[string]any{{"action": "catalog", "args": "arbitrary"}, {"action": "run", "cluster": "c", "gadget_name": "observe_dns", "request_id": "c", "filter_params": map[string]string{"operator.filter.filter": "x"}}, {"action": "start", "cluster": "c", "gadget_name": "arbitrary", "request_id": "c"}} {
				result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: gadget.Name, Arguments: arguments})
				if err != nil || !result.IsError {
					t.Fatalf("unsafe args accepted %+v %v", result, err)
				}
			}
		})
	}
}
