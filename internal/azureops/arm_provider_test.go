package azureops

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

type testCredential struct{}

func (testCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test", ExpiresOn: time.Now().Add(time.Hour)}, nil
}
func TestARMProviderUsesFixedGETAndBearer(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("method %s", r.Method)
		}
		if r.URL.Path != "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("missing auth")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"location":"eastus","properties":{"provisioningState":"Succeeded","kubernetesVersion":"1.30","nodeResourceGroup":"MC_g_c"}}`))
	}))
	defer s.Close()
	p := NewARMProvider(map[string]core.ClusterTarget{"prod": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", SubscriptionID: "s", ResourceGroup: "g", Name: "c"}}, nil, nil, &testCredential{})
	p.httpClient = &http.Client{Transport: roundTripper{base: s.Client().Transport, prefix: s.URL}}
	v, e := p.GetCluster(core.WithBudget(context.Background(), "test"), TargetInput{Cluster: "prod"})
	if e != nil {
		t.Fatal(e)
	}
	if v.Location != "eastus" || v.KubernetesVersion != "1.30" {
		t.Fatalf("unexpected %#v", v)
	}
}

func TestListConfiguredTargetsMatchesAliasExactlyAndGUIDCaseInsensitively(t *testing.T) {
	p := NewARMProvider(map[string]core.ClusterTarget{
		"prod": {SubscriptionID: "ABCDEF", Name: "prod"},
		"Prod": {SubscriptionID: "other", Name: "Prod"},
	}, nil, map[string]string{"Prod": "abcdef"}, testCredential{})
	page, err := p.ListConfiguredTargets(context.Background(), SubscriptionInput{Subscription: "Prod"}, Pagination{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Alias != "prod" {
		t.Fatalf("unexpected exact alias/GUID matching: %#v %v", page, err)
	}
	if _, err = p.ListConfiguredTargets(context.Background(), SubscriptionInput{Subscription: "prod"}, Pagination{}); err == nil {
		t.Fatal("matched alias case-insensitively")
	}
}

func TestConfiguredFleetHubRejectsRedirects(t *testing.T) {
	var destinationCalls atomic.Int32
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destinationCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	var sourceCalls atomic.Int32
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("configured hub identity lost")
		}
		http.Redirect(w, r, destination.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: source.Certificate().Raw})
	ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: destination.Certificate().Raw})...)
	config := clientcmdapi.Config{
		Clusters:  map[string]*clientcmdapi.Cluster{"hub": {Server: source.URL, CertificateAuthorityData: ca}},
		Contexts:  map[string]*clientcmdapi.Context{"hub": {Cluster: "hub", AuthInfo: "hub"}},
		AuthInfos: map[string]*clientcmdapi.AuthInfo{"hub": {Token: "fixture-token"}},
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(config, path); err != nil {
		t.Fatal(err)
	}
	target := core.FleetTarget{ResourceID: fleetID, KubeContext: "hub"}
	resolve := HubFromSettings(core.Settings{Kubeconfig: path, TimeoutSeconds: 5, Fleets: map[string]core.FleetTarget{"f": target}})
	client, err := resolve(target)
	if err != nil {
		t.Fatal(err)
	}
	gvr := schema.GroupVersionResource{Group: "placement.kubernetes-fleet.io", Version: "v1beta1", Resource: "clusterresourceplacements"}
	if _, err = client.Resource(gvr).List(context.Background(), metav1.ListOptions{}); err == nil || sourceCalls.Load() != 0 {
		t.Fatal("Fleet hub bypassed budget", err)
	}
	if _, err = client.Resource(gvr).List(core.WithBudget(context.Background(), "aks_fleet_placements_list"), metav1.ListOptions{}); err == nil || sourceCalls.Load() != 1 || destinationCalls.Load() != 0 {
		t.Fatalf("Fleet hub followed redirect: source=%d destination=%d err=%v", sourceCalls.Load(), destinationCalls.Load(), err)
	}
}

func TestARMProviderPreservesSafeErrorMetadataWithoutBody(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-ms-request-id", "11111111-1111-4111-8111-111111111111")
		w.Header().Set("x-ms-correlation-request-id", "22222222-2222-4222-8222-222222222222")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":"QuotaExceeded","message":"secret provider payload"}}`))
	}))
	defer s.Close()
	p := NewARMProvider(map[string]core.ClusterTarget{"prod": {ResourceID: clusterID, SubscriptionID: "s", Name: "c"}}, nil, nil, &testCredential{})
	p.httpClient = &http.Client{Transport: roundTripper{base: s.Client().Transport, prefix: s.URL}}
	_, err := p.GetCluster(core.WithBudget(context.Background(), "aks_cluster_get"), TargetInput{Cluster: "prod"})
	if err == nil {
		t.Fatal("expected provider error")
	}
	var te *core.ToolError
	if !errors.As(err, &te) {
		t.Fatalf("expected ToolError, got %T: %v", err, err)
	}
	if te.Code != "rate_limited" || te.Details == nil || te.Details.ProviderCode != "QuotaExceeded" || te.Details.HTTPStatus != 429 || te.Details.RequestID == "" || te.Details.CorrelationID == "" {
		t.Fatalf("missing safe provider details: %+v", te)
	}
	if strings.Contains(err.Error(), "secret provider payload") {
		t.Fatal("provider response body leaked")
	}
}

