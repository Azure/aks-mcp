package azureops

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// ARMProvider is a fixed-operation provider. It has no public request method;
// every call below owns its path and API version. The credential is supplied by
// trusted process configuration, never by tool input.
type ARMProvider struct {
	clusters      map[string]core.ClusterTarget
	fleets        map[string]core.FleetTarget
	subscriptions map[string]string
	credential    azcore.TokenCredential
	httpClient    *http.Client
	applications  map[string][]string
	// Hub resolves the explicitly configured Fleet hub context. It is never
	// derived from a tool argument or a mutable kubeconfig path.
	hub func(core.FleetTarget) (dynamic.Interface, error)
}

func NewARMProvider(c map[string]core.ClusterTarget, f map[string]core.FleetTarget, subs map[string]string, cred azcore.TokenCredential) *ARMProvider {
	c = maps.Clone(c)
	for a, t := range c {
		t.Namespaces = slices.Clone(t.Namespaces)
		t.NamespacePatterns = slices.Clone(t.NamespacePatterns)
		c[a] = t
	}
	return &ARMProvider{clusters: c, fleets: maps.Clone(f), subscriptions: maps.Clone(subs), credential: cred, httpClient: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// HubFromSettings creates a Fleet hub client only from trusted startup
// configuration. The returned resolver selects the configured context and
// never accepts a kubeconfig path or endpoint from tool input.
func HubFromSettings(settings core.Settings) func(core.FleetTarget) (dynamic.Interface, error) {
	clients := make(map[string]dynamic.Interface, len(settings.Fleets))
	errors := make(map[string]error, len(settings.Fleets))
	// Resolve every configured hub context once during provider construction.
	// Tool calls only select from this immutable map and never re-read files.
	for _, target := range settings.Fleets {
		if target.KubeContext == "" {
			continue
		}
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		if settings.Kubeconfig != "" {
			rules.ExplicitPath = settings.Kubeconfig
		}
		loading := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: target.KubeContext})
		cfg, e := loading.ClientConfig()
		if e != nil {
			errors[target.ResourceID+"\x00"+target.KubeContext] = core.Error("capability_unavailable", "Fleet hub kubeconfig cannot be loaded")
			continue
		}
		cfg.Timeout = time.Duration(settings.TimeoutSeconds) * time.Second
		cfg.Wrap(func(base http.RoundTripper) http.RoundTripper { return core.BudgetTransport{Base: base} })
		httpClient, e := rest.HTTPClientFor(cfg)
		if e == nil {
			httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		}
		var client dynamic.Interface
		if e == nil {
			client, e = dynamic.NewForConfigAndClient(cfg, httpClient)
		}
		if e != nil {
			errors[target.ResourceID+"\x00"+target.KubeContext] = core.Error("capability_unavailable", "Fleet hub client cannot be created")
			continue
		}
		clients[target.ResourceID+"\x00"+target.KubeContext] = client
	}
	return func(target core.FleetTarget) (dynamic.Interface, error) {
		if c := clients[target.ResourceID+"\x00"+target.KubeContext]; c != nil {
			return c, nil
		}
		if e := errors[target.ResourceID+"\x00"+target.KubeContext]; e != nil {
			return nil, e
		}
		return nil, core.Error("capability_unavailable", "Fleet hub kubeconfig binding is not configured")
	}
}
func (p *ARMProvider) client() *http.Client {
	if p.httpClient != nil {
		return p.httpClient
	}
	return http.DefaultClient
}
func (p *ARMProvider) cluster(alias string) (core.ClusterTarget, error) {
	t, ok := p.clusters[alias]
	if !ok {
		return t, core.Error("target_not_configured", "cluster target is not configured")
	}
	return t, t.RequireAzureBinding()
}
func (p *ARMProvider) fleet(alias string) (core.FleetTarget, error) {
	t, ok := p.fleets[alias]
	if !ok {
		return t, core.Error("target_not_configured", "fleet target is not configured")
	}
	return t, nil
}
func child(base, name string) (string, error) {
	if e := ValidateChildName("resource name", name); e != nil {
		return "", e
	}
	return strings.TrimSuffix(base, "/") + "/" + url.PathEscape(name), nil
}
func (p *ARMProvider) ListConfiguredTargets(_ context.Context, i SubscriptionInput, pg Pagination) (Page[TargetSummary], error) {
	if e := pg.Validate(); e != nil {
		return Page[TargetSummary]{}, e
	}
	subscription := ""
	if i.Subscription != "" {
		var ok bool
		subscription, ok = p.subscriptions[i.Subscription]
		if !ok {
			return Page[TargetSummary]{}, core.Error("target_not_configured", "unknown subscription alias; call aks_targets without subscription to list all configured targets")
		}
	}
	out := Page[TargetSummary]{Items: []TargetSummary{}}
	for a, t := range p.clusters {
		if i.Subscription != "" {
			if !strings.EqualFold(subscription, t.SubscriptionID) {
				continue
			}
		}
		out.Items = append(out.Items, TargetSummary{GadgetEnabled: t.Gadget != nil, AllowNodeObservation: t.Gadget != nil && t.Gadget.AllowNodeObservation, Alias: a, ResourceID: t.ResourceID, SubscriptionID: t.SubscriptionID, Name: t.Name, HasAzure: t.ResourceID != "", HasKubernetes: t.KubernetesMode() != "disabled", ConnectionMode: t.KubernetesMode(), KubeContext: t.KubeContext, Namespaces: slices.Clone(t.Namespaces), NamespacePatterns: slices.Clone(t.NamespacePatterns), AllowAllNamespaces: t.AllowAllNamespaces, DefaultNamespace: t.DefaultNamespace, AllowClusterScoped: t.AllowClusterScoped, Applications: slices.Clone(p.applications[a])})
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].Alias < out.Items[j].Alias })
	return out, nil
}
func (p *ARMProvider) GetCluster(ctx context.Context, i TargetInput) (ClusterSummary, error) {
	t, e := p.cluster(i.Cluster)
	if e != nil {
		return ClusterSummary{}, e
	}
	var v struct {
		ID, Location, ETag string
		Properties         struct{ ProvisioningState, KubernetesVersion, NodeResourceGroup *string }
	}
	if e = p.get(ctx, t.ResourceID, &v); e != nil {
		return ClusterSummary{}, e
	}
	o := ClusterSummary{Alias: i.Cluster, ResourceID: t.ResourceID, Name: t.Name, Location: v.Location, ETag: v.ETag}
	o.ProvisioningState = ptr(v.Properties.ProvisioningState)
	o.KubernetesVersion = ptr(v.Properties.KubernetesVersion)
	o.NodeResourceGroup = ptr(v.Properties.NodeResourceGroup)
	return o, nil
}
func (p *ARMProvider) ListNodePools(ctx context.Context, i TargetInput, pg Pagination) (Page[NodePoolSummary], error) {
	t, e := p.cluster(i.Cluster)
	if e != nil {
		return Page[NodePoolSummary]{}, e
	}
	var v struct {
		NextLink string `json:"nextLink"`
		Value    []struct {
			Name, ETag string
			Properties struct {
				ETag, Mode, VMSize, ProvisioningState, OrchestratorVersion *string
				Count                                                      *int32
				NodeLabels                                                 map[string]string
			}
		}
	}
	e = p.get(ctx, t.ResourceID+"/agentPools", &v)
	o := Page[NodePoolSummary]{}
	for _, x := range v.Value {
		o.Items = append(o.Items, NodePoolSummary{ETag: ptr(x.Properties.ETag), Name: x.Name, Mode: ptr(x.Properties.Mode), VMSize: ptr(x.Properties.VMSize), Count: val(x.Properties.Count), ProvisioningState: ptr(x.Properties.ProvisioningState), OrchestratorVersion: ptr(x.Properties.OrchestratorVersion), NodeLabels: x.Properties.NodeLabels})
	}
	o.Partial = v.NextLink != ""
	return o, e
}
func (p *ARMProvider) GetNodePool(ctx context.Context, i NodePoolInput) (NodePoolSummary, error) {
	t, e := p.cluster(i.Cluster)
	if e != nil {
		return NodePoolSummary{}, e
	}
	path, e := child(t.ResourceID+"/agentPools", i.NodePool)
	if e != nil {
		return NodePoolSummary{}, e
	}
	var x struct {
		Name, ETag string
		Properties struct {
			ETag, Mode, VMSize, ProvisioningState, OrchestratorVersion *string
			Count                                                      *int32
			NodeLabels                                                 map[string]string
		}
	}
	if e = p.get(ctx, path, &x); e != nil {
		return NodePoolSummary{}, e
	}
	return NodePoolSummary{ETag: ptr(x.Properties.ETag), Name: x.Name, Mode: ptr(x.Properties.Mode), VMSize: ptr(x.Properties.VMSize), Count: val(x.Properties.Count), ProvisioningState: ptr(x.Properties.ProvisioningState), OrchestratorVersion: ptr(x.Properties.OrchestratorVersion), NodeLabels: x.Properties.NodeLabels}, nil
}
func (p *ARMProvider) GetNodePoolCompute(ctx context.Context, i ComputeInput, pg Pagination) (Page[ComputeSummary], error) {
	out := Page[ComputeSummary]{Items: []ComputeSummary{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	t, e := p.cluster(i.Cluster)
	if e != nil {
		return out, e
	}
	var cluster struct {
		Properties struct{ NodeResourceGroup string }
	}
	if e = p.get(ctx, t.ResourceID, &cluster); e != nil {
		return out, e
	}
	nrg := cluster.Properties.NodeResourceGroup
	if nrg == "" {
		return out, core.Error("capability_unavailable", "AKS node resource group is unavailable")
	}
	if strings.ContainsAny(nrg, "/\\?#%\r\n") || nrg == ".." || nrg == "." {
		return out, core.Error("upstream_unavailable", "invalid node resource group")
	}
	path := "/subscriptions/" + t.SubscriptionID + "/resourceGroups/" + nrg + "/providers/Microsoft.Compute/virtualMachineScaleSets"
	var list struct {
		NextLink string
		Value    []struct {
			Name, ETag string
			Tags       map[string]string
			SKU        struct{ Name string }
			Properties struct{ ProvisioningState string }
		}
	}
	if e = p.get(ctx, path, &list); e != nil {
		return out, e
	}
	out.Partial = list.NextLink != ""
	for _, vm := range list.Value {
		if !strings.EqualFold(vm.Tags["aks-managed-poolName"], i.NodePool) {
			continue
		}
		vmPath, e := child(path, vm.Name)
		if e != nil {
			return out, core.Error("upstream_unavailable", "invalid VMSS name")
		}
		summary := ComputeSummary{NodePool: i.NodePool, VMSSName: vm.Name, ProvisioningState: vm.Properties.ProvisioningState, VMSize: vm.SKU.Name}
		out.Items = append(out.Items, summary)
		if i.IncludeInstances {
			var instances struct {
				NextLink string
				Value    []struct {
					InstanceID string
					Properties struct {
						ProvisioningState string
						InstanceView      struct {
							Statuses []struct{ Code, DisplayStatus string }
						}
					}
				}
			}
			if e = p.get(ctx, vmPath+"/virtualMachines?$expand=instanceView", &instances); e != nil {
				return out, e
			}
			out.Partial = out.Partial || instances.NextLink != ""
			for _, instance := range instances.Value {
				if len(out.Items) >= 1000 {
					out.Partial = true
					return out, nil
				}
				v := summary
				v.InstanceID = instance.InstanceID
				v.ProvisioningState = instance.Properties.ProvisioningState
				for _, status := range instance.Properties.InstanceView.Statuses {
					if strings.HasPrefix(status.Code, "PowerState/") {
						v.PowerState = status.DisplayStatus
					}
				}
				out.Items = append(out.Items, v)
			}
		}
	}
	if len(out.Items) == 0 {
		if out.Partial {
			return out, core.Error("capability_unavailable", "VMSS inventory is incomplete")
		}
		return out, core.Error("not_found", "node pool VMSS was not found")
	}
	return out, nil
}
func (p *ARMProvider) ListFleets(_ context.Context, i SubscriptionInput, pg Pagination) (Page[FleetSummary], error) {
	out := Page[FleetSummary]{Items: []FleetSummary{}}
	if i.Subscription != "" {
		if _, ok := p.subscriptions[i.Subscription]; !ok {
			return out, core.Error("target_not_configured", "unknown subscription alias; call aks_targets with kind=fleet and without subscription to list all configured Fleets")
		}
	}
	for alias, t := range p.fleets {
		if i.Subscription != "" && !strings.EqualFold(p.subscriptions[i.Subscription], t.SubscriptionID) {
			continue
		}
		mode := "disabled"
		if t.KubeContext != "" {
			mode = "kubeconfig"
		}
		out.Items = append(out.Items, FleetSummary{Alias: alias, ResourceID: t.ResourceID, Name: t.Name, ConnectionMode: mode})
	}
	sort.Slice(out.Items, func(i, j int) bool { return out.Items[i].Alias < out.Items[j].Alias })
	return out, nil
}
func (p *ARMProvider) GetFleet(ctx context.Context, i FleetInput) (FleetSummary, error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return FleetSummary{}, e
	}
	var v struct {
		Location, ETag string
		Properties     struct{ ProvisioningState *string }
	}
	if e = p.get(ctx, t.ResourceID, &v); e != nil {
		return FleetSummary{}, e
	}
	return FleetSummary{Alias: i.Fleet, ResourceID: t.ResourceID, Name: t.Name, ETag: v.ETag, Location: v.Location, ProvisioningState: ptr(v.Properties.ProvisioningState)}, nil
}
func (p *ARMProvider) ListFleetMembers(ctx context.Context, i FleetInput, pg Pagination) (Page[FleetMemberSummary], error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return Page[FleetMemberSummary]{}, e
	}
	var v struct {
		NextLink string `json:"nextLink"`
		Value    []struct {
			Name, ID, ETag string
			Properties     struct{ ProvisioningState, ClusterResourceID, Group *string }
		}
	}
	e = p.get(ctx, t.ResourceID+"/members", &v)
	o := Page[FleetMemberSummary]{}
	for _, x := range v.Value {
		o.Items = append(o.Items, FleetMemberSummary{ETag: x.ETag, Name: x.Name, ClusterResourceID: ptr(x.Properties.ClusterResourceID), Group: ptr(x.Properties.Group), ProvisioningState: ptr(x.Properties.ProvisioningState)})
	}
	o.Partial = v.NextLink != ""
	return o, e
}
func (p *ARMProvider) GetFleetMember(ctx context.Context, i FleetMemberInput) (FleetMemberSummary, error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return FleetMemberSummary{}, e
	}
	path, e := child(t.ResourceID+"/members", i.Member)
	if e != nil {
		return FleetMemberSummary{}, e
	}
	var x struct {
		Name, ETag string
		Properties struct{ ProvisioningState, ClusterResourceID, Group *string }
	}
	if e = p.get(ctx, path, &x); e != nil {
		return FleetMemberSummary{}, e
	}
	return FleetMemberSummary{ETag: x.ETag, Name: x.Name, ClusterResourceID: ptr(x.Properties.ClusterResourceID), Group: ptr(x.Properties.Group), ProvisioningState: ptr(x.Properties.ProvisioningState)}, nil
}

