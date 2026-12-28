package gadgetops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestExtensionErrorsRetainSafeMetadataWithoutBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-ms-request-id", "77777777-7777-4777-8777-777777777777")
		w.Header().Set("x-ms-correlation-request-id", "88888888-8888-4888-8888-888888888888")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"AuthorizationFailed","message":"gadget-secret"}}`))
	}))
	defer server.Close()
	p := NewExtensionProvider(testCredential{})
	p.client = &http.Client{Transport: rewriteTransport{base: server.Client().Transport, endpoint: server.URL}}
	_, err := p.Get(core.WithBudget(context.Background(), "gadget_is_deployed"), target())
	if err == nil || strings.Contains(err.Error(), "gadget-secret") {
		t.Fatalf("unsafe extension error: %v", err)
	}
	var te *core.ToolError
	if !errors.As(err, &te) || te.Details == nil || te.Details.ProviderCode != "AuthorizationFailed" || te.Details.HTTPStatus != 403 || te.Details.RequestID == "" {
		t.Fatalf("missing extension details: %v", err)
	}
}

type testCredential struct{}

func (testCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test-token"}, nil
}

func target() core.ClusterTarget {
	return core.ClusterTarget{ResourceID: "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.ContainerService/managedClusters/cluster"}
}

func TestExtensionGetUsesFixedPathAndBearer(t *testing.T) {
	var got *http.Request
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"properties":{"provisioningState":"Succeeded","extensionType":"microsoft.inspektorgadget","currentVersion":"0.50.1"}}`))
	}))
	defer s.Close()
	p := NewExtensionProvider(testCredential{})
	p.client = s.Client()
	// Redirect the fixed Azure endpoint to the test server without permitting
	// redirects in the provider itself.
	p.client.Transport = rewriteTransport{base: s.Client().Transport, endpoint: s.URL}
	status, err := p.Get(core.WithBudget(context.Background(), "gadget_is_deployed"), target())
	if err != nil {
		t.Fatal(err)
	}
	if !status.Installed || status.State != "Succeeded" {
		t.Fatalf("unexpected status: %+v", status)
	}
	if got == nil || got.Method != http.MethodGet || got.URL.Path != "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.ContainerService/managedClusters/cluster/providers/Microsoft.KubernetesConfiguration/extensions/inspektor-gadget" || got.URL.Query().Get("api-version") != extensionAPIVersion || got.Header.Get("Authorization") != "Bearer test-token" {
		t.Fatalf("unexpected request: %#v", got)
	}
}

func TestExtensionNotFoundIsAbsent(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	p := NewExtensionProvider(testCredential{})
	p.client = s.Client()
	p.client.Transport = rewriteTransport{base: s.Client().Transport, endpoint: s.URL}
	status, err := p.Get(core.WithBudget(context.Background(), "gadget_is_deployed"), target())
	if err != nil || status.Installed {
		t.Fatalf("expected absent extension, status=%+v err=%v", status, err)
	}
}

func TestExtensionRejectsUntrustedResourceID(t *testing.T) {
	for _, id := range []string{"https://evil/subscriptions/s", "/subscriptions/s/resourceGroups/g/providers/Microsoft.Compute/managedClusters/c", "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c/../x"} {
		if _, err := extensionPath(core.ClusterTarget{ResourceID: id}); err == nil {
			t.Fatalf("accepted %q", id)
		}
	}
}

type rewriteTransport struct {
	base     http.RoundTripper
	endpoint string
}

func (t rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	u := *r.URL
	parsed := strings.TrimPrefix(t.endpoint, "http://")
	_ = parsed
	endpointURL, _ := http.NewRequest(http.MethodGet, t.endpoint, nil)
	u.Scheme, u.Host = endpointURL.URL.Scheme, endpointURL.URL.Host
	clone.URL = &u
	return t.base.RoundTrip(clone)
}

