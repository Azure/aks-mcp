package kubeops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func managementRuntime(t *testing.T, serverURL string, profiles map[string]core.Profile, scoped bool) *core.Runtime {
	t.Helper()
	path := t.TempDir() + "/config"
	content := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: %s\n    insecure-skip-tls-verify: true\ncontexts:\n- name: cctx\n  context:\n    cluster: c\n    user: u\ncurrent-context: cctx\nusers:\n- name: u\n  user: {}\n", serverURL)
	if err := writeFile(path, []byte(content)); err != nil {
		t.Fatal(err)
	}
	settings := core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"kubernetes"}, Kubeconfig: path, Profiles: profiles,
		Clusters: map[string]core.ClusterTarget{"prod": {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c", KubeContext: "cctx", Namespaces: []string{"allowed"}, DefaultNamespace: "allowed", AllowClusterScoped: scoped}}}
	rt, err := core.NewRuntime(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func writeFile(path string, b []byte) error { return os.WriteFile(path, b, 0600) }

func groupedCall(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestScaleDryRunAndRequestReplay(t *testing.T) {
	var gets, patches atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/apps/v1/namespaces/allowed/deployments/api" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			gets.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"7","uid":"u1"},"spec":{"replicas":1}}`))
			return
		}
		if r.Method == http.MethodPatch {
			w.Header().Set("Content-Type", "application/json")
			var patch []map[string]any
			if e := json.NewDecoder(r.Body).Decode(&patch); e != nil {
				t.Error(e)
			}
			if len(patch) != 2 || patch[0]["op"] != "test" || patch[0]["path"] != "/metadata/resourceVersion" || patch[0]["value"] != "7" || patch[1]["path"] != "/spec/replicas" || patch[1]["value"] != float64(2) {
				t.Errorf("unexpected scale patch %v", patch)
			}
			patches.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"8","uid":"u1"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	rt := managementRuntime(t, api.URL, nil, false)
	cs, done := session(t, rt)
	defer done()
	id := uuid.NewString()
	args := map[string]any{"action": "scale", "cluster": "prod", "kind": "deployment", "name": "api", "namespace": "allowed", "resource_version": "7", "uid": "u1", "replicas": 2, "request_id": id, "dry_run": true}
	preview := groupedCall(t, cs, "k8s_modify", args)
	if preview.IsError || patches.Load() != 0 || gets.Load() != 1 {
		t.Fatalf("dry run wrote or skipped preflight: %+v gets=%d patches=%d", preview, gets.Load(), patches.Load())
	}
	args["dry_run"] = false
	first := groupedCall(t, cs, "k8s_modify", args)
	if first.IsError || patches.Load() != 1 {
		t.Fatalf("mutation failed or wrong writes: %+v patches=%d", first, patches.Load())
	}
	assertMutationStatus(t, first, "succeeded")
	second := groupedCall(t, cs, "k8s_modify", args)
	if second.IsError || patches.Load() != 1 {
		t.Fatalf("request replay dispatched again: %+v patches=%d", second, patches.Load())
	}
	assertMutationStatus(t, second, "succeeded")
	args["replicas"] = 3
	conflict := groupedCall(t, cs, "k8s_modify", args)
	if !conflict.IsError || patches.Load() != 1 {
		t.Fatal("changed request binding dispatched", conflict)
	}
}

func TestScalePreviewUsesDefaultReplicasButPreservesExplicitZero(t *testing.T) {
	for _, tc := range []struct{ spec, before string }{{`{}`, "1"}, {`{"replicas":0}`, "0"}, {`{"replicas":3}`, "3"}} {
		t.Run(tc.before, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/apis/apps/v1/namespaces/allowed/deployments/api" {
					t.Errorf("preview dispatched unexpected request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"7"},"spec":%s}`, tc.spec)
			}))
			defer api.Close()
			rt := managementRuntime(t, api.URL, nil, false)
			cs, done := session(t, rt)
			defer done()
			result := groupedCall(t, cs, "k8s_modify", map[string]any{"action": "scale", "cluster": "prod", "kind": "deployment", "name": "api", "namespace": "allowed", "resource_version": "7", "replicas": 2, "request_id": uuid.NewString(), "dry_run": true})
			if result.IsError {
				t.Fatal(toolText(result))
			}
			data := structured(t, result)["data"].(map[string]any)
			changes := data["changes"].([]any)
			if len(changes) != 1 || changes[0].(map[string]any)["before"] != tc.before || changes[0].(map[string]any)["after"] != "2" {
				t.Fatal("incorrect replica preview", changes)
			}
		})
	}
}

func TestImageSetUsesTrustedProfileAndNamedContainer(t *testing.T) {
	var writes atomic.Int32
	var patch []map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/apps/v1/namespaces/allowed/deployments/api" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"7","uid":"u1"},"spec":{"template":{"spec":{"containers":[{"name":"api","image":"old"},{"name":"sidecar","image":"side"}]}}}}`))
			return
		}
		if r.Method == http.MethodPatch {
			w.Header().Set("Content-Type", "application/json")
			writes.Add(1)
			_ = json.NewDecoder(r.Body).Decode(&patch)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"8","uid":"u1"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer api.Close()
	profiles := map[string]core.Profile{"approved": {Kind: "image", Targets: []string{"prod"}, Spec: json.RawMessage(`{"image":"registry.example/app:v1"}`)}}
	rt := managementRuntime(t, api.URL, profiles, false)
	cs, done := session(t, rt)
	defer done()
	r := groupedCall(t, cs, "k8s_modify", map[string]any{"action": "image_set", "cluster": "prod", "kind": "deployment", "name": "api", "namespace": "allowed", "resource_version": "7", "uid": "u1", "container": "api", "image_profile": "approved", "request_id": uuid.NewString()})
	if r.IsError || writes.Load() != 1 || len(patch) != 2 {
		t.Fatalf("image mutation failed: %+v writes=%d patch=%v", r, writes.Load(), patch)
	}
	b, _ := json.Marshal(patch)
	if string(b) == "" || !strings.Contains(string(b), "containers/0/image") || strings.Contains(string(b), "containers/1/image") {
		t.Fatalf("image patch touched wrong containers: %s", b)
	}
}

func TestMutationScopeAndStaleVersionDoNotWrite(t *testing.T) {
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch || r.Method == http.MethodDelete {
			writes.Add(1)
		}
		http.Error(w, "conflict", http.StatusConflict)
	}))
	defer api.Close()
	rt := managementRuntime(t, api.URL, nil, false)
	cs, done := session(t, rt)
	defer done()
	base := map[string]any{"action": "scale", "cluster": "prod", "kind": "deployment", "name": "api", "namespace": "denied", "resource_version": "old", "replicas": 2, "request_id": uuid.NewString()}
	if r := groupedCall(t, cs, "k8s_modify", base); !r.IsError || writes.Load() != 0 {
		t.Fatalf("out of scope mutation reached server: %+v writes=%d", r, writes.Load())
	}
	base["namespace"] = "allowed"
	base["resource_version"] = ""
	base["request_id"] = uuid.NewString()
	if r := groupedCall(t, cs, "k8s_modify", base); !r.IsError || writes.Load() != 0 {
		t.Fatalf("invalid concurrency input reached server: %+v writes=%d", r, writes.Load())
	}
}

