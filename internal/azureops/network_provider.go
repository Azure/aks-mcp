package azureops

import (
	"context"
	"sort"
	"strings"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
)

type networkWire struct {
	ID, Name, Location string
	Properties         struct {
		ProvisioningState    string
		AddressSpace         struct{ AddressPrefixes []string }
		AddressPrefix        string
		AddressPrefixes      []string
		Subnets              []struct{ ID string }
		NetworkSecurityGroup struct{ ID string }
		RouteTable           struct{ ID string }
	}
}

func networkView(x networkWire, kind NetworkResourceType) NetworkSummary {
	addresses := x.Properties.AddressSpace.AddressPrefixes
	if kind == NetworkSubnet {
		addresses = x.Properties.AddressPrefixes
		if x.Properties.AddressPrefix != "" {
			addresses = append(addresses, x.Properties.AddressPrefix)
		}
	}
	return NetworkSummary{ResourceType: kind, Name: x.Name, ResourceID: x.ID, Location: x.Location, State: x.Properties.ProvisioningState, AddressSpace: addresses, SubnetCount: len(x.Properties.Subnets)}
}
func relatedID(raw, subscription, kind string) error {
	if strings.ContainsAny(raw, "?#%\\\r\n") || strings.Contains(raw, "/../") || strings.Contains(raw, "/./") {
		return core.Error("upstream_unavailable", "invalid related resource ID")
	}
	id, e := arm.ParseResourceID(raw)
	if e != nil || !strings.EqualFold(id.SubscriptionID, subscription) || !strings.EqualFold(id.ResourceType.String(), kind) {
		return core.Error("upstream_unavailable", "related resource is outside the bound resource type or subscription")
	}
	return nil
}
func (p *ARMProvider) GetNetwork(ctx context.Context, i NetworkInput, pg Pagination) (Page[NetworkSummary], error) {
	out := Page[NetworkSummary]{Items: []NetworkSummary{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	t, e := p.cluster(i.Cluster)
	if e != nil {
		return out, e
	}
	if i.ResourceType == "" {
		i.ResourceType = NetworkAll
	}
	var cluster struct {
		Properties struct {
			NodeResourceGroup string
			AgentPoolProfiles []struct{ VnetSubnetID string }
		}
	}
	if e = p.get(ctx, t.ResourceID, &cluster); e != nil {
		return out, e
	}
	selected := func(kind NetworkResourceType) bool { return i.ResourceType == NetworkAll || i.ResourceType == kind }
	seen := map[string]bool{}
	add := func(id string, kind NetworkResourceType) error {
		if seen[strings.ToLower(id)] {
			return nil
		}
		seen[strings.ToLower(id)] = true
		var v networkWire
		if e := p.get(ctx, id, &v); e != nil {
			return e
		}
		v.ID = id
		out.Items = append(out.Items, networkView(v, kind))
		return nil
	}
	subnets := map[string]bool{}
	for _, pool := range cluster.Properties.AgentPoolProfiles {
		if pool.VnetSubnetID != "" {
			subnets[pool.VnetSubnetID] = true
		}
	}
	ids := []string{}
	for id := range subnets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if e = relatedID(id, t.SubscriptionID, "Microsoft.Network/virtualNetworks/subnets"); e != nil {
			return out, e
		}
		if selected(NetworkVNet) {
			resourceID, parseErr := arm.ParseResourceID(strings.TrimRight(id, "/"))
			if parseErr != nil || resourceID.Parent == nil {
				return out, core.Error("upstream_unavailable", "invalid subnet resource ID")
			}
			vnet := resourceID.Parent.String()
			if e = add(vnet, NetworkVNet); e != nil {
				return out, e
			}
		}
		if selected(NetworkSubnet) || selected(NetworkNSG) || selected(NetworkRouteTable) {
			var subnet networkWire
			if e = p.get(ctx, id, &subnet); e != nil {
				return out, e
			}
			subnet.ID = id
			if selected(NetworkSubnet) {
				out.Items = append(out.Items, networkView(subnet, NetworkSubnet))
			}
			for _, related := range []struct {
				id   string
				kind NetworkResourceType
				rp   string
			}{{subnet.Properties.NetworkSecurityGroup.ID, NetworkNSG, "Microsoft.Network/networkSecurityGroups"}, {subnet.Properties.RouteTable.ID, NetworkRouteTable, "Microsoft.Network/routeTables"}} {
				if related.id == "" || !selected(related.kind) {
					continue
				}
				if e = relatedID(related.id, t.SubscriptionID, related.rp); e != nil {
					return out, e
				}
				if e = add(related.id, related.kind); e != nil {
					return out, e
				}
			}
		}
	}
	if selected(NetworkLoadBalancer) || selected(NetworkPrivateEndpoint) {
		nrg := cluster.Properties.NodeResourceGroup
		if nrg == "" {
			return out, core.Error("capability_unavailable", "node resource group is unavailable")
		}
		if strings.ContainsAny(nrg, "/\\?#%\r\n") || nrg == ".." || nrg == "." {
			return out, core.Error("upstream_unavailable", "invalid node resource group")
		}
		for _, typ := range []struct {
			kind NetworkResourceType
			rp   string
		}{{NetworkLoadBalancer, "loadBalancers"}, {NetworkPrivateEndpoint, "privateEndpoints"}} {
			if !selected(typ.kind) {
				continue
			}
			path := "/subscriptions/" + t.SubscriptionID + "/resourceGroups/" + nrg + "/providers/Microsoft.Network/" + typ.rp
			var list struct {
				Value    []networkWire
				NextLink string
			}
			if e = p.get(ctx, path, &list); e != nil {
				return out, e
			}
			out.Partial = out.Partial || list.NextLink != ""
			for _, v := range list.Value {
				if !strings.HasPrefix(strings.ToLower(v.ID), strings.ToLower(path+"/")) {
					return out, core.Error("upstream_unavailable", "network resource outside node resource group")
				}
				out.Items = append(out.Items, networkView(v, typ.kind))
			}
		}
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].ResourceID < out.Items[j].ResourceID })
	return out, nil
}
