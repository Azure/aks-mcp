package azureops

import "github.com/Azure/aks-mcp/internal/core"

type clusterMutation struct {
	core.MutationInput
	Cluster string `json:"cluster"`
}
type poolMutation struct {
	clusterMutation
	NodePool string `json:"node_pool"`
}
type fleetMutation struct {
	core.MutationInput
	Fleet string `json:"fleet"`
}
type fleetMemberMutation struct {
	fleetMutation
	Member string `json:"member"`
}
type fleetRunMutation struct {
	fleetMutation
	UpdateRun string `json:"update_run"`
}
type fleetStrategyMutation struct {
	fleetMutation
	UpdateStrategy string `json:"update_strategy"`
}
type fleetPlacementMutation struct {
	fleetMutation
	Placement string `json:"placement"`
}
type nodePoolScaleMutation struct {
	poolMutation
	Count int `json:"count"`
}
type autoscalerMutation struct {
	poolMutation
	Enabled  bool `json:"enabled"`
	MinCount *int `json:"min_count,omitempty"`
	MaxCount *int `json:"max_count,omitempty"`
}
type memberGroupMutation struct {
	fleetMemberMutation
	Group string `json:"group"`
}
type clusterCreateMutation struct {
	clusterMutation
	Profile string `json:"profile"`
}
type poolCreateMutation struct {
	poolMutation
	Profile string `json:"profile"`
}
type fleetCreateMutation struct {
	fleetMutation
	Profile string `json:"profile"`
}
type fleetChildCreateMutation struct {
	fleetMutation
	Name    string `json:"name"`
	Profile string `json:"profile"`
}
type clusterUpgradeMutation struct {
	clusterMutation
	Version string `json:"version"`
}
type poolUpgradeMutation struct {
	poolMutation
	Version string `json:"version"`
}
type memberAddMutation struct {
	fleetMemberMutation
	Cluster string `json:"cluster"`
	Group   string `json:"group,omitempty"`
}
type clusterOperationStatus struct {
	Cluster     string `json:"cluster"`
	OperationID string `json:"operation_id"`
}
type fleetOperationStatus struct {
	Fleet       string `json:"fleet"`
	OperationID string `json:"operation_id"`
}
