package azureops

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
)

const fleetID = "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/f"

func armTestProvider(t *testing.T, handler http.HandlerFunc) *ARMProvider {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	p := NewARMProvider(map[string]core.ClusterTarget{"c": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", SubscriptionID: "s", Name: "c"}}, map[string]core.FleetTarget{"f": {ResourceID: fleetID, SubscriptionID: "s", Name: "f"}}, nil, testCredential{})
	p.httpClient = &http.Client{Transport: roundTripper{base: server.Client().Transport, prefix: server.URL}}
	return p
}
func TestARMCollectionContinuationAndCachedPages(t *testing.T) {
	calls := 0
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("api-version") != "2024-04-01" || r.URL.Path != fleetID+"/members" {
			t.Error(r.URL)
		}
		if r.URL.Query().Get("$skiptoken") == "next" {
			_, _ = fmt.Fprint(w, `{"value":[{"name":"b","properties":{"group":"canary","clusterResourceId":"cluster-b"}}]}`)
		} else {
			_, _ = fmt.Fprintf(w, `{"value":[{"name":"a","properties":{"group":"stable"}}],"nextLink":"https://management.azure.com%s/members?api-version=2024-04-01&$skiptoken=next"}`, fleetID)
		}
	})
	rt, _ := core.NewRuntime(core.Settings{})
	ctx := core.WithBudget(context.Background(), "aks_fleet_members_list")
	args := FleetPageInput{Fleet: "f", Pagination: Pagination{PageSize: 1}}
	fetch := func() (Page[FleetMemberSummary], error) {
		return p.ListFleetMembers(ctx, FleetInput{Fleet: "f"}, Pagination{})
	}
	first, e := cachedPage(ctx, rt, args.Pagination, args, fetch)
	if e != nil || len(first.Data.Items) != 1 || first.Data.NextCursor == "" || calls != 2 {
		t.Fatal(first, e, calls)
	}
	args.Cursor = first.Data.NextCursor
	second, e := cachedPage(ctx, rt, args.Pagination, args, fetch)
	if e != nil || len(second.Data.Items) != 1 || second.Data.Items[0].Name != "b" || second.Data.Items[0].Group != "canary" || calls != 2 {
		t.Fatal(second, e, calls)
	}
}

