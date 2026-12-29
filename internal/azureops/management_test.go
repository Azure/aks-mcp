package azureops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

const clusterID = "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c"

func managementSettings(t *testing.T) core.Settings {
	t.Helper()
	return core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"aks", "fleet"}, Clusters: map[string]core.ClusterTarget{"c": {ResourceID: clusterID}}, Fleets: map[string]core.FleetTarget{"f": {ResourceID: fleetID, KubeContext: "hub", AllowClusterScoped: true}}, Profiles: map[string]core.Profile{
		"cluster":   {Kind: "aks/cluster", Targets: []string{"c"}, Spec: []byte(`{"location":"eastus","identity":{"type":"SystemAssigned"},"properties":{"dnsPrefix":"c","kubernetesVersion":"1.30","agentPoolProfiles":[{"name":"system","count":1,"vmSize":"Standard_D4s_v5","mode":"System","osType":"Linux"}]}}`)},
		"pool":      {Kind: "aks/nodepool", Targets: []string{"c"}, Spec: []byte(`{"properties":{"count":2,"vmSize":"Standard_D4s_v5","mode":"User","osType":"Linux"}}`)},
		"fleet":     {Kind: "fleet/fleet", Targets: []string{"f"}, Spec: []byte(`{"location":"eastus","properties":{}}`)},
		"strategy":  {Kind: "fleet/update_strategy", Targets: []string{"f"}, Spec: []byte(`{"properties":{"strategy":{"stages":[{"name":"canary","groups":[{"name":"a"}]}]}}}`)},
		"run":       {Kind: "fleet/update_run", Targets: []string{"f"}, Spec: []byte(`{"properties":{"managedClusterUpdate":{"upgrade":{"type":"Full","kubernetesVersion":"1.30"}},"strategy":{"stages":[{"name":"canary","groups":[{"name":"a"}]}]}}}`)},
		"placement": {Kind: "fleet/placement", Targets: []string{"f"}, Spec: []byte(`{"apiVersion":"ignored/v1","kind":"Ignored","metadata":{"name":"ignored","namespace":"wrong"},"spec":{"resourceSelectors":[{"group":"","version":"v1","kind":"Namespace","name":"allowed"}]}}`)},
	}}
}
func managementSession(t *testing.T, settings core.Settings, p *ARMProvider) *mcp.ClientSession {
	t.Helper()
	rt, e := core.NewRuntime(settings)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = rt.Close() })
	server := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	if e = RegisterWithProvider(server, rt, p); e != nil {
		t.Fatal(e)
	}
	a, b := mcp.NewInMemoryTransports()
	ss, e := server.Connect(context.Background(), a, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client"}, nil)
	cs, e := client.Connect(context.Background(), b, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}
func managementCall(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (*mcp.CallToolResult, core.MutationResult) {
	t.Helper()
	r, e := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(r.StructuredContent)
	var result core.Result[core.MutationResult]
	_ = json.Unmarshal(b, &result)
	return r, result.Data
}
func requireStatus(t *testing.T, r *mcp.CallToolResult, result core.MutationResult, status string) {
	t.Helper()
	if r.IsError || result.Status != status {
		b, _ := json.Marshal(r)
		t.Fatalf("want %s got %s", status, b)
	}
}

func TestCreationPreviewUsesReviewedFieldsAndEnforcesBudget(t *testing.T) {
	body := map[string]any{"location": "australiaeast", "properties": map[string]any{
		"kubernetesVersion": "1.30",
		"agentPoolProfiles": []any{map[string]any{"name": "system", "vmSize": "Standard_D4s_v5", "count": 3}, map[string]any{"name": "user", "vmSize": "Standard_D2s_v5", "count": 2}},
		"identity":          map[string]any{"principalId": "secret"},
	}}
	changes, err := appendPreviewChanges([]core.Change{{Field: "create", After: "resource"}}, body, "user")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(changes)
	got := string(encoded)
	for _, want := range []string{"australiaeast", "1.30", "user", "Standard_D2s_v5", "2"} {
		if !strings.Contains(got, want) {
			t.Fatalf("preview omitted %q: %s", want, got)
		}
	}
	for _, forbidden := range []string{"system", "principalId", "secret", "Standard_D4s_v5"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("preview leaked %q: %s", forbidden, got)
		}
	}
	if _, err := appendPreviewChanges(make([]core.Change, 32), body, "user"); err == nil || !strings.Contains(err.Error(), "budget_exceeded") {
		t.Fatalf("expected preview budget rejection, got %v", err)
	}
	if _, err := appendPreviewChanges(nil, map[string]any{"location": strings.Repeat("x", 4097)}, ""); err == nil || !strings.Contains(err.Error(), "budget_exceeded") {
		t.Fatalf("expected oversized preview rejection, got %v", err)
	}
}

func TestDiscoveryReportsEffectiveAccessConnectionAndProfiles(t *testing.T) {
	settings := managementSettings(t)
	settings.AccessLevel = "admin"
	settings.Clusters["c"] = core.ClusterTarget{ResourceID: clusterID, SubscriptionID: "s", Name: "c", AccessLevel: "readwrite", KubernetesConnection: "kubeconfig", KubeContext: "dev", Namespaces: []string{"default"}, DefaultNamespace: "default", AllowClusterScoped: true, Gadget: &core.GadgetSettings{AllowNodeObservation: true}}
	p := NewARMProvider(settings.Clusters, settings.Fleets, nil, testCredential{})
	rt, err := core.NewRuntime(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	if err := RegisterWithProvider(s, rt, p); err != nil {
		t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	ss, err := s.Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "client"}, nil)
	cs, err := client.Connect(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "aks_targets", Arguments: map[string]any{"kind": "cluster"}})
	if err != nil || r.IsError {
		t.Fatalf("discovery failed: %v %#v", err, r)
	}
	wire, _ := json.Marshal(r.StructuredContent)
	var result core.Result[Page[TargetSummary]]
	if err := json.Unmarshal(wire, &result); err != nil || len(result.Data.Items) != 1 {
		t.Fatalf("invalid discovery result %s: %v", wire, err)
	}
	target := result.Data.Items[0]
	if target.EffectiveAccessLevel != "readwrite" || target.ConnectionMode != "kubeconfig" || len(target.Profiles) == 0 || target.GadgetEnabled || target.AllowNodeObservation {
		t.Fatalf("discovery omitted effective metadata: %+v", target)
	}
}