func assertMutationStatus(t *testing.T, result *mcp.CallToolResult, want string) {
	t.Helper()
	b, _ := json.Marshal(result.StructuredContent)
	var out core.Result[core.MutationResult]
	if e := json.Unmarshal(b, &out); e != nil || result.IsError || out.Data.Status != want {
		wire, _ := json.Marshal(result)
		t.Fatalf("want status %s, got %s (%v)", want, wire, e)
	}
}

func TestDeleteUsesIdentityPreconditionsAndRejectsNamespaces(t *testing.T) {
	var calls, writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/apis/apps/v1/namespaces/allowed/deployments/api" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"7","uid":"u1"}}`))
			return
		}
		if r.Method == http.MethodDelete {
			writes.Add(1)
			var body map[string]any
			if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
				t.Error(e)
			}
			pre, ok := body["preconditions"].(map[string]any)
			if !ok || pre["uid"] != "u1" || pre["resourceVersion"] != "7" {
				t.Errorf("missing delete preconditions %v", body)
			}
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","status":"Success"}`))
			return
		}
		t.Error("unexpected write", r.Method)
		http.Error(w, "unexpected", 500)
	}))
	defer api.Close()
	rt := managementRuntime(t, api.URL, nil, true)
	cs, done := session(t, rt)
	defer done()
	args := map[string]any{"action": "resource_delete", "cluster": "prod", "kind": "namespace", "name": "forbidden", "uid": "u1", "resource_version": "7", "request_id": uuid.NewString(), "dry_run": true}
	if r := groupedCall(t, cs, "k8s_admin", args); !r.IsError || calls.Load() != 0 {
		t.Fatal("namespace escaped scope", r, calls.Load())
	}
	args["kind"] = "node"
	args["name"] = "node-1"
	if r := groupedCall(t, cs, "k8s_admin", args); !r.IsError || calls.Load() != 0 {
		t.Fatal("unsupported delete reached provider")
	}
	args["kind"] = "deployment"
	args["name"] = "api"
	args["namespace"] = "allowed"
	assertMutationStatus(t, groupedCall(t, cs, "k8s_admin", args), "preview")
	if writes.Load() != 0 {
		t.Fatal("preview deleted")
	}
	args["dry_run"] = false
	args["resource_version"] = "stale"
	if r := groupedCall(t, cs, "k8s_admin", args); !r.IsError || writes.Load() != 0 {
		t.Fatal("stale version deleted")
	}
	args["resource_version"] = "7"
	args["request_id"] = uuid.NewString()
	assertMutationStatus(t, groupedCall(t, cs, "k8s_admin", args), "succeeded")
	if writes.Load() != 1 {
		t.Fatal("missing delete")
	}
}