func TestCachedTargetPagesUseAliasOrder(t *testing.T) {
	rt, _ := core.NewRuntime(core.Settings{})
	ctx := core.WithBudget(context.Background(), "aks_targets_list")
	page, err := cachedPage(ctx, rt, Pagination{PageSize: 10}, SubscriptionInput{}, func() (Page[TargetSummary], error) {
		return Page[TargetSummary]{Items: []TargetSummary{{Alias: "z"}, {Alias: "a"}}}, nil
	})
	if err != nil || len(page.Data.Items) != 2 || page.Data.Items[0].Alias != "a" || page.Data.Items[1].Alias != "z" {
		t.Fatalf("unexpected alias ordering: %#v %v", page, err)
	}
}
func TestARMRejectsContinuationOutsideResourcePath(t *testing.T) {
	calls := 0
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = fmt.Fprint(w, `{"value":[],"nextLink":"https://management.azure.com/subscriptions/other/resourceGroups/g/providers/Microsoft.ContainerService/fleets/other/members?api-version=2024-04-01"}`)
	})
	_, e := p.ListFleetMembers(core.WithBudget(context.Background(), "members"), FleetInput{Fleet: "f"}, Pagination{})
	if e == nil || calls != 1 {
		t.Fatal(e, calls)
	}
}
func TestFleetWireStatusAndStrategyProjection(t *testing.T) {
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "updateRuns") {
			_, _ = fmt.Fprint(w, `{"name":"run","properties":{"updateStrategyId":"strategy-id","status":{"status":{"state":"Running","startTime":"2026-01-01T00:00:00Z","completedTime":"2026-01-01T01:00:00Z"}}}}`)
		} else {
			_, _ = fmt.Fprint(w, `{"name":"strategy","properties":{"provisioningState":"Succeeded","strategy":{"stages":[{"name":"canary"},{"name":"stable"}]}}}`)
		}
	})
	run, e := p.GetUpdateRun(core.WithBudget(context.Background(), "run"), FleetUpdateRunInput{Fleet: "f", UpdateRun: "run"})
	if e != nil || run.State != "Running" || run.UpdateStrategy != "strategy-id" || run.StartedAt == "" || run.CompletedAt == "" {
		t.Fatal(run, e)
	}
	strategy, e := p.GetUpdateStrategy(core.WithBudget(context.Background(), "strategy"), FleetUpdateStrategyInput{Fleet: "f", UpdateStrategy: "strategy"})
	if e != nil || strategy.Stages != 2 {
		t.Fatal(strategy, e)
	}
}
func TestPlacementScopeLabelsAndSafeProjection(t *testing.T) {
	object := func(name, label string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "placement.kubernetes-fleet.io/v1beta1", "kind": "ClusterResourcePlacement",
			"metadata": map[string]any{"name": name, "labels": map[string]any{"app": label}, "annotations": map[string]any{"credential": "never-output"}},
			"status":   map[string]any{"placementStatuses": []any{map[string]any{"clusterName": "member", "conditions": []any{map[string]any{"type": "Applied", "status": "False"}}}}},
		}}
	}

	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{placementGVR: "ClusterResourcePlacementList"}, object("a", "chosen"), object("b", "other"))
	p := NewARMProvider(nil, map[string]core.FleetTarget{"f": {ResourceID: fleetID, KubeContext: "hub"}}, nil, nil)
	calls := 0
	p.hub = func(core.FleetTarget) (dynamic.Interface, error) { calls++; return client, nil }
	in := PlacementPageInput{Fleet: "f", Labels: []core.LabelMatch{{Key: "app", Value: "chosen"}}}
	if _, e := p.ListPlacements(context.Background(), in, Pagination{}); e == nil || calls != 0 {
		t.Fatal("cluster scope was not enforced")
	}
	target := p.fleets["f"]
	target.AllowClusterScoped = true
	p.fleets["f"] = target
	out, e := p.ListPlacements(context.Background(), in, Pagination{})
	if e != nil || len(out.Items) != 1 || out.Items[0].Name != "a" || out.Items[0].SelectedClusters != 1 || out.Items[0].FailedClusters != 1 {
		t.Fatal(out, e)
	}
}
func TestARMErrorsPreserveBudgetAndAuthorization(t *testing.T) {
	p := armTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "secret provider body")
	})
	ctx := core.WithBudget(context.Background(), "cluster")
	_, e := p.GetCluster(ctx, TargetInput{Cluster: "c"})
	if e == nil || !strings.Contains(e.Error(), "upstream_forbidden") || strings.Contains(e.Error(), "secret") {
		t.Fatal(e)
	}
	for i := 1; i < 20; i++ {
		if e = core.TakeRequest(ctx); e != nil {
			t.Fatal(e)
		}
	}
	_, e = p.GetCluster(ctx, TargetInput{Cluster: "c"})
	if e == nil || !strings.Contains(e.Error(), "budget_exceeded") {
		t.Fatal(e)
	}
}

func TestPlacementNotFoundAndMissingCapability(t *testing.T) {
	missingObject := apierrors.NewNotFound(placementGVR.GroupResource(), "missing")
	if e := placementError(missingObject); !strings.HasPrefix(e.Error(), "not_found:") {
		t.Fatal(e)
	}
	missingAPI := &apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonNotFound, Code: 404}}
	if e := placementError(missingAPI); !strings.HasPrefix(e.Error(), "capability_unavailable:") {
		t.Fatal(e)
	}
	object := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "p"}, "status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterResourcePlacementApplied", "status": "True"}, map[string]any{"type": "FooApplied", "status": "False"}}}}}
	if v := placementSummary(object); v.State != "True" {
		t.Fatal(v)
	}
}
