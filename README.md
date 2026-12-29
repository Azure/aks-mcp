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
`--enabled-components`, `--access-level`, `--timeout`, `--allow-namespaces`,
`--default-aks-resource-id`, `--transport stdio`, `--log-level`, `--otlp-endpoint`,
`--help`, and `--version`; there is no HTTP server or shell command mode.
`--enabled-components` accepts `aks`, `kubernetes`, `monitor`, `advisor`, `detectors`,
`fleet`, and `gadget`. Explicit CLI values override JSON `enabled_components`;
an explicitly empty CLI value enables all seven. Without a CLI selection, omitted
or empty JSON `enabled_components` also enables all seven. `USE_LEGACY_TOOLS` is
silently ignored, including `true`, `false`, and an empty value.

### Zero-configuration local startup

Omit `--config` for a local cluster. When `kubernetes` or `gadget` is enabled, the
server loads the trusted `KUBECONFIG` (or the client-go default path) and pins its
current context at startup. With neither component selected, it does not load the
local context. The local target
uses the stable alias `default`; an empty `--allow-namespaces` means all namespaces,
and the flag also accepts lists or anchored regular expressions. This target is
cluster-scoped so node reads remain available; access level still limits writes.

```sh
KUBECONFIG=/absolute/path/to/kubeconfig ./aks-mcp --access-level readonly
```

`--default-aks-resource-id` (or `AZURE_AKS_RESOURCE_ID`) adds a separate stable `aks`
alias; it is never assumed to be the same cluster as `default`. Startup performs no
Azure calls, login, CLI execution, or cloud inventory discovery. With `--config`,
ambient contexts and ARM environment values do not create targets. Explicit local
contexts still load from JSON `kubeconfig` or the usual `KUBECONFIG` files.
Without an eligible local context or a default ARM resource ID, discovery has no targets;
the server does not guess an Azure cluster from a context name or subscription.

The context namespace remains the default when allowed. Otherwise the first allowed
literal namespace is used. A pattern-only policy may exclude the context namespace;
in that case callers must specify a matching namespace. Workload queries use the
default namespace or explicit concrete namespaces; `resources_list` accepts at
most 16 namespaces. All-namespace authorization does not enable an unbounded
cross-namespace query. Node IO capture requires explicit JSON opt-in.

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
`kubernetes_connection: "disabled"` and enable only the required Azure components.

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

`aks_targets` remains available with only the `kubernetes` component. Local targets
report `has_azure:false` and `has_kubernetes:true`; absent Azure resource metadata is
omitted. These flags describe configuration, not effective permissions or readiness.
Readonly exposes `aks_targets`, `k8s_inspect` and `k8s_logs`; `readwrite` adds
`k8s_modify`, and `admin` also adds `k8s_admin`. Creation and image changes require
approved profiles just as for AKS targets.

If Azure components are also enabled, AKS resource operations on a local target return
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

All seven components are enabled by default, exposing 11 readonly tools, 14 with
`readwrite`, or 17 with `admin`. Selecting only `aks,kubernetes,monitor` exposes
7/9/11 tools; all six non-Gadget components expose 10/13/16. Components select
capabilities while the access level and target policy continue to authorize actions.

Start with `aks_targets`, then select a configured alias. Use actions such as
`aks_inspect(action=cluster_get)`, `k8s_inspect(action=resources_list)` and
`aks_monitor(action=control_plane_logs_get)`. `k8s_logs` and `aks_app_telemetry`
are single-operation tools. Use `--enabled-components` to select a smaller catalog.
`inspektor_gadget_observability` restores fixed Gadget actions with bounded capture
sessions; see [Gadget setup and action parameters](docs/inspektor-gadget-usage.md).

### Discover a target, then call a tool

The `cluster` parameter is a registered **alias**, not an Azure cluster name,
ARM resource ID, kubeconfig context, or connection configuration. When an agent
does not know the alias, it should follow this sequence:

1. Call `aks_targets({})`. Read `data.items`; follow `data.next_cursor` using
   `cursor` and the same filters until the intended target is found or the list ends.
   Omit `subscription` initially; it is an optional configured subscription alias,
   not a subscription ID.
2. Identify the intended target by `resource_id`/`name` for Azure or `kube_context`
   for a local connection. Use its exact `alias` for subsequent `cluster` arguments.
   Check `has_azure`, `has_kubernetes`, namespace scope and `effective_access_level`,
   and use only tools advertised by the server. These fields do not verify live RBAC
   or resource existence.
3. Call the chosen tool. For example, if discovery returns `alias: "default"`,
   `kube_context: "my-local-context"`, `has_kubernetes: true` and permits namespace
   `team`, a pod query is:

   ```json
   {"action":"resources_list","cluster":"default","kind":"pod","namespaces":["team"]}
   ```

   Pass this object to `k8s_inspect`; use `default`, not `my-local-context`.

For Fleet operations, call `aks_targets({"kind":"fleet"})` and pass the returned
`alias` as `fleet`. For creation or image changes, select a matching
`profiles[].alias` and `kind` from the chosen target; application telemetry uses
that cluster's `applications` aliases. Known aliases may be reused directly;
discovery is guidance, not a mandatory per-call handshake.

