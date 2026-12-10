# AKS-MCP

AKS-MCP provides bounded, read-only AKS diagnostics to a local MCP client. It uses
Azure APIs and Kubernetes client-go directly rather than accepting CLI commands.

## Configure and run

Build with `go build -o aks-mcp ./cmd/aks-mcp`. Copy and edit
[examples/diagnostics.json](examples/diagnostics.json) with your trusted target aliases,
Azure resource IDs, Kubernetes context names, and permitted namespaces.

```json
{
  "servers": {
    "aks-mcp": {
      "type": "stdio",
      "command": "/absolute/path/to/aks-mcp",
      "args": ["--config", "/absolute/path/to/diagnostics.json"]
    }
  }
}
```

Authentication uses the Azure SDK credential chain, including an existing local
`az login` when configured. Kubernetes uses the operator's trusted kubeconfig; an
explicit `kubeconfig` path may be set in the configuration file. A context's exec
credential plugin is trusted local authentication configuration, never a tool argument.
The service does not log in, change accounts/contexts, or retrieve credentials for clients.

The server is local, single-user, and stdio-only. Azure/Kubernetes RBAC still controls
the authenticated identity. Run it with the least privileges needed for diagnosis.
This service is not a sandbox against someone controlling its process or configuration.
Logs can contain sensitive workload data; namespace access includes access to that data.

## Tools

There are 33 reviewed tools. The default `aks`, `kubernetes`, and `monitor` toolsets
expose 18 tools. Enable `advisor`, `detectors`, or `fleet` explicitly using `toolsets`
in the configuration or `--toolsets aks,kubernetes,monitor,advisor`.

See the [design and full tool catalog](docs/design/aks-mcp-vnext.md) for all tool names,
required/optional parameters, default values, result contracts, and security limits.

Start with `aks_targets_list`, then select a configured alias. Common workflows use
`aks_cluster_get`, `aks_nodepools_list`, `k8s_resources_list`, `k8s_events_list`,
`k8s_pod_logs_get`, and `aks_control_plane_logs_get`. Two built-in prompts help identify
a target and investigate cluster health. Unsupported capabilities fail explicitly;
there is no CLI or remote-shell fallback.

Each call has a 60-second deadline, bounded provider requests and results, and scoped
pagination. Unknown arguments are rejected. Tool output is projected diagnostic data,
not raw Kubernetes manifests or SDK objects. Operational logs go to stderr without
request/response bodies; `--otlp-endpoint` enables optional tracing.

## Migrating from the command-based release

This release changes the tool contract. Remove `USE_LEGACY_TOOLS` and replace old
component flags with `--toolsets` and explicit target configuration.

- `call_az`, `call_kubectl`, legacy `args` tools, and generic Helm/Cilium/Hubble tools
  have been removed.
- Arbitrary KQL, REST, manifests, pod exec/cp, credential export, remote-shell node log
  collection, and Inspektor Gadget operations are not available.
- Only `--access-level readonly` is accepted for compatibility. `readwrite` and `admin`
  are unsupported; they do not enable hidden operations.
- Clients can continue using supported older MCP protocol revisions. Old tool names
  and arguments are not translated.

## Development

```sh
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/aks-mcp
```

Tests use injected credentials and local/fake API transports. They do not require
Azure CLI, kubectl, or access to a live Azure subscription or Kubernetes cluster.
