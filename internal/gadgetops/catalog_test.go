package gadgetops

import (
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
)

func catalogRuntime(t *testing.T, level string, target core.ClusterTarget) *core.Runtime {
	t.Helper()
	target.ResourceID = "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c"
	rt, err := core.NewRuntime(core.Settings{AccessLevel: level, Toolsets: []string{"gadget"}, Clusters: map[string]core.ClusterTarget{"c": target}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func TestCaptureScopePolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		level  string
		target core.ClusterTarget
		input  CaptureInput
	}{
		{"opt-in", "admin", core.ClusterTarget{}, CaptureInput{GadgetName: "observe_dns"}},
		{"namespace", "admin", core.ClusterTarget{Gadget: &core.GadgetSettings{}}, CaptureInput{GadgetName: "observe_dns", Namespace: "secret"}},
		{"unknown-gadget", "admin", core.ClusterTarget{Gadget: &core.GadgetSettings{}}, CaptureInput{GadgetName: "arbitrary"}},
		{"node-opt-in", "admin", core.ClusterTarget{Gadget: &core.GadgetSettings{}}, CaptureInput{GadgetName: "profile_blockio", Node: "n"}},
		{"node-access", "readwrite", core.ClusterTarget{AllowClusterScoped: true, Gadget: &core.GadgetSettings{AllowNodeObservation: true}}, CaptureInput{GadgetName: "profile_blockio", Node: "n"}},
		{"target-access", "admin", core.ClusterTarget{AccessLevel: "readwrite", AllowClusterScoped: true, Gadget: &core.GadgetSettings{AllowNodeObservation: true}}, CaptureInput{GadgetName: "top_blockio", Node: "n"}},
		{"node-with-namespace", "admin", core.ClusterTarget{AllowClusterScoped: true, Gadget: &core.GadgetSettings{AllowNodeObservation: true}}, CaptureInput{GadgetName: "top_blockio", Node: "n", Namespace: "default"}},
		{"duration", "admin", core.ClusterTarget{Gadget: &core.GadgetSettings{}}, CaptureInput{GadgetName: "observe_dns", DurationSeconds: 31}},
		{"label-injection", "admin", core.ClusterTarget{Gadget: &core.GadgetSettings{}}, CaptureInput{GadgetName: "observe_dns", Labels: []core.LabelMatch{{Key: "app", Value: "x,secret=true"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := catalogRuntime(t, tc.level, tc.target)
			tc.input.Cluster = "c"
			if _, _, _, err := prepareSpec(rt, &tc.input, false); err == nil {
				t.Fatal("unsafe capture accepted")
			}
		})
	}
	rt := catalogRuntime(t, "admin", core.ClusterTarget{AllowClusterScoped: true, Gadget: &core.GadgetSettings{AllowNodeObservation: true}})
	for _, gadget := range gadgetCatalog() {
		input := CaptureInput{Cluster: "c", GadgetName: gadget.Name}
		if gadget.NodeScoped {
			input.Node = "n"
		}
		_, spec, limit, err := prepareSpec(rt, &input, true)
		if err != nil || spec.Duration != time.Minute || limit != 100 || spec.Image != "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/"+gadget.image+":v0.56.2" {
			t.Fatalf("%s: spec=%+v limit=%d err=%v", gadget.Name, spec, limit, err)
		}
	}
}
