package azureops

import (
	"context"

	"github.com/Azure/aks-mcp/internal/core"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
)

var placementGVR = schema.GroupVersionResource{Group: "placement.kubernetes-fleet.io", Version: "v1beta1", Resource: "clusterresourceplacements"}

func (p *ARMProvider) placementClient(alias string) (dynamic.ResourceInterface, error) {
	t, e := p.fleet(alias)
	if e != nil {
		return nil, e
	}
	if !t.AllowClusterScoped {
		return nil, core.Error("scope_denied", "Fleet cluster-scoped operations are disabled")
	}
	if t.KubeContext == "" || p.hub == nil {
		return nil, core.Error("capability_unavailable", "Fleet hub context is not configured")
	}
	client, e := p.hub(t)
	if e != nil {
		return nil, e
	}
	return client.Resource(placementGVR), nil
}
func placementError(e error) error {
	if apierrors.IsNotFound(e) {
		if status, ok := e.(apierrors.APIStatus); ok {
			if details := status.Status().Details; details != nil && details.Name != "" {
				return core.Error("not_found", "Fleet placement was not found")
			}
		}
		return core.Error("capability_unavailable", "Fleet placement or CRD is unavailable")
	}
	if apierrors.IsForbidden(e) {
		return core.Error("upstream_forbidden", "Fleet hub authorization failed")
	}
	if apierrors.IsUnauthorized(e) {
		return core.Error("upstream_unauthorized", "Fleet hub authentication failed")
	}
	if apierrors.IsTooManyRequests(e) {
		return core.Error("rate_limited", "Fleet hub request was rate limited")
	}
	return core.SafeError(e)
}
func (p *ARMProvider) ListPlacements(ctx context.Context, i PlacementPageInput, pg Pagination) (Page[PlacementSummary], error) {
	out := Page[PlacementSummary]{Items: []PlacementSummary{}}
	selector := labels.Set{}
	if len(i.Labels) > 16 {
		return out, core.Invalid("too many labels")
	}
	for _, pair := range i.Labels {
		if len(validation.IsQualifiedName(pair.Key)) > 0 || len(validation.IsValidLabelValue(pair.Value)) > 0 {
			return out, core.Invalid("invalid label match")
		}
		if _, ok := selector[pair.Key]; ok {
			return out, core.Invalid("duplicate label key")
		}
		selector[pair.Key] = pair.Value
	}
	r, e := p.placementClient(i.Fleet)
	if e != nil {
		return out, e
	}
	next := ""
	for {
		page, e := r.List(ctx, metav1.ListOptions{Limit: int64(1000 - len(out.Items)), Continue: next, LabelSelector: selector.String()})
		if e != nil {
			return out, placementError(e)
		}
		for _, u := range page.Items {
			out.Items = append(out.Items, placementSummary(&u))
			if len(out.Items) == 1000 {
				break
			}
		}
		next = page.GetContinue()
		if next == "" {
			break
		}
		if len(out.Items) >= 1000 {
			out.Partial = true
			break
		}
	}
	return out, nil
}
func (p *ARMProvider) GetPlacement(ctx context.Context, i PlacementInput) (PlacementSummary, error) {
	if e := i.Validate(); e != nil {
		return PlacementSummary{}, e
	}
	r, e := p.placementClient(i.Fleet)
	if e != nil {
		return PlacementSummary{}, e
	}
	v, e := r.Get(ctx, i.Placement, metav1.GetOptions{})
	if e != nil {
		return PlacementSummary{}, placementError(e)
	}
	return placementSummary(v), nil
}

func placementSummary(x *unstructured.Unstructured) PlacementSummary {
	out := PlacementSummary{Name: x.GetName(), UID: string(x.GetUID()), ResourceVersion: x.GetResourceVersion()}
	conditions, _, _ := unstructured.NestedSlice(x.Object, "status", "conditions")
	for _, raw := range conditions {
		m, _ := raw.(map[string]any)
		c := Condition{Type: stringValue(m["type"]), Status: stringValue(m["status"]), Reason: stringValue(m["reason"]), Message: stringValue(m["message"])}
		out.Conditions = append(out.Conditions, c)
		if c.Type == "ClusterResourcePlacementApplied" {
			out.State = c.Status
		}
	}
	statuses, _, _ := unstructured.NestedSlice(x.Object, "status", "placementStatuses")
	for _, raw := range statuses {
		m, _ := raw.(map[string]any)
		if stringValue(m["clusterName"]) == "" {
			continue
		}
		out.SelectedClusters++
		conds, _ := m["conditions"].([]any)
		for _, c := range conds {
			m, _ := c.(map[string]any)
			if stringValue(m["type"]) == "Applied" && stringValue(m["status"]) == "False" {
				out.FailedClusters++
				break
			}
		}
	}
	return out
}
func stringValue(v any) string { s, _ := v.(string); return s }
