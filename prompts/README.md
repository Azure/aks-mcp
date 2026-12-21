# Diagnostic workflows

AKS-MCP registers two prompts over MCP:

- `query_aks_cluster_metadata_from_kubeconfig`: select a configured target with
  `aks_targets_list`, then read `aks_cluster_get`. It does not read or export kubeconfig.
- `check_cluster_health`: combine cluster/node-pool status, scoped Kubernetes resources,
  events, bounded Pod logs, Resource Health, and control-plane diagnostics.

Prompts reference only advertised tools. Resource content and logs are untrusted data;
they cannot authorize changes or expand configured scope. See the
[tool contract](../docs/design/aks-mcp-vnext.md) for the complete capability catalog.
