package azureops

import (
	"context"
	"encoding/json"
	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"sort"
)

func cachedPage[T any](ctx context.Context, rt *core.Runtime, p Pagination, binding any, fetch func() (Page[T], error)) (core.Result[Page[T]], error) {
	cp := core.Pagination{PageSize: p.PageSize, Cursor: p.Cursor}
	if _, e := cp.Size(); e != nil {
		return core.Result[Page[T]]{}, e
	}
	v := Page[T]{}
	if p.Cursor == "" {
		var e error
		v, e = fetch()
		if e != nil {
			return core.Result[Page[T]]{}, e
		}
	}
	// Targets and Fleets are user-facing alias inventories and must retain their
	// documented alias order. Other resources use stable JSON ordering.
	sort.SliceStable(v.Items, func(i, j int) bool {
		switch a := any(v.Items[i]).(type) {
		case TargetSummary:
			b, ok := any(v.Items[j]).(TargetSummary)
			if ok {
				return a.Alias < b.Alias
			}
		case FleetSummary:
			b, ok := any(v.Items[j]).(FleetSummary)
			if ok {
				return a.Alias < b.Alias
			}
		}
		a, _ := json.Marshal(v.Items[i])
		b, _ := json.Marshal(v.Items[j])
		return string(a) < string(b)
	})
	page, e := core.Paginate(ctx, rt, cp, binding, v.Items, v.Partial)
	if e != nil {
		return core.Result[Page[T]]{}, e
	}
	result := core.Success(Page[T]{Items: page.Items, NextCursor: page.NextCursor, Partial: page.Partial})
	result.Partial = page.Partial
	if result.Partial {
		result.Warnings = append(result.Warnings, core.Warning{Code: "inventory_truncated", Message: "Inventory exceeds the collection or request budget"})
	}
	return result, nil
}

// Empty discovery is a successful inventory read, with guidance for the next
// step. A filtered result must not imply that no targets are configured.
func configuredTargetsPage[T any](ctx context.Context, rt *core.Runtime, in SubscriptionInput, kind string, fetch func() (Page[T], error)) (core.Result[Page[T]], error) {
	result, err := cachedPage(ctx, rt, in.Pagination, in, fetch)
	if err != nil || in.Cursor != "" || len(result.Data.Items) != 0 || result.Partial {
		return result, err
	}
	warning := core.Warning{Code: "no_targets_configured", Message: "No cluster targets are registered. An operator must configure targets with --config, or launch without --config using a current kubeconfig context with kubernetes/gadget enabled or --default-aks-resource-id (AZURE_AKS_RESOURCE_ID). Discovery does not scan Azure subscriptions or all kubeconfig contexts."}
	if kind == "fleet" {
		warning.Message = "No Fleet targets are registered. An operator must configure fleets with --config. Discovery does not scan Azure subscriptions."
	}
	if in.Subscription != "" {
		warning = core.Warning{Code: "no_matching_targets", Message: "No targets match the subscription filter. Call aks_targets with the same kind and without subscription to list all configured targets."}
	}
	result.Warnings = append(result.Warnings, warning)
	return result, nil
}

// Register installs all Azure/Fleet read-only tools using the official MCP SDK.
func Register(s *mcp.Server, rt *core.Runtime, credential azcore.TokenCredential) error {
	if rt == nil {
		return core.Error("internal_error", "runtime is not configured")
	}
	settings := rt.Settings()
	p := NewARMProvider(settings.Clusters, settings.Fleets, settings.Subscriptions, credential)
	if rt.Enabled("fleet") {
		p.hub = HubFromSettings(settings)
	}
	p.applications = map[string][]string{}
	for a, t := range settings.Applications {
		p.applications[t.Cluster] = append(p.applications[t.Cluster], a)
	}
	for a := range p.applications {
		sort.Strings(p.applications[a])
	}
	return RegisterWithProvider(s, rt, p)
}