Without `--config`, the only possible targets are local `default` and ARM `aks`.
They may refer to different clusters, and neither alias implies the other exists.
Discovery returns only the context name, never kubeconfig contents, file paths or
credentials. It does not enumerate all kubeconfig contexts or Azure subscriptions.
If the target is missing after pagination, the agent must report the missing startup
configuration instead of guessing a name or choosing another cluster. An empty
list means no targets were registered (or none match the filter), not that Azure
contains no clusters. Remove a subscription filter before concluding that no targets
are configured. An operator can set the local context or ARM flag/environment before
no-config startup, or supply `--config` for explicit targets and approved profiles.
Creation also requires a predeclared target and profile; it does not register a new
alias dynamically. After creating that target, the same alias supports Kubernetes
operations through the `aks` connection mode without a restart.

For a complete example using both startup modes, see
[debugging a cluster](docs/debugging-a-cluster.md): discovery, Deployment and pod
inspection, events/logs, optional Azure diagnostics, and missing-target handling.

### Troubleshooting the first call

`target_not_configured` means the alias is absent from the startup targets. Verify the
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

Each call uses the configured timeout (600 seconds by default). Provider requests
retain separate timeouts and budgets. Gadget background captures allow up to
five minutes of observation plus 20 seconds for setup and 10 seconds for final
draining. Provider results and pagination remain bounded. Unknown arguments are
rejected. Tool output is projected diagnostic data,
not raw Kubernetes manifests or SDK objects. Operational logs go to stderr without
request/response bodies; `--otlp-endpoint` enables optional tracing.

## Migrating from the command-based release

This release changes the tool contract. An old command such as:

```sh
aks-mcp --enabled-components az_cli,kubectl --allow-namespaces default --access-level readwrite
```

becomes, retaining the same local kubeconfig and namespace selection:

```sh
aks-mcp --enabled-components aks,kubernetes --allow-namespaces default --access-level readwrite
```

No JSON configuration is required for this local startup. Use `--config` for
explicit multiple targets, approved creation/image profiles, or additional policies.
An empty configuration advertises tools but has no callable targets. Old command
arguments and tool names are not translated automatically.

Target selection also changes: later tool calls accept registered aliases, not
arbitrary cluster names or ARM IDs. No-config startup registers only the eligible
local `default` and supplied ARM `aks` targets; discovery does not scan a subscription.
Switching current-context after startup does not redirect the running server.
Use explicit configuration to register multiple targets before startup.

This example preserves the launch syntax; available operations follow the new
fixed action catalog. `az_cli` has no one-to-one replacement: choose the bounded
domain components needed by the workflow. Supported `network` and `compute`
operations are grouped under `aks`; `kubectl` maps to `kubernetes`, and
`inspektorgadget` maps to `gadget`. `monitor`, `advisor`, `detectors`, and `fleet`
retain their names. Generic Helm, Cilium, and Hubble passthrough has no replacement.

| Previous setting | Current setting |
| --- | --- |
| `--enabled-components` | Retained as the sole selector. Valid values are `aks`, `kubernetes`, `monitor`, `advisor`, `detectors`, `fleet`, `gadget`; old values such as `az_cli`, `kubectl`, `inspektorgadget`, `call_az`, and `call_kubectl` are rejected. |
| `--toolsets` / JSON `toolsets` from earlier refactor builds | Removed. Use `--enabled-components` / JSON `enabled_components`; omitted or empty selection means all seven components. |
| `--allow-namespaces` | Retained for no-config startup: empty means all namespaces and anchored regular expressions are supported. With config, empty adds no restriction; a non-empty filter only narrows configured scopes. JSON uses `allow_all_namespaces`, `namespace_patterns`, and concrete `namespaces`. Overlaying patterns on configured patterns is rejected; put the final policy in JSON. |
| `--default-aks-resource-id` / `AZURE_AKS_RESOURCE_ID` | Retained for no-config startup as the separate stable `aks` alias; it never rebinds local `default`. With config, an explicit flag must match a configured target. |
| `--timeout` | Retained integer seconds, positive and overflow-checked; default 600. JSON `timeout_seconds` follows the same rule. Provider HTTP requests retain their separate timeouts, and request/result/capture limits still apply. |
| `USE_LEGACY_TOOLS` | Silently ignored for every value. |
| `--access-level` | Retained values `readonly`, `readwrite`, `admin`; they enable only the fixed actions. |
| `--transport stdio`, `--log-level`, `--help` / `-h`, `--version` | Retained; only local stdio is supported. Logs use JSON on stderr; `--version` retains the legacy five-line output. |
| `--otlp-endpoint` | Retained; bare `host:port` and `http://host:port` use plaintext gRPC, while `https://host:port` uses TLS. |
| `DISABLE_CACHE` | No longer read; it does not control pagination snapshots or the operation ledger. |
| `call_az` / `call_kubectl` arguments | Reviewed action schemas; arbitrary args and manifests are unavailable. |

If upgrading from an earlier build of this refactor that already has an operation
ledger, stop old clients and start the new binary once with the original configuration
unchanged except for renaming the former JSON `toolsets` key to `enabled_components`.
Component selection is excluded from operation bindings, so this rename preserves
recovery. This locates and conservatively migrates its ledger. If you edited the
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
- Configured targets without `kube_context` use automatic AKS connections; set
  `kubernetes_connection: "disabled"` for Azure-only targets. No-config startup can
  pin a local context as `default` when `kubernetes` or `gadget` is enabled, with an
  optional separate `aks` target. Discovery's `has_kubernetes` describes configured
  capability, not readiness.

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

The standalone SDK client in `scripts/live-mcp-client` supports optional `--config`
and server flags after `--` for live stdio calls. See the
[startup compatibility E2E report](docs/testing/startup-compat-live-2026-12-29.md)
for the latest real AKS, Kubernetes and Gadget results, coverage limits and cleanup.
