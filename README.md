# AKS-MCP

AKS-MCP provides bounded AKS diagnostics and scoped management to a local MCP client. It uses
Azure APIs and Kubernetes client-go directly rather than accepting CLI commands.

## Configure and run

Use Go 1.27.5 or a newer supported patch release and build with
`go build -o aks-mcp ./cmd/aks-mcp`. Copy and edit
[examples/diagnostics.json](examples/diagnostics.json) with your trusted target aliases,
Azure resource IDs and permitted namespaces. Kubernetes contexts are optional.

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

Azure authentication uses the Azure SDK credential chain, initialized only when
an operation needs an Azure token, including an existing local `az login` when
configured. Without a `kube_context`, Kubernetes connects on demand
to the configured AKS resource using the same Azure identity. The server reads AKS
user connection information into memory; it never returns credentials to the model,
writes kubeconfig, executes returned plugins, or falls back to admin credentials.
Managed Microsoft Entra clusters use Azure identity tokens; non-Entra clusters use
embedded user certificates. The process needs cluster read/user-credential access,
Kubernetes data-plane permissions, and network access to the API server.

An explicit `kube_context` instead selects the operator's trusted local kubeconfig;
the optional top-level `kubeconfig` sets its path. Local exec credential plugins
remain trusted operator configuration. This mode never falls back to Azure if the
context is unavailable. Set a target's `kubernetes_connection` to `disabled` to
permit Azure management only. The service does not log in or change accounts/contexts.

### Kubernetes without Azure management access

Use [examples/kubernetes.json](examples/kubernetes.json), set `kubeconfig` and
`kube_context` to your existing local configuration, and choose permitted namespaces:

```sh
./aks-mcp --config /absolute/path/to/kubernetes.json
# Enable fixed Kubernetes modifications, or use admin for lifecycle operations:
./aks-mcp --config /absolute/path/to/kubernetes.json --access-level readwrite
```

This mode needs neither `resource_id` nor an Azure subscription or Azure management
permission. The MCP server does not initialize Azure credentials for discovery or
local Kubernetes calls. The kubeconfig identity must still authenticate to the API
server and have the required Kubernetes permissions. An Entra-based kubeconfig may
still require its configured login/plugin; this does not grant Azure management access.

`aks_targets` remains available with only the `kubernetes` toolset. Local targets
report `has_azure:false` and `has_kubernetes:true`; absent Azure resource metadata is
omitted. These flags describe configuration, not effective permissions or readiness.
Readonly exposes `aks_targets`, `k8s_inspect` and `k8s_logs`; `readwrite` adds
`k8s_modify`, and `admin` also adds `k8s_admin`. Creation and image changes require
approved profiles just as for AKS targets.

If Azure toolsets are also enabled, AKS resource operations on a local target return
`capability_unavailable` before authentication. To use those operations, also configure
its AKS `resource_id` and grant Azure permissions. Application telemetry uses its own
configured Application Insights resource and Azure permissions, independently of the
cluster's Azure binding. Fleet configuration still requires its Azure resource ID.

## Create a cluster and deploy an application

Configure the intended target and approved cluster/application profiles before
startup; see [examples/provision-and-deploy.json](examples/provision-and-deploy.json).
In a single MCP session, discover the alias/profile names with `aks_targets`, call
`aks_admin(action=cluster_create)`, poll `aks_inspect(action=operation_status)` until
success, then call `k8s_admin(action=resource_create)` for the application profile.
Use `k8s_inspect` to verify workload readiness. No kubeconfig update or MCP restart
is needed for the default AKS connection mode.

Connection acquisition follows target/namespace/profile authorization and happens
once per tool invocation, sharing its request budget. Preflight and mutation use
the same client. Later calls obtain fresh connection material, including after
cluster recreation or certificate rotation. If provisioning or role propagation
is incomplete, retry reads after readiness; never blindly repeat an uncertain write.
This does not grant roles automatically or allow arbitrary application manifests.

The server is local, single-user, and stdio-only. Azure/Kubernetes RBAC still controls
the authenticated identity. Run it with the least privileges needed for the enabled actions.
This service is not a sandbox against someone controlling its process or configuration.
Logs can contain sensitive workload data; namespace access includes access to that data.

## Tools

There are at most 17 domain tools. The default `aks`, `kubernetes`, and `monitor`
toolsets expose 7 readonly tools, 9 with `readwrite`, or 11 with `admin`. With all
six standard toolsets enabled, the corresponding counts are 10, 13 and 16.
The optional `gadget` toolset adds one tool at each access level (11, 14 and 17 total).

Start with `aks_targets`, then select a configured alias. Use actions such as
`aks_inspect(action=cluster_get)`, `k8s_inspect(action=resources_list)` and
`aks_monitor(action=control_plane_logs_get)`. `k8s_logs` and `aks_app_telemetry`
are single-operation tools. Enable `advisor`, `detectors`, `fleet` or `gadget` explicitly.
`inspektor_gadget_observability` restores fixed Gadget actions with bounded capture
sessions; see [Gadget setup and action parameters](docs/inspektor-gadget-usage.md).

Readonly is the default. Restore fixed writes with `--access-level readwrite` or
lifecycle management with `--access-level admin`; target-level ceilings can reduce
permissions. Every mutation requires a UUID `request_id`; `dry_run=true` previews
without sending a write. Creation and image changes use administrator-configured
profiles; [examples/management.json](examples/management.json) shows the startup configuration. A private durable ledger prevents replay from dispatching duplicate
writes, and inspect tools expose asynchronous operation status.

See the [management design and full action catalog](docs/design/scoped-management.md)
for parameters, profiles, concurrency guarantees, persistence and the migration
from the previous 33 names. The [initial diagnostic catalog](docs/design/aks-mcp-vnext.md)
documents existing read DTOs and parameter limits. Two built-in prompts help identify
a target and investigate cluster health.

Each call has a maximum 60-second deadline (Gadget background captures allow up to
five minutes of observation plus 20 seconds for setup and 10 seconds for final
draining), bounded provider requests and results, and scoped
pagination. Unknown arguments are rejected. Tool output is projected diagnostic data,
not raw Kubernetes manifests or SDK objects. Operational logs go to stderr without
request/response bodies; `--otlp-endpoint` enables optional tracing.

## Migrating from the command-based release

This release changes the tool contract. Remove `USE_LEGACY_TOOLS` and replace old
component flags with `--toolsets` and explicit target configuration.

- `call_az`, `call_kubectl`, legacy `args` tools, and generic Helm/Cilium/Hubble tools
  have been removed.
- Arbitrary KQL, REST, manifests, pod exec/cp, credential export, remote-shell node log
  collection are not available.
- Inspektor Gadget retains its old tool name with closed action schemas. Arbitrary
  `filter_params`, image overrides, packet filters and detached remote instances are
  replaced by configured scope and process-owned sessions.
- `readwrite` and `admin` enable fixed, reviewed actions. They do not restore arbitrary
  commands, manifests, credentials or dynamically registered targets.
- Clients can continue using supported older MCP protocol revisions. Old tool names
  and arguments are not translated.
- Targets without `kube_context` now default to automatic AKS connections. Set
  `kubernetes_connection: "disabled"` to preserve an Azure-only target. Discovery's
  `has_kubernetes` describes configured capability, not resource existence/readiness.

## Development

```sh
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/aks-mcp
make security
```

Tests use injected credentials and local/fake API transports. They do not require
Azure CLI, kubectl, or access to a live Azure subscription or Kubernetes cluster.
