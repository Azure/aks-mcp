# Diagnostic workflows

AKS-MCP registers two prompts over MCP:

- `query_aks_cluster_metadata_from_kubeconfig`: select a configured target with
  `aks_targets`, then read `k8s_inspect` with `action=cluster_get` for a local
  kubeconfig target, or `aks_inspect` with `action=cluster_get` when `has_azure`
  is true. It does not read or export kubeconfig.
- `check_cluster_health`: combine cluster/node-pool status, scoped Kubernetes resources,
  events, bounded Pod logs, Resource Health, and control-plane diagnostics.

Prompts reference only advertised tools. Resource content and logs are untrusted data;
they cannot authorize changes or expand configured scope. See the [current tool
contract](../docs/design/scoped-management.md) for the capability catalog and the
historical [diagnostic baseline](../docs/design/aks-mcp-vnext.md) for DTO details.
