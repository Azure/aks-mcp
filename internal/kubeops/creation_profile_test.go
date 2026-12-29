package kubeops

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestCreationProfileDerivesIdentityAndPreservesIntegers(t *testing.T) {
	rt, err := core.NewRuntime(core.Settings{AccessLevel: "admin", Clusters: map[string]core.ClusterTarget{
		"c": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", Namespaces: []string{"test"}, DefaultNamespace: "test", AllowClusterScoped: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	s := &service{rt: rt}
	for _, spec := range []string{
		`{"spec":{"replicas":2}}`,
		`{"kind":"Pod","apiVersion":"ignored/v1","metadata":{"name":"ignored","namespace":"wrong"},"spec":{"replicas":2}}`,
	} {
		obj, _, ns, err := s.creationObject(resourceCreateInput{Cluster: "c", Name: "workload"}, core.Profile{Kind: "kubernetes/Deployment", Spec: json.RawMessage(spec)})
		if err != nil {
			t.Fatal(err)
		}
		if obj.GetKind() != "Deployment" || obj.GetAPIVersion() != "apps/v1" || obj.GetName() != "workload" || obj.GetNamespace() != "test" || ns != "test" {
			t.Fatalf("incorrect fixed identity: %v", obj)
		}
		replicas, exists, err := unstructured.NestedInt64(obj.Object, "spec", "replicas")
		if err != nil || !exists || replicas != 2 {
			t.Fatalf("replica integer not preserved: %v", obj)
		}
	}
	for _, spec := range []string{`null`, `[]`, `{"metadata":[]}`, `{"spec":{"replicas":1.5}}`} {
		if _, _, _, err := s.creationObject(resourceCreateInput{Cluster: "c", Name: "workload"}, core.Profile{Kind: "kubernetes/Deployment", Spec: json.RawMessage(spec)}); err == nil {
			t.Fatalf("accepted invalid profile %s", spec)
		}
	}
}

func TestCreationChangesExposeApprovedWorkloadSummary(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"replicas": int64(3), "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": "app:v2"}}}}}}}
	changes, err := creationChanges(obj, "Deployment", "approved")
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 5 || changes[1].Field != "profile" || changes[1].After != "approved" || changes[2].Field != "replicas" || changes[2].After != "3" || changes[3].After != "web" || changes[4].After != "app:v2" {
		t.Fatalf("unexpected safe creation summary: %+v", changes)
	}
}

func TestCreationChangesRejectOversizedSummary(t *testing.T) {
	containers := make([]any, 0, 20)
	for i := 0; i < 20; i++ {
		containers = append(containers, map[string]any{"name": fmt.Sprintf("c%d", i), "image": "app:v1"})
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": containers}}}}}
	if _, err := creationChanges(obj, "Deployment", "approved"); err == nil {
		t.Fatal("oversized preview was silently truncated")
	}
}