type roundTripper struct {
	base   http.RoundTripper
	prefix string
}

func (r roundTripper) RoundTrip(q *http.Request) (*http.Response, error) {
	u := *q.URL
	t, _ := url.Parse(r.prefix)
	u.Scheme = t.Scheme
	u.Host = t.Host
	q.URL = &u
	return r.base.RoundTrip(q)
}
func TestPlacementProviderUsesFixedGVR(t *testing.T) {
	f := fake.NewSimpleDynamicClient(runtime.NewScheme(), &unstructured.Unstructured{Object: map[string]any{"apiVersion": "placement.kubernetes-fleet.io/v1beta1", "kind": "ClusterResourcePlacement", "metadata": map[string]any{"name": "p1"}, "status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterResourcePlacementApplied", "status": "True"}}}}})
	p := NewARMProvider(nil, map[string]core.FleetTarget{"f": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/f", Name: "f", KubeContext: "hub", AllowClusterScoped: true}}, nil, nil)
	p.hub = func(core.FleetTarget) (dynamic.Interface, error) { return f, nil }
	v, e := p.GetPlacement(context.Background(), PlacementInput{Fleet: "f", Placement: "p1"})
	if e != nil {
		t.Fatal(e)
	}
	if v.Name != "p1" || v.State != "True" {
		t.Fatalf("unexpected %#v", v)
	}
	_ = schema.GroupVersionResource{}
}

func TestNetworkAndComputeFollowRelatedResourcePaths(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/managedClusters/c"):
			_, _ = w.Write([]byte(`{"properties":{"nodeResourceGroup":"MC_rg_c","agentPoolProfiles":[{"vnetSubnetID":"/subscriptions/s/resourceGroups/net/providers/Microsoft.Network/virtualNetworks/v/subnets/s1/"}]}}`))
		case strings.Contains(r.URL.Path, "/virtualNetworks/v/subnets/s1"):
			_, _ = w.Write([]byte(`{"id":"/subscriptions/s/resourceGroups/net/providers/Microsoft.Network/virtualNetworks/v/subnets/s1","name":"s1","properties":{"networkSecurityGroup":{"id":"/subscriptions/s/resourceGroups/net/providers/Microsoft.Network/networkSecurityGroups/n"}}}`))
		case strings.Contains(r.URL.Path, "/virtualMachineScaleSets") && strings.HasSuffix(r.URL.Path, "virtualMachineScaleSets"):
			_, _ = w.Write([]byte(`{"value":[{"name":"vmss1","tags":{"aks-managed-poolName":"pool1"},"sku":{"name":"Standard_D2s_v5"},"properties":{}}]}`))
		case strings.Contains(r.URL.Path, "/virtualMachines"):
			_, _ = w.Write([]byte(`{"value":[{"instanceId":"0","properties":{"instanceView":{"statuses":[{"code":"PowerState/running","displayStatus":"VM running"}]}}}]}`))
		default:
			_, _ = w.Write([]byte(`{"value":[]}`))
		}
	}))
	defer s.Close()
	p := NewARMProvider(map[string]core.ClusterTarget{"prod": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", SubscriptionID: "s", Name: "c"}}, nil, nil, &testCredential{})
	p.httpClient = &http.Client{Transport: roundTripper{base: s.Client().Transport, prefix: s.URL}}
	ctx := core.WithBudget(context.Background(), "test")
	n, e := p.GetNetwork(ctx, NetworkInput{Cluster: "prod", ResourceType: NetworkSubnet}, Pagination{})
	if e != nil || len(n.Items) < 1 {
		t.Fatalf("network: %#v %v", n, e)
	}
	c, e := p.GetNodePoolCompute(core.WithBudget(context.Background(), "test"), ComputeInput{Cluster: "prod", NodePool: "pool1", IncludeInstances: true}, Pagination{})
	if e != nil || len(c.Items) != 2 || c.Items[1].PowerState != "VM running" {
		t.Fatalf("compute: %#v %v", c, e)
	}
}