func TestEveryARMManagementActionUsesFixedPathAndVerb(t *testing.T) {
	cases := []struct {
		tool, action, method, suffix string
		fleet, create                bool
		args                         map[string]any
	}{
		{"aks_modify", "nodepool_scale", "PUT", "/agentPools/pool", false, false, map[string]any{"node_pool": "pool", "count": 3}},
		{"aks_modify", "autoscaler_set", "PUT", "/agentPools/pool", false, false, map[string]any{"node_pool": "pool", "enabled": true, "min_count": 1, "max_count": 5}},
		{"aks_modify", "autoscaler_set", "PUT", "/agentPools/pool", false, false, map[string]any{"node_pool": "pool", "enabled": false}},
		{"aks_admin", "cluster_create", "PUT", "", false, true, map[string]any{"profile": "cluster"}},
		{"aks_admin", "cluster_delete", "DELETE", "", false, false, nil},
		{"aks_admin", "cluster_start", "POST", "/start", false, false, nil},
		{"aks_admin", "cluster_stop", "POST", "/stop", false, false, nil},
		{"aks_admin", "cluster_upgrade", "PUT", "", false, false, map[string]any{"version": "1.31.1"}},
		{"aks_admin", "nodepool_create", "PUT", "/agentPools/pool", false, true, map[string]any{"profile": "pool", "node_pool": "pool"}},
		{"aks_admin", "nodepool_delete", "DELETE", "/agentPools/pool", false, false, map[string]any{"node_pool": "pool"}},
		{"aks_admin", "nodepool_upgrade", "PUT", "/agentPools/pool", false, false, map[string]any{"node_pool": "pool", "version": "1.31.1"}},
		{"aks_fleet_modify", "member_group_set", "PATCH", "/members/member", true, false, map[string]any{"member": "member", "group": "canary"}},
		{"aks_fleet_modify", "update_run_start", "POST", "/updateRuns/run/start", true, false, map[string]any{"update_run": "run"}},
		{"aks_fleet_modify", "update_run_stop", "POST", "/updateRuns/run/stop", true, false, map[string]any{"update_run": "run"}},
		{"aks_fleet_admin", "fleet_create", "PUT", "", true, true, map[string]any{"profile": "fleet"}},
		{"aks_fleet_admin", "fleet_delete", "DELETE", "", true, false, nil},
		{"aks_fleet_admin", "member_add", "PUT", "/members/member", true, true, map[string]any{"member": "member", "cluster": "c", "group": "canary"}},
		{"aks_fleet_admin", "member_delete", "DELETE", "/members/member", true, false, map[string]any{"member": "member"}},
		{"aks_fleet_admin", "update_strategy_create", "PUT", "/updateStrategies/strategy", true, true, map[string]any{"name": "strategy", "profile": "strategy"}},
		{"aks_fleet_admin", "update_strategy_delete", "DELETE", "/updateStrategies/strategy", true, false, map[string]any{"update_strategy": "strategy"}},
		{"aks_fleet_admin", "update_run_create", "PUT", "/updateRuns/run", true, true, map[string]any{"name": "run", "profile": "run"}},
		{"aks_fleet_admin", "update_run_delete", "DELETE", "/updateRuns/run", true, false, map[string]any{"update_run": "run"}},
	}
	for _, tc := range cases {
		t.Run(tc.action+fmt.Sprint(tc.args), func(t *testing.T) {
			var reads, writes atomic.Int32
			base, version := clusterID, "2024-10-01"
			if tc.fleet {
				base, version = fleetID, "2024-04-01"
			}
			p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("api-version") != version {
					t.Errorf("wrong API version %s", r.URL)
				}
				if r.Method == http.MethodGet {
					reads.Add(1)
					want := strings.TrimSuffix(strings.TrimSuffix(base+tc.suffix, "/start"), "/stop")
					if r.URL.Path != want {
						t.Errorf("wrong preflight %s want %s", r.URL.Path, want)
					}
					if tc.create {
						w.WriteHeader(404)
						return
					}
					_, _ = fmt.Fprint(w, `{"name":"resource","location":"eastus","eTag":"etag-7","identity":{"type":"SystemAssigned","principalId":"readonly"},"properties":{"eTag":"etag-7","count":2,"vmSize":"Standard_D4s_v5","mode":"User","osType":"Linux","enableAutoScaling":false,"kubernetesVersion":"1.30","orchestratorVersion":"1.30","currentOrchestratorVersion":"1.30.0","provisioningState":"Succeeded","networkProfile":{"networkPlugin":"azure"}}}`)
					return
				}
				writes.Add(1)
				if r.Method != tc.method || r.URL.Path != base+tc.suffix {
					t.Errorf("wrong mutation %s %s", r.Method, r.URL.Path)
				}
				if tc.create {
					if r.Header.Get("If-None-Match") != "*" {
						t.Error("create can overwrite")
					}
				} else if !tc.fleet && tc.method == "POST" {
					if r.Header.Get("If-Match") != "" {
						t.Error("invented conditional power operation")
					}
				} else if r.Header.Get("If-Match") != "etag-7" {
					t.Error("missing ETag condition")
				}
				raw, _ := io.ReadAll(r.Body)
				var body map[string]any
				if tc.method == "POST" || tc.method == "DELETE" {
					if len(raw) != 0 {
						t.Errorf("unexpected body %s", raw)
					}
				} else if json.Unmarshal(raw, &body) != nil {
					t.Errorf("invalid body %s", raw)
				}
				if tc.method == "PUT" && !tc.fleet && !tc.create {
					props := body["properties"].(map[string]any)
					if _, ok := props["provisioningState"]; ok {
						t.Error("server state sent in PUT")
					}
					if strings.Contains(tc.suffix, "agentPools") && props["vmSize"] != "Standard_D4s_v5" {
						t.Error("pool configuration erased")
					}
					if tc.action == "nodepool_scale" && props["count"] != float64(3) {
						t.Error("scale value ignored")
					}
					if tc.action == "autoscaler_set" && props["enableAutoScaling"] != tc.args["enabled"] {
						t.Error("autoscaler enabled ignored")
					}
					if tc.action == "cluster_upgrade" {
						if props["kubernetesVersion"] != "1.31.1" || body["location"] != "eastus" || body["identity"].(map[string]any)["type"] != "SystemAssigned" {
							t.Error("invalid cluster upgrade projection")
						}
					}
					if tc.action == "nodepool_upgrade" && props["orchestratorVersion"] != "1.31.1" {
						t.Error("upgrade version ignored")
					}
				}
				if tc.action == "member_add" && properties(body)["clusterResourceId"] != clusterID {
					t.Error("member cluster alias not resolved")
				}
				_, _ = fmt.Fprint(w, `{"properties":{"provisioningState":"Succeeded"}}`)
			})
			cs := managementSession(t, managementSettings(t), p)
			args := map[string]any{"action": tc.action, "request_id": uuid.NewString(), "dry_run": true}
			if tc.fleet {
				args["fleet"] = "f"
			} else {
				args["cluster"] = "c"
			}
			for k, v := range tc.args {
				args[k] = v
			}
			r, data := managementCall(t, cs, tc.tool, args)
			requireStatus(t, r, data, "preview")
			if tc.action == "member_group_set" {
				if len(data.Changes) != 1 || data.Changes[0].Field != "group" || data.Changes[0].Before != "" || data.Changes[0].After != "canary" {
					t.Fatal("unset group must have an empty Before value", data.Changes)
				}
			}
			if tc.create {
				fields := map[string]string{}
				for _, change := range data.Changes {
					fields[change.Field] = change.After
				}
				if profile, ok := tc.args["profile"].(string); ok && fields["profile"] != profile {
					t.Fatal("profile missing from preview", data)
				}
				switch tc.action {
				case "cluster_create":
					if fields["location"] == "" || fields["node_pool"] == "" || fields["node_pool_vm_size"] == "" || fields["node_pool_count"] == "" {
						t.Fatal("cluster summary incomplete", data)
					}
				case "nodepool_create":
					if fields["node_pool"] != "pool" || fields["node_pool_vm_size"] == "" || fields["node_pool_count"] == "" {
						t.Fatal("pool summary incomplete", data)
					}
				case "member_add":
					if fields["member_cluster"] != "c" || fields["member_group"] != "canary" {
						t.Fatal("member summary incomplete", data)
					}
				case "update_run_create":
					if fields["kubernetes_version"] != "1.30" || fields["managed_cluster_update_type"] != "Full" {
						t.Fatal("update summary incomplete", data)
					}
				}
			}
			if writes.Load() != 0 || reads.Load() != 1 {
				t.Fatal("dryrun missing preflight or wrote", reads.Load(), writes.Load())
			}
			args["dry_run"] = false
			r, data = managementCall(t, cs, tc.tool, args)
			requireStatus(t, r, data, "succeeded")
			operation := data.OperationID
			r, data = managementCall(t, cs, tc.tool, args)
			requireStatus(t, r, data, "succeeded")
			if writes.Load() != 1 || data.OperationID != operation {
				t.Fatal("idempotent replay dispatched")
			}
		})
	}
}

