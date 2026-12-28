package azureops

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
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
			_, _ = w.Write([]byte(`{"properties":{"nodeResourceGroup":"MC_rg_c","agentPoolProfiles":[{"vnetSubnetID":"/subscriptions/s/resourceGroups/net/providers/Microsoft.Network/virtualNetworks/v/subnets/s1"}]}}`))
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
