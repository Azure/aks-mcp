package server

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/aksconnection"
	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/aks-mcp/internal/kubeops"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

type lifecycleTransport func(*http.Request) (*http.Response, error)

func (f lifecycleTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type lifecycleCredential struct{}

func (lifecycleCredential) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "private-" + opts.Scopes[0], ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func TestCreateClusterThenDeployWithoutKubeconfigOrRestart(t *testing.T) {
	const id = "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/new"
	var exists, deployed atomic.Bool
	var generation, armCalls, credentialCalls, writes atomic.Int32
	generation.Store(1)
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer certServer.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certServer.Certificate().Raw})
	oldTransport := http.DefaultTransport
	http.DefaultTransport = lifecycleTransport(func(req *http.Request) (*http.Response, error) {
		status := 200
		var body any = map[string]any{}
		fqdn := "cluster" + strconv.Itoa(int(generation.Load())) + ".azmk8s.io"
		if req.URL.Host == "management.azure.com" {
			armCalls.Add(1)
			if req.Header.Get("Authorization") != "Bearer private-https://management.azure.com/.default" {
				t.Error("wrong ARM identity")
			}
			switch {
			case req.Method == http.MethodPut && req.URL.Path == id:
				if req.Header.Get("If-None-Match") != "*" {
					t.Error("create lacks precondition")
				}
				exists.Store(true)
			case req.Method == http.MethodDelete && req.URL.Path == id:
				exists.Store(false)
				deployed.Store(false)
			case req.Method == http.MethodGet && req.URL.Path == id:
				if !exists.Load() {
					status = 404
				}
			case req.Method == http.MethodPost && req.URL.Path == id+"/listClusterUserCredential":
				credentialCalls.Add(1)
				if !exists.Load() {
					t.Error("credentials requested before resource exists")
				}
				cfg := clientapi.Config{CurrentContext: "c", Contexts: map[string]*clientapi.Context{"c": {Cluster: "c", AuthInfo: "u"}}, Clusters: map[string]*clientapi.Cluster{"c": {Server: "https://" + fqdn, CertificateAuthorityData: ca}}, AuthInfos: map[string]*clientapi.AuthInfo{"u": {Exec: &clientapi.ExecConfig{Command: "must-not-run", Args: []string{"private-plugin-data"}}}}}
				raw, e := clientcmd.Write(cfg)
				if e != nil {
					t.Error(e)
				}
				body = map[string]any{"kubeconfigs": []any{map[string]any{"value": raw}}}
			default:
				t.Error("unexpected Azure request", req.Method, req.URL.Path)
				status = 400
			}
			if req.URL.Path == id {
				body = map[string]any{"id": id, "properties": map[string]any{"fqdn": fqdn, "provisioningState": "Succeeded", "aadProfile": map[string]any{"managed": true}}}
			}
		} else {
			if req.URL.Host != fqdn || req.Header.Get("Authorization") != "Bearer private-6dae42f8-4368-4678-94ff-3960e28e3630/.default" {
				t.Error("wrong Kubernetes endpoint or identity")
			}
			switch {
			case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/deployments/app"):
				if !deployed.Load() {
					status = 404
					body = map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404}
				} else {
					body = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "app", "namespace": "allowed"}, "spec": map[string]any{"replicas": 1}}
				}
			case req.Method == http.MethodPost && req.URL.Path == "/apis/apps/v1/namespaces/allowed/deployments":
				writes.Add(1)
				deployed.Store(true)
				if e := json.NewDecoder(req.Body).Decode(&body); e != nil {
					t.Error(e)
				}
				status = 201
			default:
				t.Error("unexpected Kubernetes request", req.Method, req.URL.Path)
				status = 400
			}
		}
		raw, _ := json.Marshal(body)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	dir := t.TempDir()
	settings := core.Settings{AccessLevel: "admin", StateDir: filepath.Join(dir, "state"), Kubeconfig: filepath.Join(dir, "must-not-exist"), Toolsets: []string{"aks", "kubernetes"}, Clusters: map[string]core.ClusterTarget{"new": {ResourceID: id, Namespaces: []string{"allowed"}, DefaultNamespace: "allowed"}}, Profiles: map[string]core.Profile{
		"cluster": {Kind: "aks/cluster", Targets: []string{"new"}, Spec: []byte(`{"location":"australiaeast","identity":{"type":"SystemAssigned"},"properties":{"dnsPrefix":"new"}}`)},
		"app":     {Kind: "kubernetes/Deployment", Targets: []string{"new"}, Spec: []byte(`{"metadata":{"labels":{"app":"app"}},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"app"}},"template":{"metadata":{"labels":{"app":"app"}},"spec":{"containers":[{"name":"app","image":"approved.example/app:v1"}]}}}}`)},
	}}
	s, err := New(settings, lifecycleCredential{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	// Keep real connection resolution and auth wrappers, replacing only the
	// Kubernetes network transport with the deterministic API above.
	provider := aksconnection.New(lifecycleCredential{})
	err = kubeops.RegisterWithConnections(s.MCP, s.Runtime, func(ctx context.Context, target core.ClusterTarget) (*rest.Config, error) {
		cfg, err := provider.Config(ctx, target)
		if err != nil {
			return nil, err
		}
		wrap := cfg.WrapTransport
		cfg.WrapTransport = func(http.RoundTripper) http.RoundTripper { return wrap(http.DefaultTransport) }
		return cfg, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if armCalls.Load() != 0 {
		t.Fatal("startup contacted Azure")
	}
	a, b := mcp.NewInMemoryTransports()
	ss, err := s.MCP.Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	call := func(tool string, args map[string]any, wantError bool) *mcp.CallToolResult {
		t.Helper()
		r, e := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := json.Marshal(r)
		if r.IsError != wantError {
			t.Fatalf("%s error=%v result=%s", tool, r.IsError, raw)
		}
		for _, private := range []string{"private-", "certificate-authority-data", "client-key-data", "must-not-run"} {
			if strings.Contains(string(raw), private) {
				t.Fatal("private connection leaked")
			}
		}
		return r
	}
	read := map[string]any{"action": "resource_get", "cluster": "new", "kind": "deployment", "name": "app"}
	call("aks_targets", map[string]any{}, false)
	call("k8s_inspect", map[string]any{"action": "resources_list", "cluster": "new", "kind": "pod", "namespaces": []string{"denied"}}, true)
	call("k8s_admin", map[string]any{"action": "resource_create", "cluster": "new", "profile": "missing", "name": "app", "request_id": uuid.NewString()}, true)
	call("k8s_inspect", map[string]any{"action": "resource_get", "cluster": "missing", "kind": "deployment", "name": "app"}, true)
	if armCalls.Load() != 0 {
		t.Fatal("denied operation fetched credentials")
	}
	call("k8s_inspect", read, true)
	if credentialCalls.Load() != 0 {
		t.Fatal("nonexistent cluster credentials fetched")
	}
	call("aks_admin", map[string]any{"action": "cluster_create", "cluster": "new", "profile": "cluster", "request_id": uuid.NewString()}, false)
	create := map[string]any{"action": "resource_create", "cluster": "new", "profile": "app", "name": "app", "request_id": uuid.NewString(), "dry_run": true}
	call("k8s_admin", create, false)
	if writes.Load() != 0 || credentialCalls.Load() != 1 {
		t.Fatal("dry run wrote or failed to resolve connection")
	}
	create["dry_run"] = false
	result := call("k8s_admin", create, false)
	raw, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(raw), `"status":"succeeded"`) || writes.Load() != 1 || credentialCalls.Load() != 2 {
		t.Fatal("create did not finish with one pinned connection", string(raw))
	}
	before := armCalls.Load()
	call("k8s_admin", create, false)
	if armCalls.Load() != before || writes.Load() != 1 {
		t.Fatal("replay repeated provider access")
	}
	call("k8s_inspect", read, false)
	// A later generation must obtain a fresh endpoint and credentials without restart.
	call("aks_admin", map[string]any{"action": "cluster_delete", "cluster": "new", "request_id": uuid.NewString()}, false)
	call("k8s_inspect", read, true)
	generation.Add(1)
	call("aks_admin", map[string]any{"action": "cluster_create", "cluster": "new", "profile": "cluster", "request_id": uuid.NewString()}, false)
	create["request_id"] = uuid.NewString()
	call("k8s_admin", create, false)
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "k8s_inspect", Arguments: read})
			if e != nil || r.IsError {
				t.Error("concurrent read failed", e)
			}
		}()
	}
	wg.Wait()
	if writes.Load() != 2 {
		t.Fatal("unexpected writes")
	}
	if _, err = os.Stat(settings.Kubeconfig); !os.IsNotExist(err) {
		t.Fatal("kubeconfig was written")
	}
	ledger, err := os.ReadFile(filepath.Join(settings.StateDir, "operations.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(ledger), "private-") || strings.Contains(string(ledger), "certificate-authority-data") {
		t.Fatal("credentials persisted")
	}
}