func TestARMLROPollingAndUnknownDispatch(t *testing.T) {
	for _, kind := range []string{"async", "signed", "location", "missing", "invalid", "active200"} {
		t.Run(kind, func(t *testing.T) {
			var writes, polls atomic.Int32
			p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "operationStatuses") {
					polls.Add(1)
					if kind == "signed" && (r.URL.Query().Get("c") != "opaque+context" || r.URL.Query().Get("h") != "private-sentinel") {
						t.Error("signed query was not preserved")
					}
					if kind == "async" || kind == "signed" {
						_, _ = fmt.Fprint(w, `{"status":"Succeeded"}`)
					} else {
						w.WriteHeader(204)
					}
					return
				}
				if r.Method == "GET" {
					_, _ = fmt.Fprint(w, `{"location":"eastus","properties":{}}`)
					return
				}
				writes.Add(1)
				if kind == "active200" {
					_, _ = fmt.Fprint(w, `{"properties":{"provisioningState":"Updating"}}`)
					return
				}
				reference := "https://management.azure.com/subscriptions/s/providers/Microsoft.ContainerService/locations/eastus/operationStatuses/abc?api-version=2024-10-01"
				switch kind {
				case "signed":
					w.Header().Set("Azure-AsyncOperation", reference+"&t=timestamp&c=opaque%2Bcontext&s=signature&h=private-sentinel")
				case "async":
					w.Header().Set("Azure-AsyncOperation", reference)
				case "location":
					w.Header().Set("Location", reference)
				case "invalid":
					w.Header().Set("Azure-AsyncOperation", strings.Replace(reference, "/subscriptions/s/", "/subscriptions/other/", 1))
				}
				w.WriteHeader(202)
			})
			cs := managementSession(t, managementSettings(t), p)
			args := map[string]any{"action": "cluster_stop", "cluster": "c", "request_id": uuid.NewString()}
			r, data := managementCall(t, cs, "aks_admin", args)
			if kind == "missing" || kind == "invalid" || kind == "active200" {
				requireStatus(t, r, data, "unknown")
				r, data = managementCall(t, cs, "aks_admin", args)
				requireStatus(t, r, data, "unknown")
				if writes.Load() != 1 {
					t.Fatal("uncertain operation retried")
				}
				return
			}
			requireStatus(t, r, data, "running")
			wire, _ := json.Marshal(r)
			if strings.Contains(string(wire), "operationStatuses") || strings.Contains(string(wire), "management.azure.com") || strings.Contains(string(wire), "private-sentinel") {
				t.Fatal("poll reference leaked")
			}
			r, data = managementCall(t, cs, "aks_inspect", map[string]any{"action": "operation_status", "cluster": "c", "operation_id": data.OperationID})
			requireStatus(t, r, data, "succeeded")
			if polls.Load() != 1 || writes.Load() != 1 {
				t.Fatal("invalid poll flow")
			}
		})
	}
}

