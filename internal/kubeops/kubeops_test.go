package kubeops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/aks-mcp/internal/kubeops"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testRuntime(t *testing.T, serverURL string, namespaces []string, clusterScoped bool) *core.Runtime {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	content := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\n    insecure-skip-tls-verify: true\ncontexts:\n- name: cctx\n  context:\n    cluster: c\n    user: u\ncurrent-context: cctx\nusers:\n- name: u\n  user: {}\n", serverURL)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	settings := core.Settings{Toolsets: []string{"kubernetes"}, Kubeconfig: path, Clusters: map[string]core.ClusterTarget{
		"prod": {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c", KubeContext: "cctx", Namespaces: namespaces, DefaultNamespace: namespaces[0], AllowClusterScoped: clusterScoped},
	}}
	rt, err := core.NewRuntime(settings)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func session(t *testing.T, rt *core.Runtime) (*mcp.ClientSession, func()) {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	if err := kubeops.Register(s, rt); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, nil)
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs, func() { _ = cs.Close(); _ = ss.Close() }
}

func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	// Public MCP tools are grouped; retain concise internal names in these
	// legacy tests while selecting the corresponding action explicitly.
	if strings.HasPrefix(name, "k8s_") {
		var action string
		switch name {
		case "k8s_resources_list":
			action = "resources_list"
		case "k8s_resource_get":
			action = "resource_get"
		case "k8s_events_list":
			action = "events_list"
		case "k8s_metrics_get":
			action = "metrics_get"
		case "k8s_pod_logs_get":
			name = "k8s_logs"
		}
		if action != "" {
			name = "k8s_inspect"
			args["action"] = action
		}
	}
	r, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestNamespaceDeniedBeforeAPIRequest(t *testing.T) {
	var requests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.Error(w, "unexpected", 500) }))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "pod", "namespaces": []any{"denied"}})
	if !r.IsError || requests.Load() != 0 {
		t.Fatalf("expected scope denial before API request: error=%v requests=%d", r.IsError, requests.Load())
	}
}

func TestResourcesAndLogsUseBoundedAPI(t *testing.T) {
	var requests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/allowed/pods":
			_, _ = w.Write([]byte(`{"kind":"PodList","items":[{"metadata":{"name":"p","namespace":"allowed","labels":{"app":"x"},"annotations":{"secret":"x"}},"status":{"phase":"Running"},"spec":{"containers":[{"name":"main"}]}}]}`))
		case "/api/v1/namespaces/allowed/pods/p":
			_, _ = w.Write([]byte(`{"kind":"Pod","metadata":{"name":"p","namespace":"allowed"},"spec":{"containers":[{"name":"main"}]}}`))
		case "/api/v1/namespaces/allowed/pods/p/log":
			_, _ = w.Write([]byte("ok\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "pod", "namespaces": []any{"allowed"}})
	if r.IsError {
		t.Fatal("resource list failed")
	}
	b, _ := json.Marshal(r.StructuredContent)
	if string(b) == "" || contains(string(b), "annotations") {
		t.Fatalf("raw metadata leaked: %s", b)
	}
	r = call(t, s, "k8s_pod_logs_get", map[string]any{"cluster": "prod", "namespace": "allowed", "pod": "p", "container": "main", "since_time": "2026-01-01T00:00:00Z", "tail_lines": 10})
	if r.IsError {
		if len(r.Content) > 0 {
			if x, ok := r.Content[0].(*mcp.TextContent); ok {
				t.Fatalf("pod logs failed: %s", x.Text)
			}
		}
		t.Fatal("pod logs failed")
	}
	if requests.Load() < 2 {
		t.Fatal("expected pod and log API requests")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func structured(t *testing.T, r *mcp.CallToolResult) map[string]any {
	t.Helper()
	b, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func toolText(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if x, ok := c.(*mcp.TextContent); ok {
			b.WriteString(x.Text)
		}
	}
	return b.String()
}

func TestResourceListConsumesContinueAndCursorDoesNotRefetch(t *testing.T) {
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/allowed/pods" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("continue") == "next" {
			_, _ = w.Write([]byte(`{"kind":"PodList","items":[{"metadata":{"name":"p2","namespace":"allowed"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"PodList","metadata":{"continue":"next"},"items":[{"metadata":{"name":"p1","namespace":"allowed"}}]}`))
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "pod", "namespaces": []any{"allowed"}, "page_size": 1})
	if r.IsError {
		t.Fatalf("list failed: %s", toolText(r))
	}
	v := structured(t, r)
	data, _ := v["data"].(map[string]any)
	cursor, _ := data["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("expected cursor in %s", string(mustJSON(v)))
	}
	before := calls.Load()
	r = call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "pod", "namespaces": []any{"allowed"}, "page_size": 1, "cursor": cursor})
	if r.IsError {
		t.Fatalf("cursor page failed: %s", toolText(r))
	}
	if calls.Load() != before {
		t.Fatalf("cursor replay refetched Kubernetes API: before=%d after=%d", before, calls.Load())
	}
	data, _ = structured(t, r)["data"].(map[string]any)
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected one second-page item, got %d", len(items))
	}
}

