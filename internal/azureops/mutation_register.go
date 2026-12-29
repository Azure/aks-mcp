package azureops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// armAction is private, code-owned operation metadata. Nothing in it is decoded
// directly from tool arguments. A single action dispatches a single write.
type armAction struct {
	target, path, method, suffix, profile, profileKind, poolName, memberCluster string
	create, aks, nodePool                                                       bool
	body                                                                        map[string]any
	change                                                                      func(map[string]any) ([]core.Change, error)
}
type armPrepared struct {
	path, method, condition string
	body                    any
}
type management struct {
	rt *core.Runtime
	p  *ARMProvider
}

var fleetGroupPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)

func registerARM[I any](s *mcp.Server, m management, id string, selectAction func(I) (armAction, error)) error {
	return core.Register(s, m.rt, id, core.Operations[id].Toolset, "Scoped Azure operation.", func(ctx context.Context, in I) (core.Result[core.MutationResult], error) {
		action, e := selectAction(in)
		if e != nil {
			return core.Result[core.MutationResult]{}, e
		}
		// The common envelope is decoded from a typed input, not arbitrary fields.
		raw, e := json.Marshal(in)
		if e != nil {
			return core.Result[core.MutationResult]{}, e
		}
		var envelope core.MutationInput
		if e = json.Unmarshal(raw, &envelope); e != nil {
			return core.Result[core.MutationResult]{}, e
		}
		return m.run(ctx, id, envelope, in, action)
	})
}
func (m management) cluster(alias, pool, method string) (armAction, error) {
	t, e := m.rt.AzureTarget(alias)
	if e != nil {
		return armAction{}, e
	}
	path := t.ResourceID
	if pool != "" {
		if e = (NodePoolInput{Cluster: alias, NodePool: pool}).Validate(); e != nil {
			return armAction{}, e
		}
		path, e = child(path+"/agentPools", pool)
		if e != nil {
			return armAction{}, e
		}
	}
	return armAction{target: alias, path: path, method: method, aks: true, nodePool: pool != ""}, nil
}
func (m management) fleet(alias, collection, name, method string) (armAction, error) {
	t, e := m.rt.Fleet(alias)
	if e != nil {
		return armAction{}, e
	}
	path := t.ResourceID
	if collection != "" {
		path, e = child(path+"/"+collection, name)
		if e != nil {
			return armAction{}, e
		}
	}
	return armAction{target: alias, path: path, method: method}, nil
}