func TestARMExistingCreateAndPermissionsFailBeforeWrite(t *testing.T) {
	var calls atomic.Int32
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" {
			t.Error("unexpected write")
		}
		_, _ = fmt.Fprint(w, `{"location":"eastus","properties":{}}`)
	})
	cfg := managementSettings(t)
	target := cfg.Clusters["c"]
	target.AccessLevel = "readonly"
	cfg.Clusters["c"] = target
	cs := managementSession(t, cfg, p)
	r, _ := managementCall(t, cs, "aks_admin", map[string]any{"action": "cluster_delete", "cluster": "c", "request_id": uuid.NewString()})
	if !r.IsError || calls.Load() != 0 {
		t.Fatal("permission ceiling bypassed")
	}
	cs2 := managementSession(t, managementSettings(t), p)
	r, _ = managementCall(t, cs2, "aks_admin", map[string]any{"action": "cluster_create", "cluster": "c", "profile": "cluster", "request_id": uuid.NewString()})
	if !r.IsError || calls.Load() != 1 {
		t.Fatal("create replaced existing resource")
	}
}

func TestPlacementCreateDeleteUseHubAndPreconditions(t *testing.T) {
	for _, omit := range []bool{false, true} {
		t.Run(fmt.Sprintf("omit_identity_%v", omit), func(t *testing.T) { testPlacementCreateDelete(t, omit) })
	}
}
func testPlacementCreateDelete(t *testing.T, omit bool) {
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasPrefix(r.URL.Path, "/apis/placement.kubernetes-fleet.io/v1beta1/clusterresourceplacements") {
			t.Errorf("wrong placement path %s", r.URL.Path)
		}
		switch r.Method {
		case "GET":
			if strings.HasSuffix(r.URL.Path, "/new") {
				w.WriteHeader(404)
				_, _ = fmt.Fprint(w, `{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`)
			} else {
				_, _ = fmt.Fprint(w, `{"apiVersion":"placement.kubernetes-fleet.io/v1beta1","kind":"ClusterResourcePlacement","metadata":{"name":"old","uid":"p1","resourceVersion":"7"},"spec":{}}`)
			}
		case "POST":
			writes.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			meta := body["metadata"].(map[string]any)
			if meta["name"] != "new" || meta["namespace"] != nil || body["kind"] != "ClusterResourcePlacement" {
				t.Errorf("incorrect placement identity %v", body)
			}
			_ = json.NewEncoder(w).Encode(body)
		case "DELETE":
			writes.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			pre := body["preconditions"].(map[string]any)
			if pre["uid"] != "p1" || pre["resourceVersion"] != "7" {
				t.Error("unconditional placement delete")
			}
			_, _ = fmt.Fprint(w, `{"apiVersion":"v1","kind":"Status","status":"Success"}`)
		}
	}))
	defer api.Close()
	cfg := managementSettings(t)
	if omit {
		profile := cfg.Profiles["placement"]
		var body map[string]any
		if err := json.Unmarshal(profile.Spec, &body); err != nil {
			t.Fatal(err)
		}
		delete(body, "apiVersion")
		delete(body, "kind")
		profile.Spec, _ = json.Marshal(body)
		cfg.Profiles["placement"] = profile
	}
	p := NewARMProvider(cfg.Clusters, cfg.Fleets, nil, testCredential{})
	client, e := dynamic.NewForConfig(&rest.Config{Host: api.URL, WrapTransport: func(base http.RoundTripper) http.RoundTripper { return core.BudgetTransport{Base: base} }})
	if e != nil {
		t.Fatal(e)
	}
	p.hub = func(core.FleetTarget) (dynamic.Interface, error) { return client, nil }
	cs := managementSession(t, cfg, p)
	for _, action := range []string{"placement_create", "placement_delete"} {
		args := map[string]any{"action": action, "fleet": "f", "request_id": uuid.NewString(), "dry_run": true}
		if action == "placement_create" {
			args["name"] = "new"
			args["profile"] = "placement"
		} else {
			args["placement"] = "old"
		}
		before := writes.Load()
		r, data := managementCall(t, cs, "aks_fleet_admin", args)
		requireStatus(t, r, data, "preview")
		if action == "placement_create" {
			fields := map[string]string{}
			for _, change := range data.Changes {
				fields[change.Field] = change.After
			}
			if fields["profile"] != "placement" || !strings.Contains(fields["resource_selector_0"], "Namespace") || !strings.Contains(fields["resource_selector_0"], "allowed") {
				t.Fatal("placement summary incomplete", data)
			}
		}
		if writes.Load() != before {
			t.Fatal("placement preview wrote")
		}
		args["dry_run"] = false
		r, data = managementCall(t, cs, "aks_fleet_admin", args)
		requireStatus(t, r, data, "succeeded")
	}
	if writes.Load() != 2 {
		t.Fatal("missing hub writes")
	}
}

