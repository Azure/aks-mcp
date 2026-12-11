package core

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestGadgetConfigurationIsExplicitAndImmutable(t *testing.T) {
	config := Settings{Toolsets: []string{"gadget"}, Clusters: map[string]ClusterTarget{"c": {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c", Gadget: &GadgetSettings{}}}}
	rt, err := NewRuntime(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()
	target, err := rt.Target("c")
	if err != nil {
		t.Fatal(err)
	}
	if target.Gadget.RuntimeNamespace != "gadget" || target.Gadget.ImageVersion != "v0.50.1" {
		t.Fatalf("defaults %+v", target.Gadget)
	}
	target.Gadget.ImageVersion = "v9.0.0"
	again, _ := rt.Target("c")
	if again.Gadget.ImageVersion != "v0.50.1" {
		t.Fatal("target mutates runtime")
	}
	for _, g := range []GadgetSettings{{ImageVersion: "latest"}, {ImageVersion: "v0.50.1;cmd"}, {RuntimeNamespace: "../x"}, {AllowNodeObservation: true}} {
		target.Gadget = &g
		config.Clusters["c"] = target
		if _, err = NewRuntime(config); err == nil {
			t.Fatalf("accepted %+v", g)
		}
	}
}
func TestGadgetDispatchRequiresDurableOwnedOperation(t *testing.T) {
	for _, ctx := range []context.Context{context.Background(), WithBudget(context.Background(), "gadget_start"), allowMutationDispatch(WithBudget(context.Background(), "aks_cluster_create"))} {
		if err := DispatchGadget(ctx); err == nil {
			t.Fatal("ungated dispatch accepted")
		}
	}
	rt, err := NewRuntime(Settings{AccessLevel: "readwrite", Toolsets: []string{"gadget"}, StateDir: t.TempDir(), Clusters: map[string]ClusterTarget{"c": {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rt.Close() }()
	in := MutationInput{RequestID: uuid.NewString()}
	result, err := RunMutation(WithBudget(context.Background(), "gadget_start"), rt, "gadget_start", "c", in, in, func(context.Context) (MutationPlan, error) { return MutationPlan{}, nil }, func(ctx context.Context, _ MutationPlan) (MutationResult, string, error) {
		if err := DispatchGadget(ctx); err != nil {
			t.Fatal(err)
		}
		if err := DispatchGadget(ctx); err == nil {
			t.Fatal("second dispatch accepted")
		}
		return MutationResult{Status: "succeeded", SessionID: uuid.NewString()}, "", nil
	})
	if err != nil || result.Data.Status != "succeeded" {
		t.Fatalf("%+v %v", result, err)
	}
}