func RegisterMutations(s *mcp.Server, rt *core.Runtime, p *ARMProvider) error {
	if s == nil || rt == nil || p == nil {
		return core.Error("internal_error", "Azure dependencies are not configured")
	}
	m := management{rt, p}
	registrations := []func() error{
		func() error {
			return core.Register(s, rt, "aks_operation_status", "aks", "Read a persisted AKS operation.", func(ctx context.Context, in clusterOperationStatus) (core.Result[core.MutationResult], error) {
				if _, err := rt.AzureTarget(in.Cluster); err != nil {
					return core.Result[core.MutationResult]{}, err
				}
				return rt.OperationStatus(ctx, "aks", in.Cluster, in.OperationID, func(ctx context.Context, r core.OperationRecord) (core.MutationResult, error) {
					return p.PollARM(ctx, r.PollReference)
				})
			})
		},
		func() error {
			return core.Register(s, rt, "aks_fleet_operation_status", "fleet", "Read a persisted Fleet operation.", func(ctx context.Context, in fleetOperationStatus) (core.Result[core.MutationResult], error) {
				return rt.OperationStatus(ctx, "fleet", in.Fleet, in.OperationID, func(ctx context.Context, r core.OperationRecord) (core.MutationResult, error) {
					return p.PollARM(ctx, r.PollReference)
				})
			})
		},
		func() error {
			return registerARM(s, m, "aks_nodepool_scale", func(in nodePoolScaleMutation) (armAction, error) {
				a, e := m.cluster(in.Cluster, in.NodePool, http.MethodPut)
				if e != nil {
					return a, e
				}
				if in.Count < 0 || in.Count > 1000 {
					return a, core.Invalid("count must be 0..1000")
				}
				a.change = func(body map[string]any) ([]core.Change, error) {
					props := properties(body)
					if props["enableAutoScaling"] == true {
						return nil, core.Invalid("disable autoscaling before setting a fixed count")
					}
					if strings.EqualFold(stringValue(props["mode"]), "System") && in.Count == 0 {
						return nil, core.Invalid("system pools require at least one node")
					}
					return setChange(props, "count", in.Count), nil
				}
				return a, nil
			})
		},
		func() error {
			return registerARM(s, m, "aks_autoscaler_set", func(in autoscalerMutation) (armAction, error) {
				a, e := m.cluster(in.Cluster, in.NodePool, http.MethodPut)
				if e != nil {
					return a, e
				}
				if in.Enabled {
					if in.MinCount == nil || in.MaxCount == nil || *in.MinCount < 0 || *in.MaxCount < 1 || *in.MinCount > *in.MaxCount || *in.MaxCount > 1000 {
						return a, core.Invalid("enabled autoscaling requires bounds 0 <= min_count <= max_count <= 1000, max_count >= 1")
					}
				} else if in.MinCount != nil || in.MaxCount != nil {
					return a, core.Invalid("disabled autoscaling does not accept bounds")
				}
				a.change = func(body map[string]any) ([]core.Change, error) {
					props := properties(body)
					changes := setChange(props, "enableAutoScaling", in.Enabled)
					if in.Enabled {
						if strings.EqualFold(stringValue(props["mode"]), "System") && *in.MinCount == 0 {
							return nil, core.Invalid("system pools require min_count >= 1")
						}
						changes = append(changes, setChange(props, "minCount", *in.MinCount)...)
						changes = append(changes, setChange(props, "maxCount", *in.MaxCount)...)
					} else {
						delete(props, "minCount")
						delete(props, "maxCount")
					}
					return changes, nil
				}
				return a, nil
			})
		},
		func() error {
			return registerARM(s, m, "aks_cluster_create", func(in clusterCreateMutation) (armAction, error) {
				a, e := m.cluster(in.Cluster, "", http.MethodPut)
				a.create = true
				a.profile = in.Profile
				a.profileKind = "aks/cluster"
				return a, e
			})
		},
		func() error {
			return registerARM(s, m, "aks_nodepool_create", func(in poolCreateMutation) (armAction, error) {
				a, e := m.cluster(in.Cluster, in.NodePool, http.MethodPut)
				a.create = true
				a.profile = in.Profile
				a.profileKind = "aks/nodepool"
				a.poolName = in.NodePool
				return a, e
			})
		},
		func() error {
			return registerARM(s, m, "aks_cluster_delete", func(in clusterMutation) (armAction, error) { return m.cluster(in.Cluster, "", http.MethodDelete) })
		},
		func() error {
			return registerARM(s, m, "aks_nodepool_delete", func(in poolMutation) (armAction, error) { return m.cluster(in.Cluster, in.NodePool, http.MethodDelete) })
		},
		func() error {
			return registerARM(s, m, "aks_cluster_upgrade", func(in clusterUpgradeMutation) (armAction, error) {
				a, e := m.cluster(in.Cluster, "", http.MethodPut)
				if e != nil {
					return a, e
				}
				if !versionPattern.MatchString(in.Version) {
					return a, core.Invalid("version must be major.minor or major.minor.patch")
				}
				a.change = func(b map[string]any) ([]core.Change, error) {
					return setChange(properties(b), "kubernetesVersion", in.Version), nil
				}
				return a, nil
			})
		},
		func() error {
			return registerARM(s, m, "aks_nodepool_upgrade", func(in poolUpgradeMutation) (armAction, error) {
				a, e := m.cluster(in.Cluster, in.NodePool, http.MethodPut)
				if e != nil {
					return a, e
				}
				if !versionPattern.MatchString(in.Version) {
					return a, core.Invalid("version must be major.minor or major.minor.patch")
				}
				a.change = func(b map[string]any) ([]core.Change, error) {
					return setChange(properties(b), "orchestratorVersion", in.Version), nil
				}
				return a, nil
			})
		},
		func() error {
			return registerARM(s, m, "aks_fleet_member_group_set", func(in memberGroupMutation) (armAction, error) {
				a, e := m.fleet(in.Fleet, "members", in.Member, http.MethodPatch)
				if len(in.Group) > 50 || !fleetGroupPattern.MatchString(in.Group) {
					return a, core.Invalid("invalid group")
				}
				a.body = map[string]any{"properties": map[string]any{"group": in.Group}}
				return a, e
			})
		},
		func() error {
			return registerARM(s, m, "aks_fleet_create", func(in fleetCreateMutation) (armAction, error) {
				a, e := m.fleet(in.Fleet, "", "", http.MethodPut)
				a.create = true
				a.profile = in.Profile
				a.profileKind = "fleet/fleet"
				return a, e
			})
		},
		func() error {
			return registerARM(s, m, "aks_fleet_delete", func(in fleetMutation) (armAction, error) { return m.fleet(in.Fleet, "", "", http.MethodDelete) })
		},
		func() error {
			return registerARM(s, m, "aks_fleet_member_add", func(in memberAddMutation) (armAction, error) {
				a, e := m.fleet(in.Fleet, "members", in.Member, http.MethodPut)
				if e != nil {
					return a, e
				}
				t, e := rt.AzureTarget(in.Cluster)
				if e != nil {
					return a, e
				}
				// Joining a cluster is administrative for both resources, not just the Fleet.
				if t.AccessLevel != "" && t.AccessLevel != "admin" {
					return a, core.Error("scope_denied", "member cluster does not permit administration")
				}
				if in.Group != "" && (len(in.Group) > 50 || !fleetGroupPattern.MatchString(in.Group)) {
					return a, core.Invalid("invalid group")
				}
				a.create = true
				a.memberCluster = in.Cluster
				a.body = map[string]any{"properties": map[string]any{"clusterResourceId": t.ResourceID}}
				if in.Group != "" {
					properties(a.body)["group"] = in.Group
				}
				return a, nil
			})
		},
		func() error {
			return registerARM(s, m, "aks_fleet_member_delete", func(in fleetMemberMutation) (armAction, error) {
				return m.fleet(in.Fleet, "members", in.Member, http.MethodDelete)
			})
		},
		func() error {
			return registerARM(s, m, "aks_fleet_update_strategy_delete", func(in fleetStrategyMutation) (armAction, error) {
				return m.fleet(in.Fleet, "updateStrategies", in.UpdateStrategy, http.MethodDelete)
			})
		},
		func() error {
			return registerARM(s, m, "aks_fleet_update_run_delete", func(in fleetRunMutation) (armAction, error) {
				return m.fleet(in.Fleet, "updateRuns", in.UpdateRun, http.MethodDelete)
			})
		},
	}
	for _, registration := range registrations {
		if e := registration(); e != nil {
			return e
		}
	}
	for _, action := range []string{"start", "stop"} {
		if e := registerARM(s, m, "aks_cluster_"+action, func(in clusterMutation) (armAction, error) {
			a, e := m.cluster(in.Cluster, "", http.MethodPost)
			a.suffix = "/" + action
			return a, e
		}); e != nil {
			return e
		}
		if e := registerARM(s, m, "aks_fleet_update_run_"+action, func(in fleetRunMutation) (armAction, error) {
			a, e := m.fleet(in.Fleet, "updateRuns", in.UpdateRun, http.MethodPost)
			a.suffix = "/" + action
			return a, e
		}); e != nil {
			return e
		}
	}
	for _, entry := range []struct{ id, kind, collection string }{{"aks_fleet_update_strategy_create", "fleet/update_strategy", "updateStrategies"}, {"aks_fleet_update_run_create", "fleet/update_run", "updateRuns"}} {
		if e := registerARM(s, m, entry.id, func(in fleetChildCreateMutation) (armAction, error) {
			a, e := m.fleet(in.Fleet, entry.collection, in.Name, http.MethodPut)
			a.create = true
			a.profile = in.Profile
			a.profileKind = entry.kind
			return a, e
		}); e != nil {
			return e
		}
	}
	return m.registerPlacementMutations(s)
}