func TestARMDefiniteRejectionIsTerminalAndNotReplayed(t *testing.T) {
	var writes atomic.Int32
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Header().Set("ETag", "old")
			_, _ = fmt.Fprint(w, `{"location":"eastus","properties":{}}`)
			return
		}
		writes.Add(1)
		w.WriteHeader(412)
		_, _ = fmt.Fprint(w, `{"error":{"code":"sensitive-upstream-code","message":"private response"}}`)
	})
	cs := managementSession(t, managementSettings(t), p)
	args := map[string]any{"action": "cluster_delete", "cluster": "c", "request_id": uuid.NewString()}
	r, result := managementCall(t, cs, "aks_admin", args)
	requireStatus(t, r, result, "failed")
	if result.ErrorCode != "precondition_failed" {
		t.Fatal(result)
	}
	r, result = managementCall(t, cs, "aks_admin", args)
	requireStatus(t, r, result, "failed")
	if writes.Load() != 1 {
		t.Fatal("rejected request replayed")
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "private response") {
		t.Fatal("upstream response leaked")
	}
}

func TestPollReferenceScopeAndTerminalSemantics(t *testing.T) {
	var calls atomic.Int32
	response := `{"status":"Failed","error":{"code":"sensitive-code","message":"secret"}}`
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("x-ms-request-id", "33333333-3333-4333-8333-333333333333")
		w.Header().Set("x-ms-correlation-request-id", "44444444-4444-4444-8444-444444444444")
		_, _ = fmt.Fprint(w, response)
	})
	goodURL := "https://management.azure.com/subscriptions/s/providers/Microsoft.ContainerService/locations/eastus/operationStatuses/abc?api-version=2024-10-01"
	for _, bad := range []string{strings.Replace(goodURL, "https:", "http:", 1), strings.Replace(goodURL, "management.azure.com", "evil.invalid", 1), strings.Replace(goodURL, "/subscriptions/s/", "/subscriptions/other/", 1), strings.Replace(goodURL, "Microsoft.ContainerService", "Microsoft.Compute", 1), goodURL + "&sig=secret", goodURL + "&h=one&h=two", goodURL + "&t=%0D%0A", goodURL + "&c=" + strings.Repeat("x", 4097), strings.Replace(goodURL, "/locations/", "/../locations/", 1)} {
		raw, _ := json.Marshal(armPollRef{URL: bad, Kind: "async", Resource: clusterID})
		if _, e := p.PollARM(core.WithBudget(context.Background(), "aks_operation_status"), string(raw)); e == nil {
			t.Errorf("accepted poll URL %s", bad)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid poll reference reached provider")
	}
	raw, _ := json.Marshal(armPollRef{URL: goodURL, Kind: "location", Resource: clusterID})
	result, e := p.PollARM(core.WithBudget(context.Background(), "aks_operation_status"), string(raw))
	if e != nil || result.Status != "failed" || result.ErrorCode != "operation_failed" || result.ErrorDetails == nil || result.ErrorDetails.ProviderCode != "sensitive-code" || result.ErrorDetails.HTTPStatus != 200 || result.ErrorDetails.RequestID == "" {
		t.Fatal(result, e)
	}
	response = `{"properties":{}}`
	raw, _ = json.Marshal(armPollRef{URL: goodURL, Kind: "async", Resource: clusterID})
	if _, e = p.PollARM(core.WithBudget(context.Background(), "aks_operation_status"), string(raw)); e == nil {
		t.Fatal("async response missing status accepted")
	}
}

