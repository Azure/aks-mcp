package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testSettings() Settings {
	return Settings{Clusters: map[string]ClusterTarget{"prod": {ResourceID: "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.ContainerService/managedClusters/prod", Namespaces: []string{"payments"}, DefaultNamespace: "payments"}}, Applications: map[string]ApplicationTarget{"app": {ResourceID: "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Insights/components/app", Cluster: "prod", Roles: []string{"web"}}}}
}
func TestImmutableTargetsAndScope(t *testing.T) {
	cfg := testSettings()
	rt, e := NewRuntime(cfg)
	if e != nil {
		t.Fatal(e)
	}
	delete(cfg.Clusters, "prod")
	target, e := rt.Target("prod")
	if e != nil {
		t.Fatal(e)
	}
	target.Namespaces[0] = "secret"
	target, _ = rt.Target("prod")
	if _, e = rt.Namespace(target, "secret"); e == nil {
		t.Fatal("namespace escaped immutable scope")
	}
	if _, e = rt.Application("different", "app"); e == nil {
		t.Fatal("application cluster mismatch accepted")
	}
	snapshot := rt.Settings()
	delete(snapshot.Clusters, "prod")
	if _, e = rt.Target("prod"); e != nil {
		t.Fatal("settings snapshot mutated runtime")
	}
}
func TestConfigurationRejectsUnsafeTargets(t *testing.T) {
	for _, id := range []string{"https://attacker.invalid/", "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/x?next=evil", "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/../other", "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/x/extra/y"} {
		t.Run(id, func(t *testing.T) {
			c := testSettings()
			c.Clusters["prod"] = ClusterTarget{ResourceID: id}
			if _, e := NewRuntime(c); e == nil {
				t.Fatal("accepted unsafe ID")
			}
		})
	}
}

func TestNamespacePatternsAreBoundedAndValidated(t *testing.T) {
	base := testSettings()
	base.Clusters["prod"] = ClusterTarget{ResourceID: base.Clusters["prod"].ResourceID, NamespacePatterns: []string{`team-[a-z]+`}, DefaultNamespace: "default"}
	rt, err := NewRuntime(base)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := rt.Target("prod")
	if _, err = rt.Namespace(target, "team-blue"); err != nil {
		t.Fatal(err)
	}
	if _, err = rt.Namespace(target, "team-blue-1"); err == nil {
		t.Fatal("pattern escaped its intended namespace set")
	}
	if _, err = rt.Namespace(target, "default"); err == nil {
		t.Fatal("pattern unexpectedly authorized default namespace")
	}
	if _, err = NewRuntime(Settings{Clusters: map[string]ClusterTarget{"c": {ResourceID: base.Clusters["prod"].ResourceID, NamespacePatterns: []string{"["}}}}); err == nil {
		t.Fatal("invalid namespace pattern accepted")
	}
	if _, err = NewRuntime(Settings{Clusters: map[string]ClusterTarget{"c": {ResourceID: base.Clusters["prod"].ResourceID, AllowAllNamespaces: true, NamespacePatterns: []string{".*"}}}}); err == nil {
		t.Fatal("all namespace policy combined with pattern")
	}
}