func (m management) run(ctx context.Context, id string, envelope core.MutationInput, parameters any, a armAction) (core.Result[core.MutationResult], error) {
	return core.RunMutation(ctx, m.rt, id, a.target, envelope, parameters, func(ctx context.Context) (core.MutationPlan, error) {
		body := a.body
		if a.profile != "" {
			profile, e := m.rt.Profile(a.profile, a.profileKind, a.target)
			if e != nil {
				return core.MutationPlan{}, e
			}
			if a.aks {
				body, e = projectAKSWriteMode(profile.Spec, a.nodePool, true)
				if e != nil {
					return core.MutationPlan{}, e
				}
			} else {
				body, e = fleetCreateBody(profile.Spec, a.profileKind)
				if e != nil {
					return core.MutationPlan{}, e
				}
			}
		}
		current, e := m.p.PreflightARM(ctx, a.path)
		if a.create {
			if e == nil {
				return core.MutationPlan{}, core.Error("already_exists", "resource already exists")
			}
			if !isNotFound(e) {
				return core.MutationPlan{}, e
			}
		} else if e != nil {
			return core.MutationPlan{}, e
		}
		condition, protection := "", "API did not supply an ETag; atomic concurrency protection unavailable"
		if a.create {
			condition = "*"
			protection = "If-None-Match: *"
		} else if a.aks && a.method == http.MethodPost {
			protection = "API does not support conditional start/stop; atomic concurrency protection unavailable"
		} else if current.ETag != "" {
			condition = current.ETag
			protection = "If-Match"
		}
		changes := []core.Change{}
		if a.change != nil {
			body, e = projectAKSWrite(current.Body, a.nodePool)
			if e != nil {
				return core.MutationPlan{}, e
			}
			changes, e = a.change(body)
			if e != nil {
				return core.MutationPlan{}, e
			}
		} else if a.create {
			changes = append(changes, core.Change{Field: "create", After: a.path})
			if a.profile != "" {
				changes = append(changes, core.Change{Field: "profile", After: a.profile})
			}
			var previewErr error
			if a.aks {
				changes, previewErr = appendPreviewChanges(changes, body, a.poolName)
			} else {
				changes, previewErr = appendFleetPreviewChanges(changes, body, a.memberCluster)
			}
			if previewErr != nil {
				return core.MutationPlan{}, previewErr
			}
		} else if a.method == http.MethodDelete {
			changes = append(changes, core.Change{Field: "delete", Before: a.path})
		} else if a.suffix != "" {
			changes = append(changes, core.Change{Field: "operation", After: strings.TrimPrefix(a.suffix, "/")})
		} else if body != nil {
			var before map[string]any
			if json.Unmarshal(current.Body, &before) != nil {
				return core.MutationPlan{}, core.Error("upstream_unavailable", "invalid resource representation")
			}
			for key, value := range properties(body) {
				beforeValue := ""
				if old, ok := properties(before)[key]; ok {
					beforeValue = fmt.Sprint(old)
				}
				changes = append(changes, core.Change{Field: key, Before: beforeValue, After: fmt.Sprint(value)})
			}
		}
		var payload any
		if body != nil {
			payload = body
		}
		return core.MutationPlan{Resource: a.path, Changes: changes, ConcurrencyProtection: protection, Private: armPrepared{a.path + a.suffix, a.method, condition, payload}}, nil
	}, func(ctx context.Context, plan core.MutationPlan) (core.MutationResult, string, error) {
		state := plan.Private.(armPrepared)
		response, e := m.p.ApplyARM(ctx, state.method, state.path, state.body, state.condition)
		if e != nil {
			return core.MutationResult{}, "", e
		}
		status := "succeeded"
		if response.Poll != "" {
			status = "running"
		} else if response.StatusCode == 202 {
			status = "unknown"
		} else if response.StatusCode == 200 || response.StatusCode == 201 {
			var body struct {
				Properties struct {
					ProvisioningState string `json:"provisioningState"`
				} `json:"properties"`
			}
			if len(response.Body) > 0 && json.Unmarshal(response.Body, &body) != nil {
				status = "unknown"
			} else {
				switch strings.ToLower(body.Properties.ProvisioningState) {
				case "succeeded":
					status = "succeeded"
				case "failed", "canceled", "cancelled":
					status = "failed"
				case "":
					if response.StatusCode == 201 {
						status = "unknown"
					}
				default:
					status = "unknown"
				}
			}
		}
		return core.MutationResult{Status: status, Resource: plan.Resource, Changes: plan.Changes, ConcurrencyProtection: plan.ConcurrencyProtection}, response.Poll, nil
	})
}

