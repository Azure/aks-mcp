package diagnosticops

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

func metricTargetResources(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i MetricDiscoveryInput) ([]string, error) {
	if e := i.Validate(); e != nil {
		return nil, e
	}
	t, e := target(rt, i.Cluster)
	if e != nil {
		return nil, e
	}
	if i.MetricTarget == "" || i.MetricTarget == MetricTargetCluster {
		return []string{t.ResourceID}, nil
	}
	cluster, e := request(ctx, cred, "GET", resourceURL(t, "?api-version=2024-10-01"))
	if e != nil {
		return nil, e
	}
	nrg := str(obj(cluster["properties"])["nodeResourceGroup"])
	if nrg == "" || strings.ContainsAny(nrg, "/\\?#%\r\n") || nrg == "." || nrg == ".." {
		return nil, core.Error("upstream_unavailable", "node resource group is unavailable")
	}
	base := "/subscriptions/" + t.SubscriptionID + "/resourceGroups/" + nrg + "/providers/Microsoft.Compute/virtualMachineScaleSets"
	// VMSS List does not support a tagName/tagValue OData filter. Match the AKS
	// pool tag locally and only accept resource IDs inside this node resource group.
	values, partial, e := collection(ctx, cred, "https://management.azure.com"+base+"?api-version=2024-07-01")
	if e != nil {
		return nil, e
	}
	if partial {
		return nil, core.Error("capability_unavailable", "node-pool VMSS inventory is incomplete")
	}
	out := []string{}
	for _, candidate := range values {
		tags := obj(candidate["tags"])
		if !strings.EqualFold(str(tags["aks-managed-poolName"]), i.NodePool) {
			continue
		}
		id := str(candidate["id"])
		prefix := base + "/"
		if !strings.HasPrefix(strings.ToLower(id), strings.ToLower(prefix)) || !safeName.MatchString(id[len(prefix):]) {
			return nil, core.Error("upstream_unavailable", "invalid node-pool VMSS binding")
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, core.Error("not_found", "no VMSS is associated with the selected node pool")
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}
func metricNamespacesTyped(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i MetricDiscoveryInput) (NamespaceOutput, error) {
	out := NamespaceOutput{Items: []MetricNamespace{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if _, e := i.Size(); e != nil {
		return out, e
	}
	if i.Cursor == "" {
		resources, e := metricTargetResources(ctx, rt, cred, i)
		if e != nil {
			return out, e
		}
		seen := map[string]bool{}
		for _, resource := range resources {
			values, partial, e := collection(ctx, cred, "https://management.azure.com"+resource+"/providers/microsoft.insights/metricNamespaces?api-version=2017-12-01-preview")
			if e != nil {
				return out, e
			}
			out.Partial = out.Partial || partial
			for _, x := range values {
				name := str(obj(x["properties"])["metricNamespaceName"])
				if name == "" {
					name = str(x["name"])
				}
				if name != "" && !seen[name] {
					seen[name] = true
					out.Items = append(out.Items, MetricNamespace{Name: name, DisplayName: str(x["localizedValue"])})
				}
			}
		}
		sort.Slice(out.Items, func(a, b int) bool { return out.Items[a].Name < out.Items[b].Name })
	}
	p, e := core.Paginate(ctx, rt, i.Pagination, i, out.Items, out.Partial)
	out.Items = p.Items
	out.NextCursor = p.NextCursor
	out.Partial = p.Partial
	return out, e
}
func metricDefinitionsTyped(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i MetricDiscoveryInput) (DefinitionOutput, error) {
	out := DefinitionOutput{Items: []MetricDefinition{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if i.MetricNamespace == "" {
		return out, core.Invalid("metric_namespace is required")
	}
	if _, e := i.Size(); e != nil {
		return out, e
	}
	if i.Cursor == "" {
		resources, e := metricTargetResources(ctx, rt, cred, i)
		if e != nil {
			return out, e
		}
		seen := map[string]bool{}
		for _, resource := range resources {
			values, partial, e := collection(ctx, cred, "https://management.azure.com"+resource+"/providers/microsoft.insights/metricDefinitions?api-version=2018-01-01&metricnamespace="+url.QueryEscape(i.MetricNamespace))
			if e != nil {
				return out, e
			}
			out.Partial = out.Partial || partial
			for _, x := range values {
				n := obj(x["name"])
				name := str(n["value"])
				if seen[name] {
					continue
				}
				seen[name] = true
				dims := []string{}
				for _, d := range arr(x["dimensions"]) {
					dims = append(dims, str(d["value"]))
				}
				out.Items = append(out.Items, MetricDefinition{Name: name, DisplayName: str(n["localizedValue"]), Unit: str(x["unit"]), Dimensions: dims})
			}
		}
		sort.Slice(out.Items, func(a, b int) bool { return out.Items[a].Name < out.Items[b].Name })
	}
	p, e := core.Paginate(ctx, rt, i.Pagination, i, out.Items, out.Partial)
	out.Items = p.Items
	out.NextCursor = p.NextCursor
	out.Partial = p.Partial
	return out, e
}
func metricsTyped(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i MetricsInput) (MetricOutput, error) {
	out := MetricOutput{Items: []MetricValue{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	start, end, e := i.Resolve()
	if e != nil {
		return out, e
	}
	resources, e := metricTargetResources(ctx, rt, cred, MetricDiscoveryInput{Cluster: i.Cluster, MetricTarget: i.MetricTarget, NodePool: i.NodePool})
	if e != nil {
		return out, e
	}
	agg := i.Aggregations
	if len(agg) == 0 {
		agg = []Aggregation{AggregationAverage}
	}
	interval := i.Interval
	if interval == "" {
		interval = "PT5M"
	}
	max := i.MaxSeries
	if max == 0 {
		max = 20
	}
	query := url.Values{"api-version": {"2018-01-01"}, "metricnamespace": {i.MetricNamespace}, "metricnames": {strings.Join(i.MetricNames, ",")}, "timespan": {startEndJSON(start, end)}, "interval": {string(interval)}, "aggregation": {joinAgg(agg)}, "top": {fmt.Sprint(max + 1)}}
	if len(i.Dimensions) > 0 {
		query.Set("$filter", dimFilter(i.Dimensions))
	}
	count := 0
	for _, resource := range resources {
		v, e := request(ctx, cred, "GET", "https://management.azure.com"+resource+"/providers/microsoft.insights/metrics?"+query.Encode())
		if e != nil {
			return out, e
		}
		if _, ok := v["value"].([]any); !ok {
			return out, core.Error("upstream_unavailable", "invalid metric response")
		}
		for _, metric := range arr(v["value"]) {
			if code := str(metric["errorCode"]); code != "" && code != "Success" {
				out.Partial = true
				continue
			}
			name := str(obj(metric["name"])["value"])
			for _, series := range arr(metric["timeseries"]) {
				if count >= max {
					out.Partial = true
					return out, nil
				}
				count++
				dims := map[string]string{}
				for _, d := range arr(series["metadatavalues"]) {
					dims[str(obj(d["name"])["value"])] = str(d["value"])
				}
				for _, point := range arr(series["data"]) {
					tm := stamp(point["timeStamp"])
					if tm.IsZero() {
						return out, core.Error("upstream_unavailable", "invalid metric timestamp")
					}
					if tm.Before(start) || tm.After(end) {
						continue
					}
					for _, a := range agg {
						if n, ok := point[strings.ToLower(string(a))].(float64); ok {
							out.Items = append(out.Items, MetricValue{ResourceID: resource, Time: tm, Metric: name, Aggregation: string(a), Value: n, Dimensions: dims})
						}
					}
				}
			}
		}
	}
	return out, nil
}
func joinAgg(a []Aggregation) string {
	p := make([]string, len(a))
	for i, x := range a {
		p[i] = string(x)
	}
	return strings.Join(p, ",")
}
func dimFilter(a []DimensionMatch) string {
	p := make([]string, len(a))
	for i, d := range a {
		vals := make([]string, len(d.Values))
		for j, v := range d.Values {
			vals[j] = fmt.Sprintf("%s eq '%s'", d.Name, strings.ReplaceAll(v, "'", "''"))
		}
		p[i] = "(" + strings.Join(vals, " or ") + ")"
	}
	return strings.Join(p, " and ")
}
