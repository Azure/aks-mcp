package azureops

import (
	"context"
	"github.com/Azure/aks-mcp/internal/core"
)

// Provider is the only dependency required by the MCP adapter. Implementations
// use specific Azure SDK clients or fixed service requests; they must never
// expose a generic command or URL execution method.
type Provider interface {
	ListConfiguredTargets(context.Context, SubscriptionInput, Pagination) (Page[TargetSummary], error)
	GetCluster(context.Context, TargetInput) (ClusterSummary, error)
	ListNodePools(context.Context, TargetInput, Pagination) (Page[NodePoolSummary], error)
	GetNodePool(context.Context, NodePoolInput) (NodePoolSummary, error)
	GetNetwork(context.Context, NetworkInput, Pagination) (Page[NetworkSummary], error)
	GetNodePoolCompute(context.Context, ComputeInput, Pagination) (Page[ComputeSummary], error)

	ListFleets(context.Context, SubscriptionInput, Pagination) (Page[FleetSummary], error)
	GetFleet(context.Context, FleetInput) (FleetSummary, error)
	ListFleetMembers(context.Context, FleetInput, Pagination) (Page[FleetMemberSummary], error)
	GetFleetMember(context.Context, FleetMemberInput) (FleetMemberSummary, error)
	ListUpdateRuns(context.Context, FleetInput, Pagination) (Page[UpdateRunSummary], error)
	GetUpdateRun(context.Context, FleetUpdateRunInput) (UpdateRunSummary, error)
	ListUpdateStrategies(context.Context, FleetInput, Pagination) (Page[UpdateStrategySummary], error)
	GetUpdateStrategy(context.Context, FleetUpdateStrategyInput) (UpdateStrategySummary, error)
	ListPlacements(context.Context, PlacementPageInput, Pagination) (Page[PlacementSummary], error)
	GetPlacement(context.Context, PlacementInput) (PlacementSummary, error)
}

type TargetSummary struct {
	GadgetEnabled        bool                  `json:"gadget_enabled"`
	AllowNodeObservation bool                  `json:"allow_node_observation"`
	Profiles             []core.ProfileSummary `json:"profiles,omitempty"`
	Namespaces           []string              `json:"namespaces"`
	NamespacePatterns    []string              `json:"namespace_patterns,omitempty"`
	AllowAllNamespaces   bool                  `json:"allow_all_namespaces,omitempty"`
	DefaultNamespace     string                `json:"default_namespace"`
	AllowClusterScoped   bool                  `json:"allow_cluster_scoped"`
	Applications         []string              `json:"applications"`
	Alias                string                `json:"alias"`
	ResourceID           string                `json:"resource_id,omitempty"`
	SubscriptionID       string                `json:"subscription_id,omitempty"`
	Name                 string                `json:"name,omitempty"`
	HasAzure             bool                  `json:"has_azure"`
	HasKubernetes        bool                  `json:"has_kubernetes"`
	ConnectionMode       string                `json:"connection_mode"`
	KubeContext          string                `json:"kube_context,omitempty"`
	EffectiveAccessLevel string                `json:"effective_access_level"`
}
type ClusterSummary struct {
	ETag              string `json:"etag,omitempty"`
	Alias             string `json:"alias"`
	ResourceID        string `json:"resource_id"`
	Name              string `json:"name"`
	Location          string `json:"location,omitempty"`
	ProvisioningState string `json:"provisioning_state,omitempty"`
	KubernetesVersion string `json:"kubernetes_version,omitempty"`
	NodeResourceGroup string `json:"node_resource_group,omitempty"`
}
type NodePoolSummary struct {
	ETag                string            `json:"etag,omitempty"`
	Name                string            `json:"name"`
	Mode                string            `json:"mode,omitempty"`
	VMSize              string            `json:"vm_size,omitempty"`
	Count               int32             `json:"count,omitempty"`
	ProvisioningState   string            `json:"provisioning_state,omitempty"`
	OrchestratorVersion string            `json:"orchestrator_version,omitempty"`
	NodeLabels          map[string]string `json:"node_labels,omitempty"`
}
type NetworkSummary struct {
	ResourceType NetworkResourceType `json:"resource_type"`
	Name         string              `json:"name"`
	ResourceID   string              `json:"resource_id"`
	Location     string              `json:"location,omitempty"`
	State        string              `json:"state,omitempty"`
	AddressSpace []string            `json:"address_space,omitempty"`
	SubnetCount  int                 `json:"subnet_count,omitempty"`
}
type ComputeSummary struct {
	NodePool          string `json:"node_pool"`
	VMSSName          string `json:"vmss_name"`
	InstanceID        string `json:"instance_id,omitempty"`
	ProvisioningState string `json:"provisioning_state,omitempty"`
	PowerState        string `json:"power_state,omitempty"`
	VMSize            string `json:"vm_size,omitempty"`
}
type FleetSummary struct {
	Profiles             []core.ProfileSummary `json:"profiles,omitempty"`
	ConnectionMode       string                `json:"connection_mode,omitempty"`
	EffectiveAccessLevel string                `json:"effective_access_level,omitempty"`
	ETag                 string                `json:"etag,omitempty"`
	Alias                string                `json:"alias"`
	ResourceID           string                `json:"resource_id"`
	Name                 string                `json:"name"`
	Location             string                `json:"location,omitempty"`
	ProvisioningState    string                `json:"provisioning_state,omitempty"`
}
type FleetMemberSummary struct {
	ETag              string `json:"etag,omitempty"`
	Name              string `json:"name"`
	ClusterResourceID string `json:"cluster_resource_id,omitempty"`
	Group             string `json:"group,omitempty"`
	ProvisioningState string `json:"provisioning_state,omitempty"`
}
type UpdateRunSummary struct {
	ETag           string `json:"etag,omitempty"`
	Name           string `json:"name"`
	State          string `json:"state,omitempty"`
	UpdateStrategy string `json:"update_strategy,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	CompletedAt    string `json:"completed_at,omitempty"`
}
type UpdateStrategySummary struct {
	ETag              string `json:"etag,omitempty"`
	Name              string `json:"name"`
	Stages            int    `json:"stages,omitempty"`
	ProvisioningState string `json:"provisioning_state,omitempty"`
}
type PlacementSummary struct {
	UID              string      `json:"uid"`
	ResourceVersion  string      `json:"resource_version"`
	Name             string      `json:"name"`
	State            string      `json:"state,omitempty"`
	SelectedClusters int         `json:"selected_clusters,omitempty"`
	FailedClusters   int         `json:"failed_clusters,omitempty"`
	Conditions       []Condition `json:"conditions,omitempty"`
}
type Condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
	Message string `json:"message,omitempty"`
}

type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	Partial    bool   `json:"partial,omitempty"`
}