// appendPreviewChanges exposes only reviewed, non-secret creation fields. It
// intentionally omits identity, tags, networking and arbitrary profile data.
func appendPreviewChanges(changes []core.Change, body map[string]any, poolName string) ([]core.Change, error) {
	if body == nil {
		return changes, nil
	}
	add := func(field, value string) error {
		if value == "" {
			return nil
		}
		if len(value) > 4096 {
			return core.Error("budget_exceeded", "creation preview exceeds provider limit")
		}
		if len(changes) >= 32 {
			return core.Error("budget_exceeded", "creation preview exceeds operation summary limit")
		}
		changes = append(changes, core.Change{Field: field, After: value})
		return nil
	}
	if v, ok := body["location"].(string); ok {
		if err := add("location", v); err != nil {
			return nil, err
		}
	}
	props := properties(body)
	if v, ok := props["kubernetesVersion"].(string); ok && v != "" {
		if err := add("kubernetes_version", v); err != nil {
			return nil, err
		}
	}
	// Node-pool profiles are projected as the pool's properties object, not
	// as a cluster agentPoolProfiles array.
	if poolName != "" {
		if err := add("node_pool", poolName); err != nil {
			return nil, err
		}
		if vm, ok := props["vmSize"].(string); ok {
			if err := add("node_pool_vm_size", vm); err != nil {
				return nil, err
			}
		}
		if count, ok := props["count"]; ok {
			if err := add("node_pool_count", fmt.Sprint(count)); err != nil {
				return nil, err
			}
		}
	}
	if pools, ok := props["agentPoolProfiles"].([]any); ok {
		for _, raw := range pools {
			p, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			name, _ := p["name"].(string)
			vm, _ := p["vmSize"].(string)
			if poolName != "" && !strings.EqualFold(poolName, name) {
				continue
			}
			if err := add("node_pool", name); err != nil {
				return nil, err
			}
			if err := add("node_pool_vm_size", vm); err != nil {
				return nil, err
			}
			if count, ok := p["count"]; ok {
				if err := add("node_pool_count", fmt.Sprint(count)); err != nil {
					return nil, err
				}
			}
		}
	}
	return changes, nil
}

