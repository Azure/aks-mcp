# AKS-MCP

AKS-MCP provides bounded AKS diagnostics and scoped management to a local MCP client. It uses
Azure APIs and Kubernetes client-go directly rather than accepting CLI commands.

## Configure and run

Use a released `aks-mcp` binary when available. When building from source, use Go
1.27.5 or a newer supported patch release and run `go build -o aks-mcp ./cmd/aks-mcp`.
Choose one of the configuration paths below. Every target and write profile is trusted
startup configuration; the server never discovers arbitrary subscriptions or registers
targets dynamically.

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

For VS Code, put the entry above in `.vscode/mcp.json` (this is VS Code's MCP
configuration format). Codex uses a TOML entry instead:

```toml
[mcp_servers.aks-mcp]
command = "/absolute/path/to/aks-mcp"
args = ["--config", "/absolute/path/to/diagnostics.json"]
```

The command is always local stdio. Supported startup flags are `--config`,
`--access-level`, `--toolsets`, `--transport stdio`, `--log-level`, `--otlp-endpoint`,
and `--version`; there is no HTTP server or shell command mode.

### Existing AKS with automatic Kubernetes connection

Copy [examples/aks.json](examples/aks.json), replace the AKS resource ID and allowed
namespaces, and save it at a stable absolute path. Keep `kubernetes_connection: "aks"`
and omit `kube_context` to connect using the server's Azure identity:

```sh
./aks-mcp --config /absolute/path/to/aks.json
```

The identity needs AKS resource read and user-credential permissions, plus Kubernetes
data-plane RBAC. The server must reach the API endpoint, including private networking
when applicable. Start with “show the configured clusters, then check workloads in
the development target.” Expect `aks_targets` to report `connection_mode: "aks"`,
followed by bounded resource queries. If only Azure management is needed, select
`kubernetes_connection: "disabled"` and enable only the required Azure toolsets.

### Kubernetes without Azure management access

Use [examples/kubernetes.json](examples/kubernetes.json), set `kubeconfig` and
`kube_context` to your existing local configuration, and choose permitted namespaces:

