package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/azureops"
	"github.com/Azure/aks-mcp/internal/core"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

const startupARMID = "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c"

func startupKubeconfig(t *testing.T, endpoint, namespace string, ca []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	raw := clientapi.Config{CurrentContext: "local", Contexts: map[string]*clientapi.Context{"local": {Cluster: "local", AuthInfo: "local", Namespace: namespace}}, Clusters: map[string]*clientapi.Cluster{"local": {Server: endpoint, CertificateAuthorityData: ca}}, AuthInfos: map[string]*clientapi.AuthInfo{"local": {Token: "fixture-token"}}}
	if err := clientcmd.WriteToFile(raw, path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	t.Setenv("AZURE_AKS_RESOURCE_ID", "")
	return path
}

func TestImplicitStartupDefaultsAndStableAliases(t *testing.T) {
	startupKubeconfig(t, "https://example.invalid", "team", nil)
	cfg, err := loadStartupSettings(startupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	local := cfg.Clusters["default"]
	if !slices.Equal(cfg.Toolsets, core.AllComponents()) || cfg.TimeoutSeconds != 600 || cfg.AccessLevel != "readonly" || len(cfg.Clusters) != 1 || local.KubeContext != "local" || local.DefaultNamespace != "team" || !local.AllowAllNamespaces || !local.AllowClusterScoped || local.Gadget == nil || local.Gadget.AllowNodeObservation || local.ResourceID != "" {
		t.Fatalf("incompatible startup defaults: %+v %+v", cfg, local)
	}
	t.Setenv("AZURE_AKS_RESOURCE_ID", startupARMID)
	cfg, err = loadStartupSettings(startupOptions{})
	if err != nil || len(cfg.Clusters) != 2 || cfg.Clusters["default"].ResourceID != "" || cfg.Clusters["aks"].ResourceID != startupARMID {
		t.Fatal("local and ARM identities were conflated", cfg, err)
	}
	other := strings.TrimSuffix(startupARMID, "/c") + "/other"
	cfg, err = loadStartupSettings(startupOptions{resourceID: other})
	if err != nil || cfg.Clusters["aks"].ResourceID != other {
		t.Fatal("explicit ARM ID did not override environment", cfg, err)
	}
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "absent"))
	cfg, err = loadStartupSettings(startupOptions{})
	if err != nil || len(cfg.Clusters) != 1 || cfg.Clusters["aks"].ResourceID != startupARMID {
		t.Fatal("ARM alias changed without a local context", cfg, err)
	}
}