func TestExtensionMutationLifecycle(t *testing.T) {
	rt := testRuntime(t)
	var puts, deletes atomic.Int32
	var exists atomic.Bool
	var deleting atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/managedClusters/dev") {
			if r.Method != "GET" || r.URL.Query().Get("api-version") != "2024-10-01" {
				t.Errorf("incorrect parent request: %s %s", r.Method, r.URL)
			}
			_, _ = w.Write([]byte(`{"location":"australiaeast","secret":"not-copied"}`))
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/providers/Microsoft.KubernetesConfiguration/extensions/inspektor-gadget") || r.URL.Query().Get("api-version") != extensionAPIVersion {
			t.Errorf("incorrect extension target: %s", r.URL)
		}
		switch r.Method {
		case "GET":
			if !exists.Load() {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write([]byte(`{"properties":{"extensionType":"microsoft.inspektorgadget","currentVersion":"0.50.1","provisioningState":"Succeeded"}}`))
		case "PUT":
			puts.Add(1)
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid body")
			}
			props := body["properties"].(map[string]any)
			if body["location"] != "australiaeast" || len(body) != 2 || props["extensionType"] != "microsoft.inspektorgadget" || props["releaseTrain"] != "preview" || props["scope"].(map[string]any)["cluster"].(map[string]any)["releaseNamespace"] != "gadget" {
				t.Errorf("unsafe body: %v", body)
			}
			exists.Store(true)
			w.WriteHeader(202)
		case "DELETE":
			deletes.Add(1)
			deleting.Store(true)
			w.WriteHeader(202)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()
	provider := NewExtensionProvider(testCredential{})
	provider.client = &http.Client{Transport: rewriteTransport{base: server.Client().Transport, endpoint: server.URL}}
	svc := NewService(rt, nil, provider)
	defer func() { _ = svc.Close() }()
	in := ExtensionInput{MutationInput: core.MutationInput{RequestID: uuid.NewString(), DryRun: true}, TargetInput: TargetInput{Cluster: "dev"}}
	result, err := svc.extensionMutation(mutationContext("gadget_deploy"), "gadget_deploy", in)
	if err != nil || result.Data.Status != "preview" || puts.Load() != 0 {
		t.Fatalf("preview %+v %v", result, err)
	}
	in.DryRun = false
	result, err = svc.extensionMutation(mutationContext("gadget_deploy"), "gadget_deploy", in)
	if err != nil || result.Data.Status != "running" || puts.Load() != 1 {
		t.Fatalf("deploy %+v %v", result, err)
	}
	replay, err := svc.extensionMutation(mutationContext("gadget_deploy"), "gadget_deploy", in)
	if err != nil || replay.Data.OperationID != result.Data.OperationID || puts.Load() != 1 {
		t.Fatal("deploy replay repeated PUT")
	}
	target, _ := rt.Target("dev")
	poll := func(ctx context.Context, record core.OperationRecord) (core.MutationResult, error) {
		return provider.Poll(ctx, target, record.PollReference)
	}
	result, err = rt.OperationStatus(mutationContext("gadget_operation_status"), "gadget", "dev", result.Data.OperationID, poll)
	if err != nil || result.Data.Status != "succeeded" {
		t.Fatalf("deploy poll %+v %v", result, err)
	}
	in.RequestID = uuid.NewString()
	result, err = svc.extensionMutation(mutationContext("gadget_undeploy"), "gadget_undeploy", in)
	if err != nil || result.Data.Status != "running" || deletes.Load() != 1 || !deleting.Load() {
		t.Fatalf("delete %+v %v", result, err)
	}
	operationID := result.Data.OperationID
	result, err = rt.OperationStatus(mutationContext("gadget_operation_status"), "gadget", "dev", operationID, poll)
	if err != nil || result.Data.Status != "running" {
		t.Fatalf("delete falsely finished while resource exists: %+v %v", result, err)
	}
	exists.Store(false)
	result, err = rt.OperationStatus(mutationContext("gadget_operation_status"), "gadget", "dev", operationID, poll)
	if err != nil || result.Data.Status != "succeeded" {
		t.Fatalf("delete final %+v %v", result, err)
	}
}