```sh
./aks-mcp --config /absolute/path/to/kubernetes.json
# Enable fixed Kubernetes modifications, or use admin for lifecycle operations:
./aks-mcp --config /absolute/path/to/kubernetes.json --access-level readwrite
# Lifecycle operations such as delete or profile-backed create:
./aks-mcp --config /absolute/path/to/kubernetes.json --access-level admin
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

After startup, begin with “show me the configured clusters and their health.” The
client should call `aks_targets`, then select an alias from its response rather than
inventing `dev` or `prod`. The response includes configured namespaces, profiles,
connection mode and access ceilings. `effective_access_level` is the configured
process/target ceiling, not a live Azure or Kubernetes RBAC check.

### Create a cluster and deploy an application

Configure the intended target and approved cluster/application profiles before
startup; see [examples/provision-and-deploy.json](examples/provision-and-deploy.json).
Replace the resource ID and approved application image, ensure the resource group
exists, and grant the server identity creation and Kubernetes access permissions.
The example registry is a placeholder; use an image the cluster can pull.

```sh
./aks-mcp --config /absolute/path/to/provision-and-deploy.json --access-level admin
```

Start with “preview creating the development cluster and deploying the approved app;
show the planned location, node size, image and replicas before applying.” Expect
profile-backed previews, then separately authorized creation and workload verification.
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

`dry_run:true` validates local policy, profile shape, current resource state and
concurrency preconditions; it does not perform an Azure quota check, admission check,
or server-side Kubernetes dry-run. `running` means an asynchronous request was accepted;
`succeeded` means the provider API completed. Query the resource afterward to verify
Deployment rollout and pod health.
Creation previews include a bounded summary of the selected approved profile; they do
not expose a complete manifest or prove service-side quota and policy acceptance.
If a mutation is `failed` after a correctable error, fix the configuration and use a
new `request_id`. If it is `unknown`, inspect actual resource and operation state
before taking action; do not blindly retry it.

The server is local, single-user, and stdio-only. Azure/Kubernetes RBAC still controls
the authenticated identity. Run it with the least privileges needed for the enabled actions.
This service is not a sandbox against someone controlling its process or configuration.
Logs can contain sensitive workload data; namespace access includes access to that data.
Only one management process may open a given operation ledger at a time. If startup
reports `operation_store_busy`, close the other MCP client using the same configuration
and retry. Keep the same `state_dir` to preserve replay protection; do not create a
random state directory to bypass the lock.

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

### Troubleshooting the first call

`target_not_configured` means the alias is absent from the startup JSON. Verify the
exact alias returned by `aks_targets`. `scope_denied` means the process or target
ceiling does not allow that action; review the target policy before changing access.
`capability_unavailable` means the selected connection or Azure binding is not
configured. `upstream_unauthorized` and `upstream_forbidden` come from the configured
Azure/Kubernetes identity and require permission changes outside MCP. A local
kubeconfig target still needs its explicit context and Kubernetes RBAC.

For a failed mutation, correct the stated validation or permission issue and submit a
new UUID. For an unknown mutation, inspect the resource and operation state before
deciding what to do; the server deliberately will not retry it automatically.

Readonly is the default. Restore fixed writes with `--access-level readwrite` or
lifecycle management with `--access-level admin`; target-level ceilings can reduce
permissions. Every mutation requires a UUID `request_id`; `dry_run=true` previews
without sending a write. Creation and image changes use administrator-configured
profiles; [examples/management.json](examples/management.json) shows the startup configuration. A private durable ledger prevents replay from dispatching duplicate
writes, and inspect tools expose asynchronous operation status.

Use `operations_list` through the relevant inspect tool to find prior operations by
target and status after a restart. It returns summaries only; use `operation_status`
for a specific operation. Ordinary readonly provider queries do not need the operation ledger. Status and
history queries open it exclusively, as do mutations and their replays. Keep one client and one `state_dir` per
configuration; a second management client must close the first rather than bypass a
busy lock with a new directory.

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

This release changes the tool contract. An old command such as:

```sh
aks-mcp --enabled-components az_cli,kubectl --allow-namespaces default --access-level readwrite
```

becomes, after creating a trusted target configuration:

```sh
aks-mcp --config /absolute/path/to/aks.json --toolsets aks,kubernetes --access-level readwrite
```

The replacement configuration must bind target IDs/contexts and namespace scope.
An empty configuration advertises tools but has no callable targets. Old command
arguments and tool names are not translated automatically.

| Previous setting | Current setting |
| --- | --- |
| `--enabled-components` | `--toolsets`; `az_cli` becomes `aks`, `kubectl` becomes `kubernetes`, `inspektorgadget` becomes `gadget`. Network/compute reads are actions in `aks_inspect`. |
| `--allow-namespaces` | Per-target `namespaces` and `default_namespace` in JSON; omitted scope defaults to `default`, not all namespaces. |
| `--default-aks-resource-id` / `AZURE_AKS_RESOURCE_ID` | Explicit `clusters.<alias>.resource_id`; calls select that alias. |
| `--timeout` | JSON `timeout_seconds`, limited to 1..60; default 60. |
| `USE_LEGACY_TOOLS` | Unset it entirely, including a value of `false`; its presence is rejected. |
| `--access-level` | Retained values `readonly`, `readwrite`, `admin`; they enable only the fixed actions. |
| `--transport stdio`, `--log-level`, `--help` / `-h`, `--version` | Retained; only local stdio is supported. Logs use JSON on stderr; version output is a single `aks-mcp <version>` line. |
| `--otlp-endpoint` | Retained; bare `host:port` uses TLS. Use `http://localhost:4317` for a local plaintext collector. |
| `DISABLE_CACHE` | No longer read; it does not control pagination snapshots or the operation ledger. |
| `call_az` / `call_kubectl` arguments | Reviewed action schemas; arbitrary args and manifests are unavailable. |

If upgrading from an earlier build of this refactor that already has an operation
ledger, stop old clients and start the new binary once with the original configuration
unchanged. This locates and conservatively migrates its ledger. If you edited the
file first, restore its previous contents for that startup; old authority bindings
cannot be safely guessed. Subsequent unrelated target/profile additions retain
history. Kubernetes resource operations also survive unrelated namespace additions;
Gadget records conservatively bind the complete opted-in target policy. Old records
conservatively retain their previously configured candidate profiles because their
format did not record which one was used. New records bind only the profiles used
by that operation.

Default ledger location stays stable as the canonical configuration file changes.
Different files with identical initial configuration share the legacy-compatible
ledger; use distinct explicit `state_dir` values only for intentionally independent
deployments. Parallel clients for the same deployment must retain a shared ledger.
Before moving that file, set `state_dir` to the existing ledger's directory. A new
state directory starts a separate history and cannot deduplicate earlier requests.
See [durable execution](docs/design/scoped-management.md#durable-execution-and-concurrency)
for retention, migration and locking details.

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