// appendFleetPreviewChanges reports a small, reviewed projection for Fleet
// creation. Strategy contents and update payloads can contain arbitrary
// operator data, so only stable shape/version fields are exposed.
func appendFleetPreviewChanges(changes []core.Change, body map[string]any, memberCluster string) ([]core.Change, error) {
	add := func(field, value string) error {
		if value == "" {
			return nil
		}
		if len(value) > 4096 || len(changes) >= 32 {
			return core.Error("budget_exceeded", "creation preview exceeds operation summary limit")
		}
		changes = append(changes, core.Change{Field: field, After: value})
		return nil
	}
	if location, ok := body["location"].(string); ok {
		if err := add("location", location); err != nil {
			return nil, err
		}
	}
	if err := add("member_cluster", memberCluster); err != nil {
		return nil, err
	}
	props := properties(body)
	if group, ok := props["group"].(string); ok {
		if err := add("member_group", group); err != nil {
			return nil, err
		}
	}
	if hub, ok := props["hubProfile"].(map[string]any); ok {
		if dns, ok := hub["dnsPrefix"].(string); ok {
			if err := add("hub_dns_prefix", dns); err != nil {
				return nil, err
			}
		}
	}
	if id, ok := props["updateStrategyId"].(string); ok {
		if err := add("update_strategy_id", id); err != nil {
			return nil, err
		}
	}
	if strategy, ok := props["strategy"].(map[string]any); ok {
		if stages, ok := strategy["stages"].([]any); ok {
			if err := add("strategy_stage_count", fmt.Sprint(len(stages))); err != nil {
				return nil, err
			}
		}
	}
	if update, ok := props["managedClusterUpdate"].(map[string]any); ok {
		if upgrade, ok := update["upgrade"].(map[string]any); ok {
			if typ, ok := upgrade["type"].(string); ok {
				if err := add("managed_cluster_update_type", typ); err != nil {
					return nil, err
				}
			}
			if version, ok := upgrade["kubernetesVersion"].(string); ok {
				if err := add("kubernetes_version", version); err != nil {
					return nil, err
				}
			}
		}
	}
	return changes, nil
}
func properties(body map[string]any) map[string]any {
	p, _ := body["properties"].(map[string]any)
	if p == nil {
		p = map[string]any{}
		body["properties"] = p
	}
	return p
}
func setChange(p map[string]any, field string, value any) []core.Change {
	before := ""
	if old, ok := p[field]; ok {
		before = fmt.Sprint(old)
	}
	p[field] = value
	return []core.Change{{Field: field, Before: before, After: fmt.Sprint(value)}}
}
func isNotFound(e error) bool {
	var safe *core.ToolError
	return errors.As(e, &safe) && safe.Code == "not_found"
}

