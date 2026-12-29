# Debug a cluster through MCP

Example request: "Investigate why the checkout Deployment in namespace shop on
aks-shop-prod is unavailable and its pods keep restarting."

The MCP client launches the server over stdio. Put the executable and flags below
in the client's `command` and `args`, and supply `KUBECONFIG` through its environment.
The client initializes the connection and lists tools before the agent calls them.
All examples use readonly access; they do not restart workloads or change resources.

## Start with existing command-line flags

For a local kubeconfig, select the intended current context before starting MCP.
Assume it is named `aks-shop-prod-context` and the operator has confirmed its identity.
With `AZURE_AKS_RESOURCE_ID` unset, this command registers one target, `default`:

```sh
KUBECONFIG=/absolute/path/to/kubeconfig aks-mcp \
  --enabled-components kubernetes --access-level readonly \
  --allow-namespaces shop --timeout 600
```

The three tools are `aks_targets`, `k8s_inspect` and `k8s_logs`. Existing local
credentials and their Kubernetes RBAC are used; Azure management access is not
required. A local credential plugin may still require its own login.

Call `aks_targets({})`. A relevant excerpt from `data.items` is:

```json
{
  "alias": "default",
  "kube_context": "aks-shop-prod-context",
  "connection_mode": "kubeconfig",
  "has_azure": false,
  "has_kubernetes": true,
  "namespaces": ["shop"],
  "default_namespace": "shop",
  "effective_access_level": "readonly"
}
```

Use `cluster: "default"` in later calls. The context name identifies a local
configuration entry; it is not an independently verified Azure resource identity.
If the operator's mapping is unclear, establish which target is intended before
querying another cluster.

To include Azure diagnostics, enable `aks,kubernetes,monitor` and supply the intended
ARM ID. Replace the example subscription ID and resource names before starting:

```sh
KUBECONFIG=/absolute/path/to/kubeconfig aks-mcp \
  --enabled-components aks,kubernetes,monitor --access-level readonly \
  --allow-namespaces shop --timeout 600 \
  --default-aks-resource-id "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-shop/providers/Microsoft.ContainerService/managedClusters/aks-shop-prod"
```

Discovery now includes independent `default` and `aks` aliases:

| Alias | Kubernetes connection | Azure resource operations |
| --- | --- | --- |
| `default` | Existing local kubeconfig context | No ARM binding on this alias |
| `aks` | On-demand AKS user connection using the server's Azure identity | Specified ARM resource, using the server's Azure identity |

Use `default` for local Kubernetes and `aks` for Azure only after confirming that
they represent the same intended cluster. Alternatively use `aks` for both when the
Azure identity has AKS read/user-credential permissions, Kubernetes RBAC and network
access to the API server. Merely supplying an ARM ID does not grant these permissions.
The server never automatically merges the two targets or falls back between them.
Without a local current context, only `aks` is registered.

Existing flag names are retained, but component values use the current catalog:
`kubernetes` replaces `kubectl`, and `aks` supplies fixed AKS operations. Old values
such as `call_az` and `call_kubectl` are rejected. An empty selection enables all
components; use a subset when fewer tools are needed.

## Start with explicit configuration

This configuration exposes one alias, `shop-prod`, for both Azure and Kubernetes.
Replace the example ARM ID and save the file as `/absolute/path/to/aks-mcp.json`:

```json
{
  "enabled_components": ["aks", "kubernetes", "monitor"],
  "access_level": "readonly",
  "clusters": {
    "shop-prod": {
      "resource_id": "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-shop/providers/Microsoft.ContainerService/managedClusters/aks-shop-prod",
      "kubernetes_connection": "aks",
      "namespaces": ["shop"],
      "default_namespace": "shop",
      "allow_cluster_scoped": true
    }
  }
}
```

```sh
aks-mcp --config /absolute/path/to/aks-mcp.json
```

After `aks_targets({})`, select the entry whose `resource_id` identifies the intended
cluster and pass its `alias`, `shop-prod`, to subsequent tools. Its connection mode
is `aks` and both `has_azure` and `has_kubernetes` are true. These flags and
`effective_access_level` describe configuration, not live RBAC or resource readiness.
`allow_cluster_scoped` permits node inspection in addition to the `shop` namespace.

