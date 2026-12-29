package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestKubeconfigOnlyTargetExercisesServerLifecycle covers the local-context
// path end to end. In particular, creating a server must not construct an
// Azure credential when the configured target has no ARM identity.
func TestKubeconfigOnlyTargetExercisesServerLifecycle(t *testing.T) {
	for _, toolsets := range [][]string{{"kubernetes"}, {"aks", "kubernetes", "monitor"}} {
		t.Run(strings.Join(toolsets, "+"), func(t *testing.T) { testLocalServerLifecycle(t, toolsets) })
	}
}

func testLocalServerLifecycle(t *testing.T, toolsets []string) {
	t.Helper()
	var requests, gets, patches, creates atomic.Int32
	const bearer = "local-test-token"
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			http.Error(w, "missing local bearer token", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/allowed/deployments/api":
			gets.Add(1)
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"7","uid":"u1"},"spec":{"replicas":1}}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/allowed/deployments/api":
			patches.Add(1)
			var ops []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&ops); err != nil || len(ops) < 2 || ops[0]["op"] != "test" || ops[0]["path"] != "/metadata/resourceVersion" || ops[0]["value"] != "7" || ops[1]["op"] != "add" || ops[1]["path"] != "/spec/replicas" || ops[1]["value"] != float64(2) {
				t.Errorf("scale patch did not contain resourceVersion precondition: %v", ops)
			}
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"8","uid":"u1"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/apis/apps/v1/namespaces/allowed/deployments":
			creates.Add(1)
			var deployment map[string]any
			if err := json.NewDecoder(r.Body).Decode(&deployment); err != nil {
				t.Error(err)
			} else if metadata, _ := deployment["metadata"].(map[string]any); metadata["name"] != "created" || deployment["kind"] != "Deployment" {
				t.Errorf("profile did not produce expected Deployment: %v", deployment)
			} else {
				body, _ := json.Marshal(deployment)
				if !strings.Contains(string(body), `"image":"example.invalid/app:v1"`) {
					t.Errorf("profile Deployment missing approved image: %s", body)
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"created","namespace":"allowed","resourceVersion":"1","uid":"u2"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	kubeconfig := filepath.Join(t.TempDir(), "config")
	ca := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}))
	content := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: local
  cluster:
    server: %s
    certificate-authority-data: %s
contexts:
- name: local
  context:
    cluster: local
    user: local
current-context: local
users:
- name: local
  user:
    token: %s