func fleetCreateBody(raw []byte, kind string) (map[string]any, error) {
	name := ""
	switch kind {
	case "fleet/fleet":
		name = "Fleet"
	case "fleet/update_strategy":
		name = "FleetUpdateStrategy"
	case "fleet/update_run":
		name = "UpdateRun"
	default:
		return nil, core.Invalid("unsupported Fleet profile")
	}
	var input any
	if json.Unmarshal(raw, &input) != nil {
		return nil, core.Invalid("invalid Fleet profile JSON")
	}
	value, e := projectWriteValueMode(input, writeShapes[name], true)
	if e != nil {
		return nil, core.Invalid("Fleet profile does not match the fixed writable schema: %s", e)
	}
	body, ok := value.(map[string]any)
	if !ok {
		return nil, core.Invalid("Fleet profile must be an object")
	}
	props, ok := body["properties"].(map[string]any)
	if !ok {
		return nil, core.Invalid("Fleet profile requires properties")
	}
	if name == "Fleet" {
		if location, ok := body["location"].(string); !ok || location == "" {
			return nil, core.Invalid("Fleet profile requires location")
		}
	}
	if name == "UpdateRun" {
		_, hasID := props["updateStrategyId"]
		_, hasStrategy := props["strategy"]
		if hasID == hasStrategy {
			return nil, core.Invalid("profile must select exactly one of updateStrategyId or strategy")
		}
	}
	if strategy, ok := props["strategy"].(map[string]any); ok {
		stages, ok := strategy["stages"].([]any)
		if !ok || len(stages) == 0 {
			return nil, core.Invalid("strategy requires at least one stage")
		}
		stageNames, groupNames := map[string]bool{}, map[string]bool{}
		for _, item := range stages {
			stage := item.(map[string]any)
			stageName := stringValue(stage["name"])
			if !fleetGroupPattern.MatchString(stageName) || len(stageName) > 50 || stageNames[stageName] {
				return nil, core.Invalid("invalid or duplicate strategy stage")
			}
			stageNames[stageName] = true
			if groups, ok := stage["groups"].([]any); ok {
				if len(groups) == 0 {
					return nil, core.Invalid("stage groups cannot be empty")
				}
				for _, item := range groups {
					group := item.(map[string]any)
					name := stringValue(group["name"])
					if !fleetGroupPattern.MatchString(name) || len(name) > 50 || groupNames[name] {
						return nil, core.Invalid("invalid or duplicate strategy group")
					}
					groupNames[name] = true
				}
			}
		}
	}
	return body, nil
}
