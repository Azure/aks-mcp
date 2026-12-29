package gadgetops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func localRuntime(t *testing.T) *core.Runtime {
	t.Helper()
	rt, err := core.NewRuntime(core.Settings{
		AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"gadget"},
		Clusters: map[string]core.ClusterTarget{
			"local": {
				KubernetesConnection: "kubeconfig", KubeContext: "local",
				Gadget: &core.GadgetSettings{RuntimeNamespace: "gadget", ImageVersion: "v0.56.2"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func TestLocalTargetSupportsGadgetCaptureAndStatus(t *testing.T) {
	rt := localRuntime(t)
	collector := &fakeCollector{early: true, emit: []string{`{"k8s":{"hostnetwork":false,"namespace":"default"},"name":"ok"}`}}
	svc := NewService(rt, collector, nil)
	defer func() { _ = svc.Close() }()

	server := mcp.NewServer(&mcp.Implementation{Name: "local-gadget", Version: "1"}, nil)
	if err := Register(server, svc); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "local-client", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	run, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "inspektor_gadget_observability", Arguments: map[string]any{
		"action": "start", "cluster": "local", "gadget_name": "observe_dns", "request_id": uuid.NewString(), "duration_seconds": 1,
	}})
	if err != nil || run.IsError {
		t.Fatalf("local capture failed: result=%+v err=%v", run, err)
	}
	raw, _ := json.Marshal(run.StructuredContent)
	var payload struct {
		Data struct {
			Mutation struct {
				OperationID string `json:"operation_id"`
				Status      string `json:"status"`
			} `json:"mutation"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.Data.Mutation.OperationID == "" || payload.Data.Mutation.Status != "succeeded" {
		t.Fatalf("unexpected local capture response: %s", raw)
	}
	status, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "inspektor_gadget_observability", Arguments: map[string]any{
		"action": "operation_status", "cluster": "local", "operation_id": payload.Data.Mutation.OperationID,
	}})
	if err != nil || status.IsError {
		t.Fatalf("local operation status failed: result=%+v err=%v", status, err)
	}
	statusRaw, _ := json.Marshal(status.StructuredContent)
	if !bytes.Contains(statusRaw, []byte(payload.Data.Mutation.OperationID)) || !bytes.Contains(statusRaw, []byte(`"status":"succeeded"`)) {
		t.Fatalf("unexpected operation status: %s", statusRaw)
	}
}

func TestLocalCapturePreviewReportsResourceAndScope(t *testing.T) {
	for _, nodeScoped := range []bool{false, true} {
		rt := localRuntime(t)
		settings := rt.Settings()
		target := settings.Clusters["local"]
		target.AllowClusterScoped = true
		target.Gadget.AllowNodeObservation = true
		settings.Clusters["local"] = target
		configured, err := core.NewRuntime(settings)
		if err != nil {
			t.Fatal(err)
		}
		collector := &fakeCollector{}
		svc := NewService(configured, collector, nil)
		in := newCapture()
		in.Cluster, in.DryRun = "local", true
		wantField, wantAfter := "namespace", "default"
		if nodeScoped {
			in.GadgetName, in.Node = "top_blockio", "node-a"
			wantField, wantAfter = "node", "node-a"
		}
		result, err := svc.captureMutation(mutationContext("gadget_start"), "gadget_start", in)
		_ = svc.Close()
		_ = configured.Close()
		if err != nil {
			t.Fatal(err)
		}
		mutation := result.Data.Mutation
		if mutation.Resource != "cluster/local" || mutation.Status != "preview" || len(mutation.Changes) != 2 || mutation.Changes[1].Field != wantField || mutation.Changes[1].After != wantAfter {
			t.Fatalf("preview lost local scope: %+v", mutation)
		}
		if len(collector.prepared) != 1 || collector.prepared[0].runs.Load() != 0 || collector.prepared[0].closed.Load() != 1 {
			t.Fatal("preview ran or leaked capture")
		}
	}
}

func TestLocalTargetRejectsAzureExtensionActionsBeforeProvider(t *testing.T) {
	rt := localRuntime(t)
	provider := &countingExtensionProvider{}
	svc := NewService(rt, nil, provider)
	defer func() { _ = svc.Close() }()
	server := mcp.NewServer(&mcp.Implementation{Name: "local-gadget", Version: "1"}, nil)
	if err := Register(server, svc); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "local-client", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	for _, operation := range []string{"is_deployed", "deploy", "undeploy"} {
		t.Run(operation, func(t *testing.T) {
			args := map[string]any{"action": operation, "cluster": "local"}
			if operation != "is_deployed" {
				args["request_id"] = uuid.NewString()
			}
			result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "inspektor_gadget_observability", Arguments: args})
			encoded, _ := json.Marshal(result)
			if err != nil || !result.IsError || !bytes.Contains(encoded, []byte("capability_unavailable")) {
				t.Fatalf("expected capability error, got result=%+v err=%v", result, err)
			}
		})
	}
	if provider.calls.Load() != 0 {
		t.Fatalf("provider was called for local target: %d", provider.calls.Load())
	}
	credential := &countingCredential{}
	providerDirect := NewExtensionProvider(credential)
	_, err = providerDirect.Get(core.WithBudget(ctx, "gadget_is_deployed"), core.ClusterTarget{KubeContext: "local"})
	var toolErr *core.ToolError
	if !errors.As(err, &toolErr) || toolErr.Code != "capability_unavailable" {
		t.Fatalf("direct extension provider should reject local target: %v", err)
	}
	if credential.calls.Load() != 0 {
		t.Fatalf("direct provider requested token for local target: %d", credential.calls.Load())
	}
}

type countingCredential struct{ calls atomic.Int32 }

func (c *countingCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.calls.Add(1)
	return azcore.AccessToken{}, errors.New("unexpected token request")
}

type countingExtensionProvider struct{ calls atomic.Int32 }

func (p *countingExtensionProvider) Get(context.Context, core.ClusterTarget) (ExtensionStatus, error) {
	p.calls.Add(1)
	return ExtensionStatus{}, nil
}
func (p *countingExtensionProvider) Deploy(context.Context, core.ClusterTarget) (core.MutationResult, string, error) {
	p.calls.Add(1)
	return core.MutationResult{}, "", nil
}
func (p *countingExtensionProvider) Delete(context.Context, core.ClusterTarget) (core.MutationResult, string, error) {
	p.calls.Add(1)
	return core.MutationResult{}, "", nil
}
func (p *countingExtensionProvider) Poll(context.Context, core.ClusterTarget, string) (core.MutationResult, error) {
	p.calls.Add(1)
	return core.MutationResult{}, nil
}