func TestCreateUsesFixedProfileAndReplicaBounds(t *testing.T) {
	var reads, writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			reads.Add(1)
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
		case http.MethodPost:
			writes.Add(1)
			if r.URL.Path != "/apis/apps/v1/namespaces/allowed/deployments" {
				t.Errorf("wrong create path %s", r.URL.Path)
			}
			var body map[string]any
			if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
				t.Error(e)
			}
			meta, _ := body["metadata"].(map[string]any)
			spec, _ := body["spec"].(map[string]any)
			if body["kind"] != "Deployment" || body["apiVersion"] != "apps/v1" || meta["name"] != "api" || meta["namespace"] != "allowed" || spec["replicas"] != float64(3) {
				t.Errorf("wrong profile override: %v", body)
			}
			for _, key := range []string{"uid", "resourceVersion", "generateName", "managedFields"} {
				if _, ok := meta[key]; ok {
					t.Errorf("volatile profile field retained: %s", key)
				}
			}
			if _, ok := body["status"]; ok {
				t.Error("profile status retained")
			}
			_ = json.NewEncoder(w).Encode(body)
		default:
			t.Error("unexpected method", r.Method)
			http.Error(w, "unexpected", 500)
		}
	}))
	defer api.Close()
	min, max := 1, 4
	profiles := map[string]core.Profile{"deployment": {Kind: "kubernetes/Deployment", Targets: []string{"prod"}, MinReplicas: &min, MaxReplicas: &max, Spec: json.RawMessage(`{"kind":"Pod","apiVersion":"v1","metadata":{"name":"ignored","namespace":"denied","uid":"old","resourceVersion":"old","generateName":"wrong-","managedFields":[]},"status":{"readyReplicas":99},"spec":{"replicas":2,"selector":{"matchLabels":{"app":"api"}},"template":{"metadata":{"labels":{"app":"api"}},"spec":{"containers":[{"name":"api","image":"approved"}]}}}}`)}}
	rt := managementRuntime(t, api.URL, profiles, false)
	cs, done := session(t, rt)
	defer done()
	args := map[string]any{"action": "resource_create", "cluster": "prod", "profile": "deployment", "name": "api", "namespace": "allowed", "replicas": 5, "request_id": uuid.NewString(), "dry_run": true}
	if r := groupedCall(t, cs, "k8s_admin", args); !r.IsError || reads.Load() != 0 || writes.Load() != 0 {
		t.Fatal("replica cap not checked before API", r)
	}
	args["replicas"] = 3
	assertMutationStatus(t, groupedCall(t, cs, "k8s_admin", args), "preview")
	if writes.Load() != 0 {
		t.Fatal("preview created")
	}
	args["dry_run"] = false
	assertMutationStatus(t, groupedCall(t, cs, "k8s_admin", args), "succeeded")
	if writes.Load() != 1 {
		t.Fatal("missing create")
	}
}