type updateRunWire struct {
	Name, ETag string
	Properties struct {
		UpdateStrategyID string `json:"updateStrategyId"`
		Status           struct {
			Status struct{ State, StartTime, CompletedTime string }
		}
	}
}

func updateRunView(v updateRunWire) UpdateRunSummary {
	return UpdateRunSummary{ETag: v.ETag, Name: v.Name, State: v.Properties.Status.Status.State, StartedAt: v.Properties.Status.Status.StartTime, CompletedAt: v.Properties.Status.Status.CompletedTime, UpdateStrategy: v.Properties.UpdateStrategyID}
}
func (p *ARMProvider) ListUpdateRuns(ctx context.Context, i FleetInput, pg Pagination) (Page[UpdateRunSummary], error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return Page[UpdateRunSummary]{}, e
	}
	var list struct {
		NextLink string
		Value    []updateRunWire
	}
	if e = p.get(ctx, t.ResourceID+"/updateRuns", &list); e != nil {
		return Page[UpdateRunSummary]{}, e
	}
	out := Page[UpdateRunSummary]{Items: []UpdateRunSummary{}, Partial: list.NextLink != ""}
	for _, v := range list.Value {
		out.Items = append(out.Items, updateRunView(v))
	}
	return out, nil
}
func (p *ARMProvider) GetUpdateRun(ctx context.Context, i FleetUpdateRunInput) (UpdateRunSummary, error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return UpdateRunSummary{}, e
	}
	path, e := child(t.ResourceID+"/updateRuns", i.UpdateRun)
	if e != nil {
		return UpdateRunSummary{}, e
	}
	var v updateRunWire
	if e = p.get(ctx, path, &v); e != nil {
		return UpdateRunSummary{}, e
	}
	return updateRunView(v), nil
}