To keep local Kubernetes credentials under this same alias, set top-level
`kubeconfig` to the trusted file path, change `kubernetes_connection` to `kubeconfig`,
and add `kube_context: "aks-shop-prod-context"` to the target. Keep `resource_id` for
Azure operations. The operator is responsible for binding the matching ARM resource
and local context. For Kubernetes-only access, omit `resource_id` and enable only
`kubernetes`; see [the local configuration example](../examples/kubernetes.json).

Explicit JSON is authoritative. Ambient current contexts and ARM environment
variables do not create additional targets. Multiple targets can be declared before
startup so an agent can select among their discovered aliases in one session.

## Follow the evidence through tools

Start with `aks_targets({})`; omit the optional `subscription` filter initially.
Follow `data.next_cursor` using the same filters until the intended target is found
or all pages have been read. Use its exact `alias`, permitted namespaces and
advertised capabilities. The calls below use the configured alias `shop-prod`;
substitute the discovered `default` alias for the local-only launch.

Read the Deployment named by the user with `k8s_inspect`:

```json
{"action":"resource_get","cluster":"shop-prod","kind":"deployment","name":"checkout","namespace":"shop"}
```

Inspect replicas, conditions, images and the returned selector. If that selector
contains `app=checkout`, list the matching pods with `k8s_inspect`:

```json
{"action":"resources_list","cluster":"shop-prod","kind":"pod","namespaces":["shop"],"labels":[{"key":"app","value":"checkout"}]}
```

Use actual pod/container names, restart counts, waiting reasons and last-termination
details from the response. If the projected selector or resource data is partial,
report that limitation instead of treating the projection as a complete manifest.

| Evidence needed | Tool and arguments |
| --- | --- |
| Recent warning events | `k8s_inspect`: `action=events_list`, `cluster=shop-prod`, `namespace=shop`, `event_type=Warning` |
| Container logs | `k8s_logs`: `cluster=shop-prod`, `namespace=shop`, `pod=<returned name>`, `container=<returned name>`, `tail_lines=200` |
| Logs from a previous container instance, when one exists | Same log call with `previous=true` |
| Current pod CPU/memory, when the metrics API is available | `k8s_inspect`: `action=metrics_get`, `cluster=shop-prod`, `namespace=shop`, `resource=pod` |
| Node conditions when cluster-scoped reads are permitted | `k8s_inspect`: `action=resources_list`, `cluster=shop-prod`, `kind=node` |

Choose further calls from the evidence. For example, a last-termination reason of
`OOMKilled` warrants examining previous logs and available memory metrics; current
metrics alone do not establish the historical memory peak. Discovery provides
target aliases, while resource queries provide Deployment, pod and container names.

If Azure diagnostics are needed and advertised, use `aks_inspect` actions
`cluster_get` and `nodepools_list`, then `aks_monitor` action `health_events_list`.
Use `cluster=shop-prod` with the explicit configuration, or the independently
verified `aks` alias in the no-config combined launch. For control-plane logs, first
inspect `diagnostic_settings_list`, then call `control_plane_logs_get` with a
supported `category` and narrow time range. Availability depends on diagnostic
settings and query permissions. Skip Azure resource operations for local-only targets.

Active eBPF captures additionally require the `gadget` component, an opted-in target,
an available Gadget runtime and at least readwrite access. Installing the Azure
extension requires admin access. See [Gadget actions](inspektor-gadget-usage.md).

## Missing targets and migration boundaries

Known aliases can be reused without another discovery call. Unknown aliases return
`target_not_configured` with discovery guidance. If a subscription filter returns
no matches, remove it before concluding that targets are missing. When an unfiltered,
fully paginated result lacks the intended target, report the missing operator setup.

Discovery inventories startup targets, including predeclared creation targets; it
does not scan an Azure subscription or all kubeconfig contexts. `az login` alone
does not select a cluster. Without JSON, the only possible aliases are `default`
and `aks`. The local context is pinned at startup: switching current-context later
does not redirect that process. Adding aliases requires operator configuration and
restart; existing predeclared targets can be created and then used without restart.

Preserving startup flags does not preserve arbitrary command-based target selection.
Agents cannot pass a different ARM ID, cluster name, kubeconfig path or API endpoint
to an operation to expand the target list. The same workflow remains subject to
namespace scope, access ceilings, provider permissions and the fixed action catalog.