func TestStartupComponentsNamespacesAndTimeout(t *testing.T) {
	startupKubeconfig(t, "https://example.invalid", "team", nil)
	opts := startupOptions{components: " Kubernetes,,MONITOR, ", namespaces: "prod,dev-.*", timeout: 900, explicit: map[string]bool{"enabled-components": true, "allow-namespaces": true, "timeout": true}}
	cfg, err := loadStartupSettings(opts)
	if err != nil {
		t.Fatal(err)
	}
	target := cfg.Clusters["default"]
	if !slices.Equal(cfg.Toolsets, []string{"kubernetes", "monitor"}) || cfg.TimeoutSeconds != 900 || target.DefaultNamespace != "prod" || target.AllowAllNamespaces || !target.AllowClusterScoped || target.Gadget != nil {
		t.Fatal(cfg, target)
	}
	for namespace, allowed := range map[string]bool{"prod": true, "dev-one": true, "team": false, "other-dev-one": false, "*": false, "": false} {
		if target.AllowsNamespace(namespace) != allowed {
			t.Fatalf("namespace %q authorization mismatch", namespace)
		}
	}
	opts.namespaces = "dev-.*"
	cfg, err = loadStartupSettings(opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = core.Namespace(cfg.Clusters["default"], ""); err == nil {
		t.Fatal("pattern-only scope silently allowed current namespace")
	}
	for _, invalid := range []string{"[", "BAD", "prod/outside"} {
		opts.namespaces = invalid
		if _, err := loadStartupSettings(opts); err == nil {
			t.Fatalf("invalid namespace policy accepted: %q", invalid)
		}
	}
	opts.namespaces = ""
	for _, invalid := range []int{0, -1, int(^uint(0) >> 1)} {
		opts.timeout = invalid
		if _, err := loadStartupSettings(opts); err == nil {
			t.Fatalf("invalid timeout accepted: %d", invalid)
		}
	}
}

func TestAzureOnlyStartupDoesNotLoadLocalKubeconfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid-kubeconfig")
	if err := os.WriteFile(path, []byte("contexts: ["), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	opts := startupOptions{components: "aks", resourceID: startupARMID, explicit: map[string]bool{"enabled-components": true}}
	cfg, err := loadStartupSettings(opts)
	if err != nil || len(cfg.Clusters) != 1 || cfg.Clusters["aks"].ResourceID != startupARMID {
		t.Fatal("Azure-only startup depends on local kubeconfig", cfg, err)
	}
	opts.components = "kubernetes"
	if _, err = loadStartupSettings(opts); err == nil {
		t.Fatal("Kubernetes startup ignored malformed local kubeconfig")
	}
}

func TestExplicitConfigurationIsNotWidenedByAmbientDefaults(t *testing.T) {
	startupKubeconfig(t, "https://example.invalid", "ambient", nil)
	t.Setenv("AZURE_AKS_RESOURCE_ID", startupARMID)
	path := filepath.Join(t.TempDir(), "settings.json")
	content := `{"enabled_components":["kubernetes"],"access_level":"readwrite","timeout_seconds":120,"clusters":{"chosen":{"kube_context":"configured","namespaces":["prod","stage"],"default_namespace":"prod"}}}`
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadStartupSettings(startupOptions{path: path})
	if err != nil || len(cfg.Clusters) != 1 || cfg.Clusters["chosen"].AllowAllNamespaces || !slices.Equal(cfg.Toolsets, []string{"kubernetes"}) || cfg.AccessLevel != "readwrite" || cfg.TimeoutSeconds != 120 {
		t.Fatal("ambient startup changed explicit configuration", cfg, err)
	}
	opts := startupOptions{path: path, components: "", namespaces: "", timeout: 600, level: "readonly", explicit: map[string]bool{"enabled-components": true, "allow-namespaces": true, "timeout": true, "access-level": true}}
	cfg, err = loadStartupSettings(opts)
	if err != nil || !slices.Equal(cfg.Toolsets, core.AllComponents()) || cfg.TimeoutSeconds != 600 || cfg.AccessLevel != "readonly" || cfg.Clusters["chosen"].AllowAllNamespaces {
		t.Fatal("explicit scalar override or empty namespace handling failed", cfg, err)
	}
	opts.namespaces = "stage,outside"
	cfg, err = loadStartupSettings(opts)
	if err != nil || !slices.Equal(cfg.Clusters["chosen"].Namespaces, []string{"stage"}) || cfg.Clusters["chosen"].DefaultNamespace != "stage" {
		t.Fatal("namespace intersection failed", cfg, err)
	}
	opts.namespaces = "outside"
	if _, err = loadStartupSettings(opts); err == nil {
		t.Fatal("empty intersection silently widened target")
	}
	opts.namespaces, opts.resourceID = "", startupARMID
	if _, err = loadStartupSettings(opts); err == nil {
		t.Fatal("explicit configuration gained an ambient ARM binding")
	}
}

func TestImplicitStartupLedgerSurvivesPolicyNarrowing(t *testing.T) {
	startupKubeconfig(t, "https://example.invalid", "team", nil)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	opts := startupOptions{level: "readwrite", explicit: map[string]bool{"access-level": true}}
	cfg, err := loadStartupSettings(opts)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := core.NewRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in := core.MutationInput{RequestID: uuid.NewString()}
	parameters := map[string]any{"namespace": "team", "request_id": in.RequestID}
	prepare := func(context.Context) (core.MutationPlan, error) { return core.MutationPlan{}, nil }
	applies := 0
	apply := func(context.Context, core.MutationPlan) (core.MutationResult, string, error) {
		applies++
		return core.MutationResult{Status: "succeeded"}, "", nil
	}
	first, err := core.RunMutation(context.Background(), rt, "k8s_scale", "default", in, parameters, prepare, apply)
	if err != nil {
		t.Fatal(err)
	}
	_ = rt.Close()
	opts.namespaces, opts.explicit["allow-namespaces"] = "team", true
	cfg, err = loadStartupSettings(opts)
	if err != nil {
		t.Fatal(err)
	}
	next, err := core.NewRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = next.Close() }()
	replay, err := core.RunMutation(context.Background(), next, "k8s_scale", "default", in, parameters, prepare, apply)
	if err != nil || replay.Data.OperationID != first.Data.OperationID || applies != 1 {
		t.Fatalf("startup policy change lost replay protection: %+v %v calls=%d", replay, err, applies)
	}
}