func TestCordonAddsMissingUnschedulableField(t *testing.T) {
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/nodes/node-1" {
			t.Errorf("wrong node path %s", r.URL.Path)
		}
		if r.Method == http.MethodPatch {
			writes.Add(1)
			var patch []map[string]any
			_ = json.NewDecoder(r.Body).Decode(&patch)
			if len(patch) != 2 || patch[0]["path"] != "/metadata/resourceVersion" || patch[0]["op"] != "test" || patch[1]["path"] != "/spec/unschedulable" || patch[1]["op"] != "add" || patch[1]["value"] != true {
				t.Errorf("unsafe node patch %v", patch)
			}
		}
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Node","metadata":{"name":"node-1","resourceVersion":"7","uid":"n1"},"spec":{}}`))
	}))
	defer api.Close()
	rt := managementRuntime(t, api.URL, nil, true)
	cs, done := session(t, rt)
	defer done()
	args := map[string]any{"action": "node_cordon", "cluster": "prod", "node": "node-1", "resource_version": "7", "request_id": uuid.NewString()}
	assertMutationStatus(t, groupedCall(t, cs, "k8s_admin", args), "succeeded")
	if writes.Load() != 1 {
		t.Fatal("missing cordon")
	}
}

func TestKubernetesRetryAfterNeverResendsMutation(t *testing.T) {
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"allowed","resourceVersion":"7"},"spec":{"replicas":1}}`))
			return
		}
		writes.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"TooManyRequests","code":429}`))
	}))
	defer api.Close()
	rt := managementRuntime(t, api.URL, nil, false)
	cs, done := session(t, rt)
	defer done()
	args := map[string]any{"action": "scale", "cluster": "prod", "kind": "deployment", "name": "api", "resource_version": "7", "replicas": 2, "request_id": uuid.NewString()}
	assertMutationStatus(t, groupedCall(t, cs, "k8s_modify", args), "unknown")
	if writes.Load() != 1 {
		t.Fatal("automatic write retry", writes.Load())
	}
	assertMutationStatus(t, groupedCall(t, cs, "k8s_modify", args), "unknown")
	if writes.Load() != 1 {
		t.Fatal("unknown write replayed")
	}
}

func TestCreatePreviewDistinguishesProfilesAndRefusesOversizedWrite(t *testing.T) {
	var reads, writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		} else {
			reads.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
	}))
	defer api.Close()
	profiles := map[string]core.Profile{}
	for _, alias := range []string{"small", "large", "oversized"} {
		replicas, count := 1, 1
		if alias == "large" {
			replicas = 5
		}
		if alias == "oversized" {
			count = 20
		}
		containers := []any{}
		for i := 0; i < count; i++ {
			containers = append(containers, map[string]any{"name": fmt.Sprintf("c%d", i), "image": "app:" + alias, "env": []any{map[string]any{"name": "PASSWORD", "value": "do-not-expose"}}})
		}
		body := map[string]any{"spec": map[string]any{"replicas": replicas, "selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}, "template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "api"}}, "spec": map[string]any{"containers": containers, "initContainers": []any{map[string]any{"name": "setup", "image": "init:v1"}}}}}}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		profiles[alias] = core.Profile{Kind: "kubernetes/Deployment", Targets: []string{"prod"}, Spec: raw}
	}
	rt := managementRuntime(t, api.URL, profiles, false)
	cs, done := session(t, rt)
	defer done()
	for _, alias := range []string{"small", "large", "oversized"} {
		for _, dry := range []bool{true, false} {
			if alias != "oversized" && !dry {
				continue
			}
			args := map[string]any{"action": "resource_create", "cluster": "prod", "name": "api", "profile": alias, "request_id": uuid.NewString(), "dry_run": dry}
			out := groupedCall(t, cs, "k8s_admin", args)
			raw, _ := json.Marshal(out)
			if alias == "oversized" {
				if !out.IsError {
					t.Fatal("oversized summary accepted")
				}
				continue
			}
			if out.IsError || !strings.Contains(string(raw), "app:"+alias) || !strings.Contains(string(raw), "init_image/setup") || strings.Contains(string(raw), "do-not-expose") {
				t.Fatalf("invalid preview %s", raw)
			}
			var result core.Result[core.MutationResult]
			data, _ := json.Marshal(out.StructuredContent)
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			want := "1"
			if alias == "large" {
				want = "5"
			}
			found := false
			for _, change := range result.Data.Changes {
				if change.Field == "replicas" && change.After == want {
					found = true
				}
			}
			if !found {
				t.Fatal("replica preview missing", result)
			}
		}
	}
	if writes.Load() != 0 || reads.Load() != 2 {
		t.Fatalf("preview budget did not reject before provider access: reads=%d writes=%d", reads.Load(), writes.Load())
	}
}