func TestExtensionPollReferenceAndRedirectBoundaries(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Location", "https://example.com/token-leak")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	p := NewExtensionProvider(testCredential{})
	p.client = &http.Client{Transport: rewriteTransport{base: server.Client().Transport, endpoint: server.URL}}
	for _, ref := range []string{`{"resource":"https://example.com","verb":"PUT"}`, `{"resource":"/subscriptions/s/other","verb":"DELETE"}`} {
		if _, err := p.Poll(mutationContext("gadget_operation_status"), target(), ref); err == nil {
			t.Fatal("untrusted polling reference accepted")
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid poll contacted provider")
	}
	if _, err := p.Get(mutationContext("gadget_is_deployed"), target()); err == nil {
		t.Fatal("redirect accepted")
	}
	if requests.Load() != 1 {
		t.Fatal("unexpected repeated request")
	}
}

func TestExtensionDeleteAndFailedPollPreserveDetails(t *testing.T) {
	for _, poll := range []bool{false, true} {
		t.Run(fmt.Sprint(poll), func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("x-ms-request-id", "77777777-7777-4777-8777-777777777777")
				w.Header().Set("x-ms-correlation-request-id", "88888888-8888-4888-8888-888888888888")
				if poll {
					if r.Method != http.MethodGet {
						t.Error("poll wrote")
					}
					_, _ = w.Write([]byte(`{"properties":{"provisioningState":"Failed","error":{"code":"PolicyViolation","message":"never-echo-body"}}}`))
				} else {
					if r.Method != http.MethodDelete {
						t.Error("unexpected method")
					}
					w.WriteHeader(403)
					_, _ = w.Write([]byte(`{"error":{"code":"AuthorizationFailed","message":"never-echo-body"}}`))
				}
			}))
			defer api.Close()
			provider := NewExtensionProvider(testCredential{})
			provider.client = &http.Client{Transport: rewriteTransport{base: api.Client().Transport, endpoint: api.URL}}
			var details *core.ProviderErrorDetails
			expectedStatus := 403
			if poll {
				path, err := extensionPath(target())
				if err != nil {
					t.Fatal(err)
				}
				ref := marshalReference(pollReference{Resource: path, Verb: http.MethodPut}, nil)
				result, err := provider.Poll(mutationContext("gadget_operation_status"), target(), ref)
				if err != nil || result.Status != "failed" {
					t.Fatal(result, err)
				}
				details = result.ErrorDetails
				expectedStatus = 200
			} else {
				rt, err := core.NewRuntime(core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"gadget"}, Clusters: map[string]core.ClusterTarget{"dev": target()}})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rt.Close() }()
				in := core.MutationInput{RequestID: uuid.NewString()}
				result, err := core.RunMutation(mutationContext("gadget_undeploy"), rt, "gadget_undeploy", "dev", in, in, func(context.Context) (core.MutationPlan, error) { return core.MutationPlan{}, nil }, func(ctx context.Context, _ core.MutationPlan) (core.MutationResult, string, error) {
					return provider.Delete(ctx, target())
				})
				if err != nil || result.Data.Status != "failed" {
					t.Fatal(result, err)
				}
				details = result.Data.ErrorDetails
			}
			if details == nil || details.HTTPStatus != expectedStatus || details.RequestID == "" || details.CorrelationID == "" {
				t.Fatal(details)
			}
		})
	}
}

func TestExtensionPollCancelledIsTerminalFailure(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"properties":{"provisioningState":"Cancelled","error":{"code":"Cancelled"}}}`))
	}))
	defer api.Close()
	p := NewExtensionProvider(testCredential{})
	p.client = &http.Client{Transport: rewriteTransport{base: api.Client().Transport, endpoint: api.URL}}
	path, err := extensionPath(target())
	if err != nil {
		t.Fatal(err)
	}
	ref := marshalReference(pollReference{Resource: path, Verb: http.MethodPut}, nil)
	result, err := p.Poll(mutationContext("gadget_operation_status"), target(), ref)
	if err != nil || result.Status != "failed" || result.ErrorCode != "operation_failed" {
		t.Fatalf("cancelled state was not terminal: %+v %v", result, err)
	}
}

func TestCancelledRemovalReleasesCaptureGateThroughMCPStatus(t *testing.T) {
	rt := testRuntime(t)
	var deleting atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			deleting.Store(true)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		state := "Succeeded"
		if deleting.Load() {
			state = "Cancelled"
		}
		_, _ = fmt.Fprintf(w, `{"properties":{"extensionType":"microsoft.inspektorgadget","provisioningState":%q}}`, state)
	}))
	defer api.Close()
	provider := NewExtensionProvider(testCredential{})
	provider.client = &http.Client{Transport: rewriteTransport{base: api.Client().Transport, endpoint: api.URL}}
	svc := NewService(rt, &fakeCollector{}, provider)
	defer func() { _ = svc.Close() }()
	in := ExtensionInput{MutationInput: core.MutationInput{RequestID: uuid.NewString()}, TargetInput: TargetInput{Cluster: "dev"}}
	removed, err := svc.extensionMutation(mutationContext("gadget_undeploy"), "gadget_undeploy", in)
	if err != nil || removed.Data.Status != "running" || svc.draining["dev"] == "" {
		t.Fatalf("removal failed to hold gate: %+v %v", removed, err)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	if err := Register(server, svc); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fixture-client", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	status, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "inspektor_gadget_observability", Arguments: map[string]any{"action": "operation_status", "cluster": "dev", "operation_id": removed.Data.OperationID}})
	if err != nil || status.IsError {
		t.Fatalf("MCP poll failed: %+v %v", status, err)
	}
	raw, _ := json.Marshal(status.StructuredContent)
	if !strings.Contains(string(raw), `"status":"failed"`) {
		t.Fatalf("cancelled removal did not reach terminal state: %s", raw)
	}
	started, err := svc.captureMutation(mutationContext("gadget_start"), "gadget_start", newCapture())
	if err != nil || started.Data.Mutation.Status != "succeeded" {
		t.Fatalf("cancelled removal retained capture gate: %+v %v", started, err)
	}
}