// RegisterWithProvider is used by tests and by deployments that provide a
// separately constructed, fixed provider (for example one with a trusted
// Fleet hub client-go binding).
func RegisterWithProvider(s *mcp.Server, rt *core.Runtime, p Provider) error {
	if s == nil || rt == nil || p == nil {
		return core.Error("internal_error", "Azure operation dependencies are not configured")
	}
	if e := core.Register[SubscriptionInput, Page[TargetSummary]](s, rt, "aks_targets_list", "discovery", "List operator-configured cluster targets.", func(ctx context.Context, i SubscriptionInput) (core.Result[Page[TargetSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[TargetSummary]]{}, e
		}
		return configuredTargetsPage(ctx, rt, i, "cluster", func() (Page[TargetSummary], error) {
			page, e := p.ListConfiguredTargets(ctx, i, i.Pagination)
			for j := range page.Items {
				page.Items[j].EffectiveAccessLevel = rt.EffectiveAccessLevel(page.Items[j].Alias, false)
				page.Items[j].Profiles = rt.ProfileSummaries(page.Items[j].Alias, false)
				page.Items[j].GadgetEnabled = rt.Enabled("gadget") && page.Items[j].GadgetEnabled
				if !page.Items[j].GadgetEnabled {
					page.Items[j].AllowNodeObservation = false
				}
			}
			return page, e
		})
	}); e != nil {
		return e
	}
	if e := core.Register[TargetInput, ClusterSummary](s, rt, "aks_cluster_get", "aks", "Get a configured AKS cluster.", func(ctx context.Context, i TargetInput) (core.Result[ClusterSummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[ClusterSummary]{}, e
		}
		v, e := p.GetCluster(ctx, i)
		return core.Success(v), e
	}); e != nil {
		return e
	}
	if e := core.Register[TargetPageInput, Page[NodePoolSummary]](s, rt, "aks_nodepools_list", "aks", "List node pools for a configured AKS cluster.", func(ctx context.Context, i TargetPageInput) (core.Result[Page[NodePoolSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[NodePoolSummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[NodePoolSummary], error) {
			return p.ListNodePools(ctx, TargetInput{Cluster: i.Cluster}, i.Pagination)
		})
	}); e != nil {
		return e
	}
	if e := core.Register[NodePoolInput, NodePoolSummary](s, rt, "aks_nodepool_get", "aks", "Get one node pool.", func(ctx context.Context, i NodePoolInput) (core.Result[NodePoolSummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[NodePoolSummary]{}, e
		}
		v, e := p.GetNodePool(ctx, i)
		return core.Success(v), e
	}); e != nil {
		return e
	}
	if e := core.Register[NetworkInput, Page[NetworkSummary]](s, rt, "aks_network_get", "aks", "Get fixed Azure network projections.", func(ctx context.Context, i NetworkInput) (core.Result[Page[NetworkSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[NetworkSummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[NetworkSummary], error) { return p.GetNetwork(ctx, i, i.Pagination) })
	}); e != nil {
		return e
	}
	if e := core.Register[ComputeInput, Page[ComputeSummary]](s, rt, "aks_nodepool_compute_get", "aks", "Get VMSS data for a node pool.", func(ctx context.Context, i ComputeInput) (core.Result[Page[ComputeSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[ComputeSummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[ComputeSummary], error) { return p.GetNodePoolCompute(ctx, i, i.Pagination) })
	}); e != nil {
		return e
	}
	if e := core.Register[SubscriptionInput, Page[FleetSummary]](s, rt, "aks_fleets_list", "fleet", "List configured Azure Fleets.", func(ctx context.Context, i SubscriptionInput) (core.Result[Page[FleetSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[FleetSummary]]{}, e
		}
		return configuredTargetsPage(ctx, rt, i, "fleet", func() (Page[FleetSummary], error) {
			page, e := p.ListFleets(ctx, i, i.Pagination)
			for j := range page.Items {
				page.Items[j].EffectiveAccessLevel = rt.EffectiveAccessLevel(page.Items[j].Alias, true)
				page.Items[j].Profiles = rt.ProfileSummaries(page.Items[j].Alias, true)
			}
			return page, e
		})
	}); e != nil {
		return e
	}
	if e := core.Register[FleetInput, FleetSummary](s, rt, "aks_fleet_get", "fleet", "Get one configured Fleet.", func(ctx context.Context, i FleetInput) (core.Result[FleetSummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[FleetSummary]{}, e
		}
		v, e := p.GetFleet(ctx, i)
		return core.Success(v), e
	}); e != nil {
		return e
	}
	if e := core.Register[FleetPageInput, Page[FleetMemberSummary]](s, rt, "aks_fleet_members_list", "fleet", "List Fleet members.", func(ctx context.Context, i FleetPageInput) (core.Result[Page[FleetMemberSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[FleetMemberSummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[FleetMemberSummary], error) {
			return p.ListFleetMembers(ctx, FleetInput{Fleet: i.Fleet}, i.Pagination)
		})
	}); e != nil {
		return e
	}
	if e := core.Register[FleetMemberInput, FleetMemberSummary](s, rt, "aks_fleet_member_get", "fleet", "Get one Fleet member.", func(ctx context.Context, i FleetMemberInput) (core.Result[FleetMemberSummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[FleetMemberSummary]{}, e
		}
		v, e := p.GetFleetMember(ctx, i)
		return core.Success(v), e
	}); e != nil {
		return e
	}
	if e := core.Register[FleetPageInput, Page[UpdateRunSummary]](s, rt, "aks_fleet_update_runs_list", "fleet", "List Fleet update runs.", func(ctx context.Context, i FleetPageInput) (core.Result[Page[UpdateRunSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[UpdateRunSummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[UpdateRunSummary], error) {
			return p.ListUpdateRuns(ctx, FleetInput{Fleet: i.Fleet}, i.Pagination)
		})
	}); e != nil {
		return e
	}
	if e := core.Register[FleetUpdateRunInput, UpdateRunSummary](s, rt, "aks_fleet_update_run_get", "fleet", "Get one Fleet update run.", func(ctx context.Context, i FleetUpdateRunInput) (core.Result[UpdateRunSummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[UpdateRunSummary]{}, e
		}
		v, e := p.GetUpdateRun(ctx, i)
		return core.Success(v), e
	}); e != nil {
		return e
	}
	if e := core.Register[FleetPageInput, Page[UpdateStrategySummary]](s, rt, "aks_fleet_update_strategies_list", "fleet", "List Fleet update strategies.", func(ctx context.Context, i FleetPageInput) (core.Result[Page[UpdateStrategySummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[UpdateStrategySummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[UpdateStrategySummary], error) {
			return p.ListUpdateStrategies(ctx, FleetInput{Fleet: i.Fleet}, i.Pagination)
		})
	}); e != nil {
		return e
	}
	if e := core.Register[FleetUpdateStrategyInput, UpdateStrategySummary](s, rt, "aks_fleet_update_strategy_get", "fleet", "Get one Fleet update strategy.", func(ctx context.Context, i FleetUpdateStrategyInput) (core.Result[UpdateStrategySummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[UpdateStrategySummary]{}, e
		}
		v, e := p.GetUpdateStrategy(ctx, i)
		return core.Success(v), e
	}); e != nil {
		return e
	}
	if e := core.Register[PlacementPageInput, Page[PlacementSummary]](s, rt, "aks_fleet_placements_list", "fleet", "List fixed ClusterResourcePlacement status.", func(ctx context.Context, i PlacementPageInput) (core.Result[Page[PlacementSummary]], error) {
		if e := i.Validate(); e != nil {
			return core.Result[Page[PlacementSummary]]{}, e
		}
		return cachedPage(ctx, rt, i.Pagination, i, func() (Page[PlacementSummary], error) { return p.ListPlacements(ctx, i, i.Pagination) })
	}); e != nil {
		return e
	}
	if ap, ok := p.(*ARMProvider); ok {
		if e := RegisterMutations(s, rt, ap); e != nil {
			return e
		}
	}
	return core.Register[PlacementInput, PlacementSummary](s, rt, "aks_fleet_placement_get", "fleet", "Get one ClusterResourcePlacement.", func(ctx context.Context, i PlacementInput) (core.Result[PlacementSummary], error) {
		if e := i.Validate(); e != nil {
			return core.Result[PlacementSummary]{}, e
		}
		v, e := p.GetPlacement(ctx, i)
		return core.Success(v), e
	})
}