func TestOperationBindingPatternNarrowingAndRevocation(t *testing.T) {
	const id = "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c"
	makeRuntime := func(t *testing.T, target ClusterTarget) *Runtime {
		t.Helper()
		rt, err := NewRuntime(Settings{Toolsets: []string{"kubernetes"}, Clusters: map[string]ClusterTarget{"c": target}})
		if err != nil {
			t.Fatal(err)
		}
		return rt
	}
	scope := &OperationScope{Version: 1, Kubernetes: &KubernetesOperationScope{Namespaces: []string{"team-blue"}}}
	all := makeRuntime(t, ClusterTarget{ResourceID: id, AllowAllNamespaces: true, DefaultNamespace: "default"})
	pattern := makeRuntime(t, ClusterTarget{ResourceID: id, NamespacePatterns: []string{`team-.*`}, DefaultNamespace: "default"})
	list := makeRuntime(t, ClusterTarget{ResourceID: id, Namespaces: []string{"team-blue"}, DefaultNamespace: "team-blue"})
	allBinding, err := all.scopedBinding("k8s_scale", "c", scope)
	if err != nil {
		t.Fatal(err)
	}
	patternBinding, err := pattern.scopedBinding("k8s_scale", "c", scope)
	if err != nil || patternBinding != allBinding {
		t.Fatal("all and pattern policies did not narrow to equivalent binding", err)
	}
	listBinding, err := list.scopedBinding("k8s_scale", "c", scope)
	if err != nil || listBinding != allBinding {
		t.Fatal("all and allowlist policies did not narrow to equivalent binding", err)
	}
	revoked := makeRuntime(t, ClusterTarget{ResourceID: id, Namespaces: []string{"team-red"}, DefaultNamespace: "team-red"})
	if _, err = revoked.scopedBinding("k8s_scale", "c", scope); err == nil {
		t.Fatal("removed operation namespace remained authorized")
	}
}
func TestTimeRangeValidatesDefaultEnd(t *testing.T) {
	old := time.Now().Add(-48 * time.Hour).Format(time.RFC3339)
	if _, _, e := (TimeRange{StartTime: old}).Resolve(); e == nil {
		t.Fatal("missing end bypassed range limit")
	}
	start, end, e := (TimeRange{}).Resolve()
	if e != nil || end.Sub(start) != time.Hour {
		t.Fatal(start, end, e)
	}
}
func TestCursorBinding(t *testing.T) {
	rt, _ := NewRuntime(testSettings())
	ctx := WithBudget(context.Background(), "k8s_resources_list")
	args := map[string]any{"cluster": "prod", "namespace": "payments"}
	p, e := Paginate(ctx, rt, Pagination{PageSize: 1}, args, []int{1, 2, 3})
	if e != nil || p.NextCursor == "" {
		t.Fatal(p, e)
	}
	if _, e = Paginate[int](WithBudget(context.Background(), "different"), rt, Pagination{Cursor: p.NextCursor}, args, nil); e == nil {
		t.Fatal("cross-operation cursor accepted")
	}
	if _, e = Paginate[int](ctx, rt, Pagination{Cursor: p.NextCursor}, map[string]any{"cluster": "other"}, nil); e == nil {
		t.Fatal("cross-target cursor accepted")
	}
	next, e := Paginate[int](ctx, rt, Pagination{Cursor: p.NextCursor}, args, nil)
	if e != nil || len(next.Items) != 2 || next.Items[0] != 2 {
		t.Fatal(next, e)
	}
}
func TestRequestBudget(t *testing.T) {
	ctx := WithBudget(context.Background(), "test")
	for i := 0; i < 20; i++ {
		if e := TakeRequest(ctx); e != nil {
			t.Fatal(e)
		}
	}
	if TakeRequest(ctx) == nil {
		t.Fatal("budget not enforced")
	}
	if TakeRequest(context.Background()) == nil {
		t.Fatal("provider could run without operation context")
	}
}
func TestBoundOutput(t *testing.T) {
	r := Success([]string{strings.Repeat("secret-data", 200000)})
	if e := boundOutput(&r); e != nil {
		t.Fatal(e)
	}
	if !r.Partial {
		t.Fatal("silent truncation")
	}
	b, _ := json.Marshal(r)
	if len(b) > 500000 {
		t.Fatal("result too large")
	}
}
func TestTypedProtocolValidation(t *testing.T) {
	type Input struct {
		Cluster  string `json:"cluster"`
		PageSize int    `json:"page_size,omitempty"`
		Nested   *struct {
			Name string `json:"name"`
		} `json:"nested,omitempty"`
	}
	for _, version := range []string{"2026-07-28", "2025-11-25", "2025-06-18"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rt, _ := NewRuntime(testSettings())
			calls := 0
			s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{version}})
			if e := Register(s, rt, "aks_cluster_get", "aks", "test", func(_ context.Context, in Input) (Result[string], error) { calls++; return Success("safe"), nil }); e != nil {
				t.Fatal(e)
			}
			a, b := mcp.NewInMemoryTransports()
			ss, e := s.Connect(ctx, a, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = ss.Close() }()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			cs, e := client.Connect(ctx, b, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = cs.Close() }()
			if got := cs.InitializeResult().ProtocolVersion; got != version {
				t.Fatalf("negotiated %s, want %s", got, version)
			}
			invalid := []map[string]any{{"cluster": "prod", "args": "--token bad"}, {"cluster": "unknown"}, {"cluster": "prod", "page_size": 0}, {"cluster": "prod", "nested": map[string]any{"name": "x", "command": "exec"}}}
			for _, input := range invalid {
				r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_inspect", Arguments: withAction(input, "cluster_get")})
				if e == nil && !r.IsError {
					t.Fatalf("accepted invalid input %v", input)
				}
			}
			if calls != 0 {
				t.Fatalf("rejected inputs reached provider %d times", calls)
			}
			r, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_inspect", Arguments: map[string]any{"action": "cluster_get", "cluster": "prod", "page_size": 3}})
			if e != nil || r.IsError || r.StructuredContent == nil || calls != 1 {
				t.Fatal(r, e, calls)
			}
		})
	}
}
func TestProviderErrorSanitization(t *testing.T) {
	e := SafeError(fmt.Errorf("token=very-secret"))
	if strings.Contains(e.Error(), "very-secret") {
		t.Fatal("provider secret leaked")
	}
}

func withAction(in map[string]any, action string) map[string]any {
	out := map[string]any{"action": action}
	for k, v := range in {
		out[k] = v
	}
	return out
}
