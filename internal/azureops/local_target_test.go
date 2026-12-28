package azureops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type localCountingCredential struct{ calls atomic.Int32 }

func (c *localCountingCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.calls.Add(1)
	return azcore.AccessToken{}, errors.New("unexpected token request")
}

func TestLocalTargetAzureReadAndWriteFailBeforeToken(t *testing.T) {
	cred := &localCountingCredential{}
	settings := core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"aks", "fleet"}, Clusters: map[string]core.ClusterTarget{
		"local": {KubeContext: "local", KubernetesConnection: "kubeconfig", Namespaces: []string{"default"}, DefaultNamespace: "default"},
	}, Fleets: map[string]core.FleetTarget{"fleet": {ResourceID: fleetID}}}
	rt, err := core.NewRuntime(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	p := NewARMProvider(settings.Clusters, settings.Fleets, nil, cred)
	if _, err = p.GetCluster(core.WithBudget(context.Background(), "aks_cluster_get"), TargetInput{Cluster: "local"}); err == nil {
		t.Fatal("local target unexpectedly allowed ARM read")
	} else {
		var te *core.ToolError
		if !errors.As(err, &te) || te.Code != "capability_unavailable" {
			t.Fatalf("unexpected local read error: %v", err)
		}
	}
	if _, err = (management{rt: rt, p: p}).cluster("local", "", "GET"); err == nil {
		t.Fatal("local target unexpectedly allowed ARM mutation planning")
	} else {
		var te *core.ToolError
		if !errors.As(err, &te) || te.Code != "capability_unavailable" {
			t.Fatalf("unexpected local mutation error: %v", err)
		}
	}
	if got := cred.calls.Load(); got != 0 {
		t.Fatalf("local target acquired Azure token %d times", got)
	}
}

func TestFleetMemberAddRejectsLocalSecondaryClusterBeforeDispatch(t *testing.T) {
	cred := &localCountingCredential{}
	settings := core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"fleet"}, Clusters: map[string]core.ClusterTarget{
		"local": {KubeContext: "local", KubernetesConnection: "kubeconfig", Namespaces: []string{"default"}, DefaultNamespace: "default"},
	}, Fleets: map[string]core.FleetTarget{"fleet": {ResourceID: fleetID}}}
	rt, err := core.NewRuntime(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	if err = RegisterMutations(s, rt, NewARMProvider(settings.Clusters, settings.Fleets, nil, cred)); err != nil {
		t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	serverSession, err := s.Connect(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "client"}, nil)
	cs, err := client.Connect(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "aks_fleet_admin", Arguments: map[string]any{
		"action": "member_add", "fleet": "fleet", "member": "member", "cluster": "local", "request_id": uuid.NewString(),
	}})
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(r.Content)
	if !r.IsError || !strings.Contains(string(wire), "capability_unavailable") {
		body, _ := json.Marshal(r)
		t.Fatalf("local secondary cluster unexpectedly accepted: %s", body)
	}
	if got := cred.calls.Load(); got != 0 {
		t.Fatalf("local secondary cluster acquired Azure token %d times", got)
	}
}
