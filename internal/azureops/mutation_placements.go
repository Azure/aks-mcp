package azureops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	kubejson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
)

type placementPlan struct {
	client dynamic.ResourceInterface
	object *unstructured.Unstructured
}

func (m management) registerPlacementMutations(s *mcp.Server) error {
	if e := core.Register(s, m.rt, "aks_fleet_placement_create", "fleet", "Create a placement from a configured profile.", func(ctx context.Context, in fleetChildCreateMutation) (core.Result[core.MutationResult], error) {
		return core.RunMutation(ctx, m.rt, "aks_fleet_placement_create", in.Fleet, in.MutationInput, in, func(ctx context.Context) (core.MutationPlan, error) {
			if len(validation.IsDNS1123Subdomain(in.Name)) != 0 {
				return core.MutationPlan{}, core.Invalid("invalid placement name")
			}
			profile, e := m.rt.Profile(in.Profile, "fleet/placement", in.Fleet)
			if e != nil {
				return core.MutationPlan{}, e
			}
			var object unstructured.Unstructured
			if kubejson.Unmarshal(profile.Spec, &object.Object) != nil || object.Object == nil {
				return core.MutationPlan{}, core.Invalid("invalid placement profile")
			}
			if _, ok := object.Object["spec"].(map[string]any); !ok {
				return core.MutationPlan{}, core.Invalid("placement profile requires spec")
			}
			if meta, ok := object.Object["metadata"]; ok {
				if _, ok := meta.(map[string]any); !ok {
					return core.MutationPlan{}, core.Invalid("invalid profile metadata")
				}
			}
			object.SetAPIVersion(placementGVR.GroupVersion().String())
			object.SetKind("ClusterResourcePlacement")
			object.SetName(in.Name)
			object.SetNamespace("")
			delete(object.Object, "status")
			for _, key := range []string{"generateName", "uid", "resourceVersion", "generation", "creationTimestamp", "deletionTimestamp", "deletionGracePeriodSeconds", "managedFields", "selfLink"} {
				unstructured.RemoveNestedField(object.Object, "metadata", key)
			}
			changes, e := placementPreview(&object, in.Profile, in.Name)
			if e != nil {
				return core.MutationPlan{}, e
			}
			client, e := m.p.placementClient(in.Fleet)
			if e != nil {
				return core.MutationPlan{}, e
			}
			if _, e = client.Get(ctx, in.Name, metav1.GetOptions{}); e == nil {
				return core.MutationPlan{}, core.Error("already_exists", "placement already exists")
			} else if !apierrors.IsNotFound(e) {
				return core.MutationPlan{}, placementError(e)
			}
			return core.MutationPlan{Resource: "ClusterResourcePlacement/" + in.Name, Changes: changes, ConcurrencyProtection: "atomic named create", Private: placementPlan{client, &object}}, nil
		}, func(ctx context.Context, plan core.MutationPlan) (core.MutationResult, string, error) {
			state := plan.Private.(placementPlan)
			if _, e := state.client.Create(ctx, state.object, metav1.CreateOptions{}); e != nil {
				return core.MutationResult{}, "", placementMutationError(e)
			}
			return core.MutationResult{Status: "succeeded"}, "", nil
		})
	}); e != nil {
		return e
	}
	return core.Register(s, m.rt, "aks_fleet_placement_delete", "fleet", "Delete a placement with identity preconditions.", func(ctx context.Context, in fleetPlacementMutation) (core.Result[core.MutationResult], error) {
		return core.RunMutation(ctx, m.rt, "aks_fleet_placement_delete", in.Fleet, in.MutationInput, in, func(ctx context.Context) (core.MutationPlan, error) {
			if len(validation.IsDNS1123Subdomain(in.Placement)) != 0 {
				return core.MutationPlan{}, core.Invalid("invalid placement name")
			}
			client, e := m.p.placementClient(in.Fleet)
			if e != nil {
				return core.MutationPlan{}, e
			}
			object, e := client.Get(ctx, in.Placement, metav1.GetOptions{})
			if e != nil {
				return core.MutationPlan{}, placementError(e)
			}
			if object.GetUID() == "" || object.GetResourceVersion() == "" {
				return core.MutationPlan{}, core.Error("upstream_unavailable", "placement concurrency metadata is missing")
			}
			return core.MutationPlan{Resource: "ClusterResourcePlacement/" + in.Placement, Changes: []core.Change{{Field: "delete", Before: in.Placement}}, ConcurrencyProtection: "uid,resourceVersion", Private: placementPlan{client, object}}, nil
		}, func(ctx context.Context, plan core.MutationPlan) (core.MutationResult, string, error) {
			state := plan.Private.(placementPlan)
			uid := types.UID(state.object.GetUID())
			rv := state.object.GetResourceVersion()
			if e := state.client.Delete(ctx, in.Placement, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv}}); e != nil {
				return core.MutationResult{}, "", placementMutationError(e)
			}
			return core.MutationResult{Status: "succeeded"}, "", nil
		})
	})
}

func placementMutationError(e error) error {
	var status apierrors.APIStatus
	safe := placementError(e)
	if errors.As(e, &status) && status.Status().Code >= 400 && status.Status().Code < 500 && status.Status().Code != 408 {
		return core.RejectedMutation(safe)
	}
	return safe
}

// placementPreview exposes selector identity and placement policy, never a manifest.
func placementPreview(object *unstructured.Unstructured, profile, name string) ([]core.Change, error) {
	changes := []core.Change{{Field: "create", After: name}, {Field: "profile", After: profile}}
	add := func(field, value string) error {
		if len(field) > 128 || len(value) > 4096 || len(changes) >= 32 {
			return core.Error("budget_exceeded", "placement preview exceeds operation summary limit")
		}
		changes = append(changes, core.Change{Field: field, After: value})
		return nil
	}
	selectors, _, err := unstructured.NestedSlice(object.Object, "spec", "resourceSelectors")
	if err != nil {
		return nil, core.Invalid("invalid placement resource selectors")
	}
	for i, raw := range selectors {
		selector, ok := raw.(map[string]any)
		if !ok {
			return nil, core.Invalid("invalid placement resource selector")
		}
		summary := map[string]string{}
		for _, key := range []string{"group", "version", "kind", "name"} {
			if value, ok := selector[key].(string); ok {
				summary[key] = value
			}
		}
		if _, exists := selector["labelSelector"]; exists {
			summary["filter"] = "profile-defined label selector"
		}
		data, e := json.Marshal(summary)
		if e != nil {
			return nil, e
		}
		if e = add(fmt.Sprintf("resource_selector_%d", i), string(data)); e != nil {
			return nil, e
		}
	}
	if value, ok, _ := unstructured.NestedString(object.Object, "spec", "policy", "placementType"); ok {
		if err = add("placement_type", value); err != nil {
			return nil, err
		}
	}
	if value, ok, _ := unstructured.NestedInt64(object.Object, "spec", "policy", "numberOfClusters"); ok {
		if err = add("number_of_clusters", fmt.Sprint(value)); err != nil {
			return nil, err
		}
	}
	if names, ok, _ := unstructured.NestedStringSlice(object.Object, "spec", "policy", "clusterNames"); ok {
		data, e := json.Marshal(names)
		if e != nil {
			return nil, e
		}
		if err = add("cluster_names", string(data)); err != nil {
			return nil, err
		}
	}
	return changes, nil
}