func TestMalformedFleetProfilesFailBeforeProvider(t *testing.T) {
	cases := []struct{ kind, action, raw string }{
		{"fleet/update_strategy", "update_strategy_create", `{"properties":{"strategy":{}}}`},
		{"fleet/update_strategy", "update_strategy_create", `{"properties":{"strategy":{"stages":[]}}}`},
		{"fleet/update_run", "update_run_create", `{"properties":{"managedClusterUpdate":{}}}`},
		{"fleet/update_run", "update_run_create", `{"properties":{"managedClusterUpdate":{"upgrade":{"type":"Full"}},"updateStrategyId":"id","strategy":{"stages":[{"name":"stage"}]}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			var requests atomic.Int32
			p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(404) })
			cfg := managementSettings(t)
			cfg.Profiles["bad"] = core.Profile{Kind: tc.kind, Targets: []string{"f"}, Spec: []byte(tc.raw)}
			cs := managementSession(t, cfg, p)
			args := map[string]any{"action": tc.action, "fleet": "f", "name": "new", "profile": "bad", "request_id": uuid.NewString(), "dry_run": true}
			r, _ := managementCall(t, cs, "aks_fleet_admin", args)
			if !r.IsError || requests.Load() != 0 {
				t.Fatal("malformed profile reached API", r)
			}
		})
	}
}