func TestResourceListProjectionPartialDoesNotStopInventory(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var item string
		switch r.URL.Path {
		case "/api/v1/namespaces/one/pods":
			if r.URL.Query().Get("continue") == "next" {
				_, _ = w.Write([]byte(`{"kind":"PodList","items":[{"metadata":{"name":"mid","namespace":"one"}}]}`))
			} else {
				item = `{"metadata":{"name":"partial","namespace":"one"},"spec":{"selector":{"matchExpressions":[{"key":"tier","operator":"Exists"}]}}}`
				_, _ = fmt.Fprintf(w, `{"kind":"PodList","metadata":{"continue":"next"},"items":[%s]}`, item)
			}
		case "/api/v1/namespaces/two/pods":
			_, _ = w.Write([]byte(`{"kind":"PodList","items":[{"metadata":{"name":"later","namespace":"two"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"one", "two"}, false)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "pod", "namespaces": []any{"one", "two"}, "page_size": 10})
	if r.IsError {
		t.Fatal(toolText(r))
	}
	v := structured(t, r)
	data := v["data"].(map[string]any)
	items := data["items"].([]any)
	if len(items) != 3 || items[0].(map[string]any)["name"] != "mid" || items[1].(map[string]any)["name"] != "partial" || items[2].(map[string]any)["name"] != "later" {
		t.Fatalf("inventory lost across partial/continue: %s", mustJSON(items))
	}
	if strings.Contains(toolText(r), "inventory_truncated") {
		t.Fatal("projection partial incorrectly reported inventory truncation")
	}
}

func TestLogsWireBudgetAndTruncatedFlag(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/allowed/pods/p":
			_, _ = w.Write([]byte(`{"metadata":{"name":"p"},"spec":{"containers":[{"name":"main"}]}}`))
		case "/api/v1/namespaces/allowed/pods/p/log":
			_, _ = w.Write([]byte(strings.Repeat("\x00\n😀", 50000)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_pod_logs_get", map[string]any{"cluster": "prod", "namespace": "allowed", "pod": "p", "container": "main"})
	if r.IsError {
		t.Fatal(toolText(r))
	}
	wire, err := json.Marshal(r)
	if err != nil || len(wire) > 1<<20 {
		t.Fatalf("MCP wire exceeds budget: %d %v", len(wire), err)
	}
	v := structured(t, r)["data"].(map[string]any)
	if v["truncated"] != true || !json.Valid([]byte(toolText(r))) {
		t.Fatalf("log truncation/UTF-8 not reported: %v", v)
	}
}

func TestMetricsBudgetReportsInventoryWarning(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/apis/metrics.k8s.io/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		items := make([]string, 1001)
		for i := range items {
			items[i] = fmt.Sprintf(`{"metadata":{"name":"p-%d","namespace":"allowed"}}`, i)
		}
		_, _ = fmt.Fprintf(w, `{"kind":"PodMetricsList","items":[%s]}`, strings.Join(items, ","))
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_metrics_get", map[string]any{"cluster": "prod", "resource": "pod", "namespace": "allowed", "page_size": 1000})
	if r.IsError || !strings.Contains(toolText(r), "inventory_truncated") {
		t.Fatalf("metrics truncation warning missing: error=%v text=%s", r.IsError, toolText(r))
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestKubernetesErrorMappingAndMetricsCapability(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/namespaces/allowed/pods" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/apis/metrics.k8s.io/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, true)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "pod", "namespaces": []any{"allowed"}})
	if !r.IsError || !strings.Contains(toolText(r), "upstream_forbidden") {
		t.Fatalf("expected forbidden mapping, got %q", toolText(r))
	}
	r = call(t, s, "k8s_metrics_get", map[string]any{"cluster": "prod", "resource": "pod", "namespace": "allowed"})
	if !r.IsError || !strings.Contains(toolText(r), "capability_unavailable") {
		t.Fatalf("expected metrics capability error, got %q", toolText(r))
	}
}

func TestClusterScopedNamespaceRejectedBeforeRequest(t *testing.T) {
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); http.Error(w, "unexpected", 500) }))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, true)
	s, done := session(t, rt)
	defer done()
	r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": "node", "namespaces": []any{"allowed"}})
	if !r.IsError || calls.Load() != 0 {
		t.Fatalf("cluster-scoped namespace should be rejected before API: error=%v calls=%d", r.IsError, calls.Load())
	}
}

func TestSecretsAndUnknownKindsAreRejected(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Fatalf("API called for rejected kind: %s", r.URL.Path) }))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	for _, kind := range []string{"secret", "customresource", "pods/exec"} {
		r := call(t, s, "k8s_resources_list", map[string]any{"cluster": "prod", "kind": kind, "namespaces": []any{"allowed"}})
		if !r.IsError {
			t.Fatalf("expected %s to be rejected", kind)
		}
	}
}

func TestMutationToolsAreHiddenAtReadonlyAccess(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("readonly mutation must not reach Kubernetes: %s", r.URL.Path)
	}))
	defer api.Close()
	rt := testRuntime(t, api.URL, []string{"allowed"}, false)
	s, done := session(t, rt)
	defer done()
	_, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "k8s_modify", Arguments: map[string]any{"action": "scale"}})
	if err == nil {
		t.Fatal("expected read-only runtime to hide mutation group")
	}
}