`, api.URL, ca, bearer)
	if err := os.WriteFile(kubeconfig, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	// An invalid Azure environment is intentional: a local-only server must
	// still start and expose discovery without asking Azure for a credential.
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "this-is-not-a-valid-credential")
	settings := core.Settings{
		AccessLevel: "admin", StateDir: t.TempDir(), Kubeconfig: kubeconfig,
		Toolsets: toolsets,
		Clusters: map[string]core.ClusterTarget{"local": {
			KubeContext: "local", Namespaces: []string{"allowed"}, DefaultNamespace: "allowed",
		}},
		Profiles: map[string]core.Profile{"deployment": {
			Kind: "kubernetes/Deployment", Targets: []string{"local"},
			Spec: json.RawMessage(`{"metadata":{"labels":{"app":"created"}},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"created"}},"template":{"metadata":{"labels":{"app":"created"}},"spec":{"containers":[{"name":"app","image":"example.invalid/app:v1"}]}}}}`),
		}},
	}
	svc, err := New(settings, nil)
	if err != nil {
		t.Fatal("local-only server startup failed", err)
	}
	defer func() { _ = svc.Close() }()

	callCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := svc.MCP.Connect(callCtx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "kubeconfig-test"}, nil).Connect(callCtx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()

	call := func(tool string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		r, err := cs.CallTool(callCtx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := call("aks_targets", map[string]any{}); r.IsError {
		t.Fatalf("kubernetes-only discovery failed: %s", toolText(r))
	} else {
		var discovery map[string]any
		b, _ := json.Marshal(r.StructuredContent)
		if err := json.Unmarshal(b, &discovery); err != nil {
			t.Fatal(err)
		}
		data, ok := discovery["data"].(map[string]any)
		if !ok {
			t.Fatalf("discovery data missing: %s", b)
		}
		items, ok := data["items"].([]any)
		if !ok || len(items) != 1 {
			t.Fatalf("unexpected discovery items: %s", b)
		}
		item := items[0].(map[string]any)
		if item["alias"] != "local" || item["has_azure"] != false || item["has_kubernetes"] != true {
			t.Fatalf("unexpected local target summary: %s", b)
		}
		if _, present := item["resource_id"]; present {
			t.Fatalf("local target unexpectedly exposed resource_id: %s", b)
		}
	}
	beforeDenied := requests.Load()
	if r := call("k8s_inspect", map[string]any{"action": "resource_get", "cluster": "local", "kind": "deployment", "name": "api", "namespace": "denied"}); !r.IsError || requests.Load() != beforeDenied {
		t.Fatalf("namespace denial reached API: error=%v requests=%d before=%d", r.IsError, requests.Load(), beforeDenied)
	}
	if r := call("k8s_inspect", map[string]any{"action": "resource_get", "cluster": "local", "kind": "deployment", "name": "api"}); r.IsError {
		t.Fatalf("local Kubernetes read failed: %s", toolText(r))
	}

	requestID := uuid.NewString()
	scale := map[string]any{"action": "scale", "cluster": "local", "kind": "deployment", "name": "api", "namespace": "allowed", "resource_version": "7", "uid": "u1", "replicas": 2, "request_id": requestID}
	first := call("k8s_modify", scale)
	if first.IsError || patches.Load() != 1 {
		t.Fatalf("local Kubernetes scale failed: %s (patches=%d)", toolText(first), patches.Load())
	}
	var firstResult map[string]any
	firstBytes, _ := json.Marshal(first.StructuredContent)
	_ = json.Unmarshal(firstBytes, &firstResult)
	firstData := firstResult["data"].(map[string]any)
	if firstData["status"] != "succeeded" {
		t.Fatalf("scale status = %v, want succeeded", firstData["status"])
	}
	if r := call("k8s_modify", scale); r.IsError || patches.Load() != 1 {
		t.Fatalf("scale replay dispatched again: %s (patches=%d)", toolText(r), patches.Load())
	} else {
		var replay map[string]any
		b, _ := json.Marshal(r.StructuredContent)
		_ = json.Unmarshal(b, &replay)
		if replay["data"].(map[string]any)["operation_id"] != firstData["operation_id"] {
			t.Fatalf("replay returned different operation: %s vs %s", b, firstBytes)
		}
	}
	create := map[string]any{"action": "resource_create", "cluster": "local", "profile": "deployment", "name": "created", "namespace": "allowed", "request_id": uuid.NewString()}
	if r := call("k8s_admin", create); r.IsError || creates.Load() != 1 {
		t.Fatalf("local Kubernetes create failed: %s (creates=%d)", toolText(r), creates.Load())
	}
	if gets.Load() == 0 {
		t.Fatal("expected Kubernetes read request")
	}
}

func TestKubernetesOnlyToolsetPermissionCeilings(t *testing.T) {
	t.Setenv("AZURE_TOKEN_CREDENTIALS", "this-is-not-a-valid-credential")
	for _, tc := range []struct {
		level string
		count int
	}{
		{level: "readonly", count: 3},
		{level: "readwrite", count: 4},
		{level: "admin", count: 5},
	} {
		t.Run(tc.level, func(t *testing.T) {
			settings := core.Settings{AccessLevel: tc.level, StateDir: t.TempDir(), Toolsets: []string{"kubernetes"}}
			svc, err := New(settings, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = svc.Close() }()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			a, b := mcp.NewInMemoryTransports()
			ss, err := svc.MCP.Connect(ctx, a, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ss.Close() }()
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "tool-count-test"}, nil).Connect(ctx, b, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			list, err := cs.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(list.Tools) != tc.count {
				t.Fatalf("got %d Kubernetes-only tools at %s, want %d", len(list.Tools), tc.level, tc.count)
			}
		})
	}
}

func toolText(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}
