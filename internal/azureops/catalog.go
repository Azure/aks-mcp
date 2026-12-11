// Package azureops contains the bounded Azure and Fleet operation contracts.
//
// This package deliberately contains no command executor and no generic REST
// client.  The contracts are kept separate from MCP registration so that the
// same validation is applied by tests and by every transport adapter.
package azureops

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Azure/aks-mcp/internal/core"
)

// ToolNames is the complete vNext Azure/Fleet read-only catalog.
var ToolNames = []string{
	"aks_targets_list", "aks_cluster_get", "aks_nodepools_list", "aks_nodepool_get",
	"aks_network_get", "aks_nodepool_compute_get",
	"aks_fleets_list", "aks_fleet_get", "aks_fleet_members_list", "aks_fleet_member_get",
	"aks_fleet_update_runs_list", "aks_fleet_update_run_get",
	"aks_fleet_update_strategies_list", "aks_fleet_update_strategy_get",
	"aks_fleet_placements_list", "aks_fleet_placement_get",
}

// NetworkResourceType identifies one of the fixed network projections.
type NetworkResourceType string

const (
	NetworkAll             NetworkResourceType = "all"
	NetworkVNet            NetworkResourceType = "vnet"
	NetworkSubnet          NetworkResourceType = "subnet"
	NetworkNSG             NetworkResourceType = "nsg"
	NetworkRouteTable      NetworkResourceType = "route_table"
	NetworkLoadBalancer    NetworkResourceType = "load_balancer"
	NetworkPrivateEndpoint NetworkResourceType = "private_endpoint"
)

func (t NetworkResourceType) Valid() bool {
	return slices.Contains([]NetworkResourceType{NetworkAll, NetworkVNet, NetworkSubnet, NetworkNSG, NetworkRouteTable, NetworkLoadBalancer, NetworkPrivateEndpoint}, t)
}

// TargetInput selects an operator-configured AKS target.
type TargetInput struct {
	Cluster string `json:"cluster"`
}
type TargetPageInput struct {
	Cluster string `json:"cluster"`
	Pagination
}

// NodePoolInput selects an operator-configured cluster and one node pool.
type NodePoolInput struct {
	Cluster  string `json:"cluster"`
	NodePool string `json:"node_pool"`
}

// NetworkInput selects one fixed network projection.
type NetworkInput struct {
	Cluster      string              `json:"cluster"`
	ResourceType NetworkResourceType `json:"resource_type,omitempty"`
	Pagination
}

// ComputeInput selects VMSS data associated with a node pool.
type ComputeInput struct {
	Cluster          string `json:"cluster"`
	NodePool         string `json:"node_pool"`
	IncludeInstances bool   `json:"include_instances,omitempty"`
	Pagination
}

// SubscriptionInput selects a configured Azure subscription.
type SubscriptionInput struct {
	Subscription string `json:"subscription,omitempty"`
	Pagination
}

// FleetInput selects a configured Fleet.
type FleetInput struct {
	Fleet string `json:"fleet"`
}
type FleetPageInput struct {
	Fleet string `json:"fleet"`
	Pagination
}

// FleetMemberInput selects a Fleet member.
type FleetMemberInput struct {
	Fleet  string `json:"fleet"`
	Member string `json:"member"`
}

// FleetUpdateRunInput selects a Fleet update run.
type FleetUpdateRunInput struct {
	Fleet     string `json:"fleet"`
	UpdateRun string `json:"update_run"`
}

// FleetUpdateStrategyInput selects a Fleet update strategy.
type FleetUpdateStrategyInput struct {
	Fleet          string `json:"fleet"`
	UpdateStrategy string `json:"update_strategy"`
}

// PlacementInput selects a fixed ClusterResourcePlacement.
type PlacementInput struct {
	Fleet     string `json:"fleet"`
	Placement string `json:"placement"`
}
type PlacementPageInput struct {
	Fleet  string            `json:"fleet"`
	Labels []core.LabelMatch `json:"labels,omitempty"`
	Pagination
}

// Pagination is intentionally a value type, so tool handlers cannot pass
// arbitrary provider continuation URLs through the public contract.
type Pagination struct {
	PageSize int    `json:"page_size,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
}

func (p Pagination) Validate() error {
	if p.PageSize < 0 || p.PageSize > 1000 {
		return core.Invalid("page_size must be 1..1000")
	}
	if p.Cursor != "" && len(p.Cursor) > 512 {
		return core.Invalid("cursor is too long")
	}
	return nil
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func validateName(field, value string) error {
	if !namePattern.MatchString(value) {
		return core.Invalid("%s is not a valid resource name", field)
	}
	return nil
}

func (in TargetInput) Validate() error {
	if in.Cluster == "" {
		return core.Invalid("cluster is required")
	}
	return validateName("cluster", in.Cluster)
}
func (in NodePoolInput) Validate() error {
	if err := (TargetInput{Cluster: in.Cluster}).Validate(); err != nil {
		return err
	}
	if in.NodePool == "" {
		return core.Invalid("node_pool is required")
	}
	return validateName("node_pool", in.NodePool)
}
func (in NetworkInput) Validate() error {
	if err := (TargetInput{Cluster: in.Cluster}).Validate(); err != nil {
		return err
	}
	if in.ResourceType == "" {
		in.ResourceType = NetworkAll
	}
	if !in.ResourceType.Valid() {
		return core.Invalid("unsupported resource_type %q", in.ResourceType)
	}
	return nil
}
func (in ComputeInput) Validate() error {
	return (NodePoolInput{Cluster: in.Cluster, NodePool: in.NodePool}).Validate()
}
func (in SubscriptionInput) Validate() error {
	if in.Subscription != "" {
		return validateName("subscription", in.Subscription)
	}
	return nil
}
func (in FleetInput) Validate() error {
	if in.Fleet == "" {
		return core.Invalid("fleet is required")
	}
	return validateName("fleet", in.Fleet)
}
func (in FleetMemberInput) Validate() error {
	if err := (FleetInput{Fleet: in.Fleet}).Validate(); err != nil {
		return err
	}
	if in.Member == "" {
		return core.Invalid("member is required")
	}
	return validateName("member", in.Member)
}
func (in FleetUpdateRunInput) Validate() error {
	if err := (FleetInput{Fleet: in.Fleet}).Validate(); err != nil {
		return err
	}
	if in.UpdateRun == "" {
		return core.Invalid("update_run is required")
	}
	return validateName("update_run", in.UpdateRun)
}
func (in FleetUpdateStrategyInput) Validate() error {
	if err := (FleetInput{Fleet: in.Fleet}).Validate(); err != nil {
		return err
	}
	if in.UpdateStrategy == "" {
		return core.Invalid("update_strategy is required")
	}
	return validateName("update_strategy", in.UpdateStrategy)
}
func (in PlacementInput) Validate() error {
	if err := (FleetInput{Fleet: in.Fleet}).Validate(); err != nil {
		return err
	}
	if in.Placement == "" {
		return core.Invalid("placement is required")
	}
	return validateName("placement", in.Placement)
}

// ValidateChildName prevents an Azure or Kubernetes child name from becoming
// a path segment in a provider request. It is intentionally stricter than the
// service's general name grammar.
func ValidateChildName(field, value string) error {
	if value == "" || strings.ContainsAny(value, "/\\?#%\r\n") || strings.Contains(value, "..") {
		return fmt.Errorf("%s contains an invalid path segment", field)
	}
	return validateName(field, value)
}

// IsKnownTool prevents accidental registration of generic or legacy tools.
func IsKnownTool(name string) bool { return slices.Contains(ToolNames, name) }