func TestImplicitStartupSeparatesEqualContextNamesInDifferentFiles(t *testing.T) {
	for _, shared := range []bool{false, true} {
		t.Run(map[bool]string{false: "default-ledgers", true: "explicit-shared-ledger"}[shared], func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			opts := startupOptions{level: "readwrite", explicit: map[string]bool{"access-level": true}}
			in := core.MutationInput{RequestID: uuid.NewString()}
			parameters := map[string]any{"namespace": "team", "request_id": in.RequestID}
			prepare := func(context.Context) (core.MutationPlan, error) { return core.MutationPlan{}, nil }
			applies := 0
			apply := func(context.Context, core.MutationPlan) (core.MutationResult, string, error) {
				applies++
				return core.MutationResult{Status: "succeeded"}, "", nil
			}
			stateDir := t.TempDir()
			var firstID string
			for i, endpoint := range []string{"https://first.invalid", "https://second.invalid"} {
				startupKubeconfig(t, endpoint, "team", nil)
				cfg, err := loadStartupSettings(opts)
				if err != nil {
					t.Fatal(err)
				}
				if shared {
					cfg.StateDir = stateDir
				}
				rt, err := core.NewRuntime(cfg)
				if err != nil {
					t.Fatal(err)
				}
				result, err := core.RunMutation(context.Background(), rt, "k8s_scale", "default", in, parameters, prepare, apply)
				_ = rt.Close()
				if i == 0 {
					if err != nil {
						t.Fatal(err)
					}
					firstID = result.Data.OperationID
				} else if shared {
					if err == nil || !strings.HasPrefix(err.Error(), "operation_conflict:") || applies != 1 {
						t.Fatal("replayed mutation across unrelated kubeconfigs", result, err, applies)
					}
				} else if err != nil || result.Data.OperationID == firstID || applies != 2 {
					t.Fatal("implicit instances shared operation history", result, err, applies)
				}
			}
		})
	}
}

func TestStartupHelperProcess(t *testing.T) {
	if os.Getenv("AKS_MCP_STARTUP_TEST") != "1" {
		return
	}
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		os.Exit(2)
	}
	if err := run(os.Args[separator+1:], os.Stdout, os.Stderr); err != nil {
		_, _ = os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	os.Exit(0)
}

func TestLegacyLaunchWorksOverStdioWithoutAzure(t *testing.T) {
	for _, legacy := range []string{"true", "false", ""} {
		t.Run("legacy="+legacy, func(t *testing.T) {
			api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture-token" || r.URL.Path != "/api/v1/namespaces/another/pods/p" {
					t.Errorf("incorrect local target: %s", r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":"p","namespace":"another"}}`))
			}))
			defer api.Close()
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
			startupKubeconfig(t, api.URL, "team", ca)
			t.Setenv("USE_LEGACY_TOOLS", legacy)
			t.Setenv("AZURE_TOKEN_CREDENTIALS", "intentionally-invalid")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			proc := exec.Command(os.Args[0], "-test.run=^TestStartupHelperProcess$", "--", "--transport", "stdio", "--access-level", "readonly", "--enabled-components=", "--allow-namespaces=", "--timeout", "600")
			proc.Env = append(os.Environ(), "AKS_MCP_STARTUP_TEST=1")
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "startup-test", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: proc}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cs.Close() }()
			tools, err := cs.ListTools(ctx, nil)
			if err != nil || len(tools.Tools) != 11 {
				t.Fatalf("empty components did not enable all readonly tools: %+v %v", tools, err)
			}
			result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "aks_targets"})
			if err != nil || result.IsError {
				t.Fatal(result, err)
			}
			wire, _ := json.Marshal(result.StructuredContent)
			var targets core.Result[azureops.Page[azureops.TargetSummary]]
			if err = json.Unmarshal(wire, &targets); err != nil || len(targets.Data.Items) != 1 {
				t.Fatalf("default target not discoverable: %s (%v)", wire, err)
			}
			target := targets.Data.Items[0]
			if target.Alias != "default" || target.KubeContext != "local" || !target.AllowAllNamespaces || target.HasAzure || len(targets.Warnings) != 0 {
				t.Fatalf("local target identity or scope is incorrect: %s", wire)
			}
			// A context identifies the target for the user, but is not its tool alias.
			result, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "k8s_inspect", Arguments: map[string]any{"action": "resource_get", "cluster": target.KubeContext, "kind": "pod", "name": "p", "namespace": "another"}})
			if err != nil || !result.IsError {
				t.Fatal("context name accepted as an alias", result, err)
			}
			result, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "k8s_inspect", Arguments: map[string]any{"action": "resource_get", "cluster": target.Alias, "kind": "pod", "name": "p", "namespace": "another"}})
			if err != nil || result.IsError {
				t.Fatal("local Kubernetes required Azure or default-only namespace", result, err)
			}
		})
	}
}