type updateStrategyWire struct {
	Name, ETag string
	Properties struct {
		ProvisioningState string
		Strategy          struct{ Stages []struct{ Name string } }
	}
}

func updateStrategyView(v updateStrategyWire) UpdateStrategySummary {
	return UpdateStrategySummary{ETag: v.ETag, Name: v.Name, ProvisioningState: v.Properties.ProvisioningState, Stages: len(v.Properties.Strategy.Stages)}
}
func (p *ARMProvider) ListUpdateStrategies(ctx context.Context, i FleetInput, pg Pagination) (Page[UpdateStrategySummary], error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return Page[UpdateStrategySummary]{}, e
	}
	var list struct {
		NextLink string
		Value    []updateStrategyWire
	}
	if e = p.get(ctx, t.ResourceID+"/updateStrategies", &list); e != nil {
		return Page[UpdateStrategySummary]{}, e
	}
	out := Page[UpdateStrategySummary]{Items: []UpdateStrategySummary{}, Partial: list.NextLink != ""}
	for _, v := range list.Value {
		out.Items = append(out.Items, updateStrategyView(v))
	}
	return out, nil
}
func (p *ARMProvider) GetUpdateStrategy(ctx context.Context, i FleetUpdateStrategyInput) (UpdateStrategySummary, error) {
	t, e := p.fleet(i.Fleet)
	if e != nil {
		return UpdateStrategySummary{}, e
	}
	path, e := child(t.ResourceID+"/updateStrategies", i.UpdateStrategy)
	if e != nil {
		return UpdateStrategySummary{}, e
	}
	var v updateStrategyWire
	if e = p.get(ctx, path, &v); e != nil {
		return UpdateStrategySummary{}, e
	}
	return updateStrategyView(v), nil
}
func ptr[T any](p *T) T {
	if p == nil {
		var z T
		return z
	}
	return *p
}
func val(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}
