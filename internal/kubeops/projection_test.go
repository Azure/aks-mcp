package kubeops

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestProjectExposesContainerIdentityAndFailureState(t *testing.T) {
	u := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "api", "uid": "u", "resourceVersion": "7", "ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "api-rs"}}},
		"spec":     map[string]any{"containers": []any{map[string]any{"name": "web", "image": "app:v2"}}, "initContainers": []any{map[string]any{"name": "init", "image": "init:v1"}}},
		"status":   map[string]any{"containerStatuses": []any{map[string]any{"name": "web", "ready": false, "restartCount": int64(17), "state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff", "message": "back-off"}}, "lastState": map[string]any{"terminated": map[string]any{"reason": "OOMKilled", "exitCode": int64(137)}}}}},
	}}
	got := project(u, "Pod")
	if len(got.Containers) != 1 || got.Containers[0].Name != "web" || got.Containers[0].Image != "app:v2" {
		t.Fatalf("container identity missing: %+v", got.Containers)
	}
	c := got.Containers[0]
	if c.RestartCount == nil || *c.RestartCount != 17 || c.WaitingReason != "CrashLoopBackOff" || c.LastTerminatedReason != "OOMKilled" || c.LastTerminatedExitCode == nil || *c.LastTerminatedExitCode != 137 {
		t.Fatalf("failure state missing: %+v", c)
	}
	if len(got.InitContainers) != 1 || got.InitContainers[0].Name != "init" || len(got.Owners) != 1 || got.Owners[0].Name != "api-rs" {
		t.Fatalf("init/owner summary missing: %+v", got)
	}
}

func TestProjectCronJobUsesJobTemplateContainers(t *testing.T) {
	u := unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "job"}, "spec": map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "worker", "image": "job:v1"}}}}}}}}}
	got := project(u, "CronJob")
	if len(got.Containers) != 1 || got.Containers[0].Name != "worker" {
		t.Fatalf("CronJob container projection missing: %+v", got)
	}
}

func TestProjectPodStatusAndBoundedMetadata(t *testing.T) {
	owners := make([]any, 0, 70)
	for i := 0; i < 70; i++ {
		owners = append(owners, map[string]any{"kind": "ReplicaSet", "name": "owner"})
	}
	u := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "pod", "ownerReferences": owners},
		"spec":     map[string]any{"containers": []any{map[string]any{"name": "web", "image": "app:v1"}}},
		"status":   map[string]any{"phase": "Running", "containerStatuses": []any{map[string]any{"name": "web", "ready": false, "restartCount": int64(2), "state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}}}},
	}}
	got := project(u, "Pod")
	if len(got.Containers) != 1 || got.Containers[0].RestartCount == nil || *got.Containers[0].RestartCount != 2 {
		t.Fatalf("pod status not projected: %+v", got)
	}
	if len(got.Owners) != 64 || !got.ProjectionPartial {
		t.Fatalf("owner bound/partial marker missing: owners=%d partial=%v", len(got.Owners), got.ProjectionPartial)
	}
}

func TestProjectReplicaZerosAndSelectorCompleteness(t *testing.T) {
	for _, kind := range []string{"Deployment", "StatefulSet", "ReplicaSet"} {
		u := unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"replicas": int64(0), "selector": map[string]any{"matchLabels": map[string]any{"app": "api"}, "matchExpressions": []any{map[string]any{"key": "tier", "operator": "Exists"}}}}}}
		got := project(u, kind)
		if got.Ready == nil || *got.Ready != 0 || got.Desired == nil || *got.Desired != 0 || !got.ProjectionPartial || got.Selector["app"] != "api" {
			t.Fatalf("%s: %+v", kind, got)
		}
		raw, _ := json.Marshal(got)
		if !strings.Contains(string(raw), `"ready":0`) || !strings.Contains(string(raw), `"desired":0`) {
			t.Fatal(string(raw))
		}
		unstructured.RemoveNestedField(u.Object, "spec", "selector", "matchExpressions")
		if project(u, kind).ProjectionPartial {
			t.Fatal("complete equality selector marked partial")
		}
	}
}

func TestProjectBoundsStringsContainersAndOmitsSensitiveFields(t *testing.T) {
	containers := make([]any, 70)
	for i := range containers {
		containers[i] = map[string]any{"name": "web", "image": strings.Repeat("a", 5000), "env": []any{map[string]any{"name": "PASSWORD", "value": "sensitive-value"}}}
	}
	u := unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"containers": containers}, "status": map[string]any{"containerStatuses": []any{map[string]any{"name": "web", "state": map[string]any{"waiting": map[string]any{"message": strings.Repeat("界", 2000)}}}}}}}
	got := project(u, "Pod")
	if !got.ProjectionPartial || len(got.Containers) != 64 || len(got.Containers[0].Image) != 4096 || !utf8.ValidString(got.Containers[0].WaitingMessage) {
		t.Fatal("unbounded projection", got)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "sensitive-value") {
		t.Fatal("environment value leaked")
	}
}
