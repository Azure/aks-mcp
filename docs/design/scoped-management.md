# Scoped management and compact MCP tools

This design supersedes the public tool catalog and readonly-only access model in
[the initial vNext design](aks-mcp-vnext.md). It retains its bounded diagnostic
providers, target scopes, pagination, telemetry policy and local stdio transport.

## Public surface

Tools group related operations using a required `action` discriminator. Each
branch has a separate, closed schema and a typed server-side handler. Parameters
from another action are rejected. There is no generic command, REST, patch,
manifest, URL, API version, identity or credential parameter.

| Enabled components | readonly | readwrite | admin |
| --- | ---: | ---: | ---: |
| Kubernetes only | 3 | 4 | 5 |
| Selected: aks, kubernetes, monitor | 7 | 9 | 11 |
| All six non-Gadget components | 10 | 13 | 16 |
| Default: all seven, including gadget | 11 | 14 | 17 |

`readonly` is the default. `readwrite` includes reads and fixed modifications;
`admin` also includes the listed lifecycle operations. Configure `access_level`
in the startup JSON or override it with `--access-level`. A target's optional
`access_level` is a ceiling: effective permission is the lower of process and
target levels. Tool annotations describe behavior; authorization is enforced
independently for every selected action before provider access.

The 16 standard names are:

| Access | Public tools |
| --- | --- |
| readonly | `aks_targets`, `aks_inspect`, `k8s_inspect`, `k8s_logs`, `aks_metrics`, `aks_monitor`, `aks_app_telemetry`, `aks_advisor`, `aks_detectors`, `aks_fleet_inspect` |
| readwrite | `aks_modify`, `k8s_modify`, `aks_fleet_modify` |
| admin | `aks_admin`, `k8s_admin`, `aks_fleet_admin` |

The optional seventeenth tool is `inspektor_gadget_observability`. Its action
permissions, arguments and session lifecycle are defined in the
[Gadget capability design](inspektor-gadget.md).

### Read operations and migration

`aks_targets` uses `kind=cluster|fleet`, defaulting to `cluster`. Cluster discovery
is always available, including when the AKS component is disabled; it reads trusted
configuration without contacting Azure or Kubernetes. The Fleet branch
requires the Fleet component. `k8s_logs` and `aks_app_telemetry` have no discriminator.
All other tools require `action`. Parameters and diagnostic DTOs from the initial
catalog remain unchanged unless specified below. Old names are internal operation
IDs only and are no longer advertised or callable.

| Old name | New tool | Action (or kind) |
| --- | --- | --- |
| aks_targets_list | aks_targets | kind=cluster |
| aks_fleets_list | aks_targets | kind=fleet |
| aks_cluster_get | aks_inspect | cluster_get |
| aks_nodepools_list | aks_inspect | nodepools_list |
| aks_nodepool_get | aks_inspect | nodepool_get |
| aks_network_get | aks_inspect | network_get |
| aks_nodepool_compute_get | aks_inspect | nodepool_compute_get |
| k8s_resources_list | k8s_inspect | resources_list |
| k8s_resource_get | k8s_inspect | resource_get |
| k8s_events_list | k8s_inspect | events_list |
| k8s_metrics_get | k8s_inspect | metrics_get |
| k8s_pod_logs_get | k8s_logs | none |
| aks_metric_namespaces_list | aks_metrics | namespaces_list |
| aks_metric_definitions_list | aks_metrics | definitions_list |
| aks_metrics_get | aks_metrics | values_get |
| aks_resource_health_events_list | aks_monitor | health_events_list |
| aks_diagnostic_settings_list | aks_monitor | diagnostic_settings_list |
| aks_control_plane_logs_get | aks_monitor | control_plane_logs_get |
| aks_app_telemetry_get | aks_app_telemetry | none |
| aks_advisor_recommendations_list | aks_advisor | recommendations_list |
| aks_advisor_report_get | aks_advisor | report_get |
| aks_detectors_list | aks_detectors | list |
| aks_detector_report_get | aks_detectors | report_get |
| aks_detector_category_report_get | aks_detectors | category_report_get |
| aks_fleet_get | aks_fleet_inspect | fleet_get |
| aks_fleet_members_list | aks_fleet_inspect | members_list |
| aks_fleet_member_get | aks_fleet_inspect | member_get |
| aks_fleet_update_runs_list | aks_fleet_inspect | update_runs_list |
| aks_fleet_update_run_get | aks_fleet_inspect | update_run_get |
| aks_fleet_update_strategies_list | aks_fleet_inspect | update_strategies_list |
| aks_fleet_update_strategy_get | aks_fleet_inspect | update_strategy_get |
| aks_fleet_placements_list | aks_fleet_inspect | placements_list |
| aks_fleet_placement_get | aks_fleet_inspect | placement_get |

`aks_inspect`, `k8s_inspect`, and `aks_fleet_inspect` also support
`action=operation_status`, requiring `operation_id` plus `cluster` or `fleet`.
The ID must belong to that domain, target and persisted configuration binding.
The same tools, plus `inspektor_gadget_observability`, support
`action=operations_list` with `cluster` (`fleet` for Fleet), optional `status`,
`page_size`, and `cursor`. Status filters are `preparing`, `dispatched`, `running`,
`succeeded`, `failed`, and `unknown`. The paginated result includes operation ID,
public tool/action, target, status, update time and error code. It excludes request
IDs, input hashes, polling references and raw parameters. Discovery requires the
current target/domain scope and a matching operation binding, but no provider call.

Kubernetes resource projections include `uid` and `resource_version`. Refresh
these values before a modification or deletion. Azure ETags are exposed where
available. The pinned APIs support conditions for cluster/node-pool PUT/DELETE
and Fleet resource mutations; AKS start/stop do not support conditions.
Configured target discovery includes available profile aliases and kinds, never
profile bodies, credentials or identity material. It also returns
`connection_mode` and `effective_access_level`; these describe configuration, not
provider RBAC or resource existence. Optional profile `description` is a single-line
operator-owned explanation limited to 512 bytes.

Resource projections expose regular/init container names and images, Pod readiness,
restart counts, waiting reason/message, last termination reason/exit code, owner
references and equality selectors. Zero replica/readiness counts are preserved.
Truncated projections report `projection_partial`, envelope `partial`, and a warning;
selectors requiring expressions are not presented as complete equality selectors.
Projection limits never stop inventory pagination or skip later namespaces. Pod logs
are capped at 64 KiB of raw data so both JSON representations fit the wire budget,
including worst-case escaping; truncated logs report both `data.truncated` and `partial`.

### Mutation parameters

All actions below require a configured `cluster` or `fleet` alias, `action`, and
`request_id` (UUID). `dry_run` is optional and defaults to `false`. A true value
runs local validation and read-only preflight and returns a preview; it never
sends a write request, including Kubernetes server-side dry-run requests.

`?` denotes an optional field. Numbers are integers. Names are validated resource
names; they cannot become arbitrary API paths. Additional action-specific fields:

| Tool | Action | Parameters |
| --- | --- | --- |
| aks_modify | nodepool_scale | node_pool, count |
| aks_modify | autoscaler_set | node_pool, enabled:boolean, min_count?, max_count? |
| k8s_modify | scale | kind, name, namespace?, resource_version, uid?, replicas |
| k8s_modify | restart | kind, name, namespace?, resource_version, uid? |
| k8s_modify | image_set | kind, name, namespace?, resource_version, uid?, container, image_profile |
| aks_fleet_modify | member_group_set | member, group |
| aks_fleet_modify | update_run_start | update_run |
| aks_fleet_modify | update_run_stop | update_run |
| aks_admin | cluster_create | profile |
| aks_admin | cluster_delete | none |
| aks_admin | cluster_start | none |
| aks_admin | cluster_stop | none |
| aks_admin | cluster_upgrade | version |
| aks_admin | nodepool_create | node_pool, profile |
| aks_admin | nodepool_delete | node_pool |
| aks_admin | nodepool_upgrade | node_pool, version |
| k8s_admin | resource_create | profile, name, namespace?, replicas? |
| k8s_admin | resource_delete | kind, name, namespace?, uid, resource_version |
| k8s_admin | node_cordon | node, resource_version |
| k8s_admin | node_uncordon | node, resource_version |
| aks_fleet_admin | fleet_create | profile |
| aks_fleet_admin | fleet_delete | none |
| aks_fleet_admin | member_add | member, cluster, group? |
| aks_fleet_admin | member_delete | member |
| aks_fleet_admin | update_strategy_create | name, profile |
| aks_fleet_admin | update_strategy_delete | update_strategy |
| aks_fleet_admin | update_run_create | name, profile |
| aks_fleet_admin | update_run_delete | update_run |
| aks_fleet_admin | placement_create | name, profile |
| aks_fleet_admin | placement_delete | placement |

Scale supports `deployment` and `statefulset`. Restart/image changes also support
`daemonset`. Image changes address one named container and require a configured
image alias; callers cannot supply an image URL or change all containers at once.
Kubernetes replica counts are bounded to 0..10000, with tighter creation-profile
bounds when configured. Node-pool counts are bounded to 0..1000; system pools require at least one node.
Enabling autoscaling requires min_count and max_count; disabling rejects bounds.
Manual scaling requires autoscaling to be disabled.

Create profiles support Deployment, StatefulSet, DaemonSet, Job, CronJob, Service,
Ingress, PersistentVolumeClaim and Namespace. Deletion also supports Pod and
ReplicaSet. Namespace creation/deletion requires both cluster-scoped permission
and membership of the namespace name in the configured allowlist. Node operations
require cluster-scoped permission. No node delete/drain, Secret, RBAC, CRD,
PersistentVolume or EndpointSlice management is exposed.

### Profiles and target creation

Profiles are administrator-owned startup configuration:

```json
{
  "profiles": {
    "api-image": {
      "kind": "image",
      "targets": ["prod"],
      "spec": {"image": "registry.example.com/api:approved"}
    },
    "api-deployment": {
      "kind": "kubernetes/Deployment",
      "targets": ["prod"],
      "min_replicas": 1,
      "max_replicas": 5,
      "spec": {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": {"labels": {"app": "api"}},
        "spec": {
          "replicas": 2,
          "selector": {"matchLabels": {"app": "api"}},
          "template": {
            "metadata": {"labels": {"app": "api"}},
            "spec": {"containers": [{"name": "api", "image": "registry.example.com/api:approved"}]}
          }
        }
      }
    }
  }
}
```

Supported profile kinds are `image`, `kubernetes/<Kind>`, `aks/cluster`,
`aks/nodepool`, `fleet/fleet`, `fleet/update_strategy`, `fleet/update_run`, and
`fleet/placement`. `spec` is a fixed JSON resource body owned by the administrator.
It is not a template language: no variable interpolation, free-form caller
parameters, remote manifests or URL fetching occurs. The implementation overrides
only explicit resource identity fields and the documented optional replicas.
The fixed writable schemas validate nested required fields before dispatch. Azure
creation profiles reject unknown fields rather than silently discarding operator
typos. Existing resource reads used for GET-modify-PUT still discard server-owned
fields when projecting the write payload. Fleet
update-run profiles must select either an inline strategy or an updateStrategyId.
Creation previews include the selected profile and a bounded summary of reviewed
fields: Kubernetes replicas and regular/init container images; AKS location,
version and node pool sizing; Fleet resource-specific creation settings. The
summary never includes full manifests, environment variables, credentials or arbitrary
profile properties. A preview that cannot fit the ledger's change budget fails
before dispatch; it is never silently truncated. Dry-run is a local/read preflight,
so service-side policy or quota can still reject a real write. Changing configuration requires restarting the server.

Cluster/Fleet creation uses an already configured alias and resource ID, including
its subscription/resource group/name. It cannot register a target dynamically.
Fleet member addition accepts an already configured cluster alias. Kubernetes
connection policy and optional local context selection remain trusted startup configuration.
Profiles are part of the authority granted by the administrator and must be reviewed
with the privileges of the Azure/Kubernetes identity that will apply them.

### Runtime AKS connections

Startup has two distinct modes. Without `--config`, enabling `kubernetes` or
`gadget` pins the current context from `KUBECONFIG` (or the default kubeconfig path)
as the stable local alias
`default`, preserving its context namespace when permitted. An optional
`--default-aks-resource-id` (or `AZURE_AKS_RESOURCE_ID`) adds the independent stable
alias `aks`; it never assumes that target is the local cluster. If neither local
component is enabled, the kubeconfig is not loaded. No Azure calls,
login, CLI execution, or cloud inventory discovery occur during startup. The local
target is cluster-scoped to preserve node reads, while access level still limits
writes. `aks_targets` returns whichever of these aliases were registered and their
capabilities. Local targets include `kube_context` to identify the pinned context;
connection files and credentials are never returned. Callers pass the exact returned
`alias` as `cluster`, not the context name, ARM ID or Azure resource name. Discovery
does not add targets or check whether a predeclared creation target already exists.
An empty result includes setup guidance; an empty subscription-filtered result
instead directs callers to list without the filter. Unknown aliases direct callers
back to discovery. Known aliases can be reused without a discovery handshake.

With `--config`, ambient contexts and ARM environment values do not create targets.
Explicit local contexts still use the configured kubeconfig path or standard
`KUBECONFIG` loading rules.
An explicit ARM flag must match a configured target and cannot rebind it. The
`--allow-namespaces` flag adds no restriction when empty and otherwise only narrows
scope in this mode; configured
scope is expressed explicitly with `allow_all_namespaces`, `namespace_patterns`, or
concrete `namespaces`. Namespace regular expressions are anchored, and every
concrete tool namespace is validated. Pattern-only scope can exclude the context's
default namespace; callers must then specify a matching namespace. Workload Gadget
captures always use one concrete namespace. Node IO observation requires separate
explicit target authorization. CLI patterns cannot overlay configured patterns;
put the final pattern policy in JSON instead.

A cluster's optional `kubernetes_connection` is `aks`, `kubeconfig`, or `disabled`.
When omitted, an explicit `kube_context` selects `kubeconfig`; otherwise the default
is `aks`. Explicit `aks` rejects a local context, and `kubeconfig` requires one.
Operators migrating an Azure-only target must select `disabled` if Kubernetes
access is not intended. `has_kubernetes` reports configured capability only.

In configured `kubeconfig` mode, `resource_id` is optional. An explicit context is
mandatory; the server does not implicitly import an ambient context. Nonempty
resource IDs are still validated as AKS IDs. Without a resource ID, discovery
reports `has_azure:false` and omits Azure resource metadata. `has_azure` reports a
configured binding, not permission or resource existence. AKS management,
cluster-bound Azure diagnostics and Fleet member addition reject such a target with
`capability_unavailable` before token acquisition or provider access. AKS profiles
cannot bind to local-only targets; Kubernetes and image profiles can.

Azure credentials are initialized on the first token request. Local discovery and
Kubernetes calls work even without valid Azure credential configuration. Local
kubeconfig authentication (including any trusted exec plugin) and Kubernetes RBAC
remain required. Application Insights telemetry uses its own configured resource
binding and can coexist with a local-only cluster. Fleet resource IDs remain required.
Gadget captures can use an existing local runtime, while Azure extension management
requires an AKS binding. See [the Kubernetes-only example](../../examples/kubernetes.json).

In `aks` mode, authorized Kubernetes calls resolve a connection from the configured
ARM resource ID, using a fixed resource GET and `listClusterUserCredential` POST.
The POST is an internal authentication read, counts toward the same request budget,
and does not consume a durable mutation dispatch permit. No additional MCP tool or
credential argument is exposed. Resource/namespace/profile validation happens first.

Returned connection data is parsed into a new in-memory client configuration. The
HTTPS endpoint must match the resource's ARM `fqdn` or `privateFQDN`, with embedded
CA verification and redirects disabled. Returned executable auth plugins, file
references, proxies, impersonation and insecure TLS are never enabled. Managed
Entra authentication uses the server's existing Azure credential with the fixed
public-Azure AKS audience; non-Entra user certificates are supported. Legacy AAD
and other Azure clouds require a trusted local context. Admin credentials are
never fetched, credentials are not exported or persisted, and local files are not
changed. Existing explicit kubeconfig contexts keep their original identity and
do not fall back to the Azure identity.

Resolution occurs on first Kubernetes access within each invocation. Its client
is pinned through preflight and dispatch, while subsequent invocations resolve
fresh material to handle initial creation, deletion/recreation and certificate
rotation. Failed connection attempts are not cached across calls. Token acquisition
continues through the Azure credential, allowing token renewal. No write is retried
automatically on connection/authentication failures. If token acquisition fails
after the durable dispatch boundary, the outcome may conservatively be `unknown`.

Thus `cluster_create` -> `operation_status` -> `resource_create` works in the same
server session without kubeconfig setup or restart. The configured identity must
already have managed-cluster read/user-credential permission and the required
Kubernetes data-plane authorization; the process must reach the API server. This
change does not dynamically register targets, grant RBAC roles, expand profiles,
or change Fleet hub connection setup (which still uses its configured context).

## Durable execution and concurrency

Before a real write, the server reserves the UUID in a private operation ledger.
It records dispatch intent durably before sending the request. Replaying a UUID
with the same operation, parameters and configuration binding returns its existing
result; using the UUID for a different request fails with a conflict. Dry runs do
not reserve the UUID, so a reviewed preview can be submitted using the same ID.
Preview and real preparation validate the same summary bounds before dispatch.
A rejected preflight or invalid plan returns an MCP tool error on the first call
and saves a terminal `failed` record for real requests. Replaying its UUID returns
that saved result without preparing or dispatching again; a successful status/replay
query does not mean the mutation succeeded. Always inspect `data.status`.

The ledger is limited to 1024 records. Succeeded/failed records are retained for
24 hours; running and unknown records are not silently evicted. Deduplication is
therefore guaranteed within retention, not forever. If active records fill the
ledger, new mutations fail closed. Persisted state contains hashes, safe projected
changes, status and a private polling reference; it does not contain credentials,
raw arguments, manifests or raw provider responses.

`state_dir` is trusted startup configuration. Without it, a private locator under
`$UserCacheDir/aks-mcp/operations` anchors the ledger to the canonical startup
configuration file path. Configuration content changes do not move that ledger.
Moving/copying the configuration file requires an explicit `state_dir` pointing to
the existing ledger if recovery is required. The initial directory retains the legacy configuration hash for cross-version lock
safety: different files with identical initial configuration share that ledger.
Use explicit, distinct `state_dir` values only for intentionally independent deployments,
not for parallel clients that need shared replay protection. Library callers without a file path
retain configuration-hash isolation and should set `StateDir` for stable recovery.

No-config startup uses a separate ledger directory derived from the ordered,
normalized kubeconfig source paths. Namespace/access changes and adding a local
context at those same paths retain the directory; changing the source paths creates
an independent instance. Local operation bindings also include these paths, so
identically named contexts from different files cannot replay each other's writes,
even if an operator explicitly selects a shared ledger. Instances using the same
source paths share the single-process lock. Local `default` and Azure `aks` aliases
remain stable when either target is added or removed.

Each new record binds only its relevant target connection/scope, the profiles it
used and any secondary Fleet member cluster. Azure operations bind to ARM identity;
Kubernetes operations bind to their connection and actually used namespaces or
cluster-scoped grant; adding an unrelated namespace does not invalidate them. Profile descriptions,
permission ceilings and grants to unrelated targets do not invalidate recovery.
Changing a used template or rebinding the relevant target rejects replay and status
access; the history listing omits records whose authority no longer matches.
Gadget capture/start/stop records retain a conservative binding to the complete
opted-in target policy, including its namespace allowlist. Changing that allowlist
can invalidate Gadget history even when the changed namespace was unrelated to the
capture. The narrower per-operation namespace behavior described above applies to
Kubernetes resource operations; Gadget capture sessions themselves remain process-owned.

On the first upgrade from full-configuration bindings, start with the original
configuration, renaming only a former `toolsets` key to `enabled_components` if present.
Component selection is excluded from bindings. The locator preserves the original ledger directory and
OS lock, including an empty ledger held by an old process. Matching old records are
migrated conservatively: their old format cannot identify the used profile, so all
profiles and Kubernetes scope grants then bound to that target remain in their binding. Fleet member additions
also retain all then-configured candidate clusters. Later additions are unrelated.
If configuration was changed before the first upgrade, restore it before migration;
the server does not guess which old ledger or authority belongs to the new setup.
Keep a backup before upgrading; do not run old and new servers concurrently.

Directories and files use Unix modes 0700 and 0600; Windows deployments must use a
private directory protected by the operator's ACLs. One process holds an exclusive
OS lock for the ledger lifetime. Management startup acquires it immediately;
readonly `operations_list`/`operation_status` acquires it lazily. Ordinary readonly
provider queries do not need it. A second client receives `operation_store_busy`:
close the first client, then retry using the same ledger. Selecting a fresh directory
would discard replay protection and is not a recovery procedure. After a crash,
OS lock release permits reopening. Storage must provide local filesystem locking,
atomic rename and durable flush semantics. Use persistent storage in containers.

After restart, `preparing` and `dispatched` records become `unknown`; an uncertain
request is never automatically repeated. Running Azure operations retain their
server-owned polling reference. The reference is validated for Azure origin and
subscription, persisted privately and never returned to the model. Poll through
the inspect tool's `operation_status` action. Cancellation or timeout of an MCP
request does not cancel an operation already accepted by Azure.

Kubernetes patches use a resourceVersion JSON Patch test; deletes use UID and
resourceVersion preconditions. Creation uses the API's atomic named create and
never replaces an existing object. ARM uses conditional requests only where the
specific API supports them; otherwise the result explicitly describes the lack
of atomic concurrency protection. A preflight GET alone is not compare-and-swap.

Mutation `data` contains:

| Field | Meaning |
| --- | --- |
| operation_id | Opaque persisted identifier; empty for a preview |
| status | preview, preparing, dispatched, running, succeeded, failed, or unknown |
| resource | Safe resource reference when known |
| changes | Projected field/before/after changes; no full manifest |
| concurrency_protection | Actual protection or its limitation |
| error_code | Sanitized machine-readable failure code, if present |
| error_details | Bounded provider code, HTTP status, request/correlation UUIDs and fixed troubleshooting hint, when available |

Schema errors identify the invalid schema-owned field and its accepted constraints;
they do not echo caller values or unknown field names. Provider errors retain safe
metadata for troubleshooting without exposing raw bodies, provider messages, tokens
or secrets. Async failures preserve these details in the ledger across restarts.

`running` means the provider accepted an asynchronous request. `succeeded` means
the request completed according to the provider API. For
Kubernetes, it does not imply a workload rollout is healthy or deletion has finished
through finalizers. Inspect current resource state separately.

## Schema and protocol budgets

The public output schema describes the common `data`, `partial`, `warnings`,
`fetched_at` envelope. Each handler still validates its complete typed result DTO
on the server before emitting structured content plus the JSON text fallback.
Input branches reuse identical schema definitions without relaxing validation.
Budgets, cursors, authorization and audit events retain individual operation IDs.

The superseded 33-tool catalog occupied 49,650 compact JSON bytes. Protocol tests
limit the new all-domain readonly catalog to 30 KiB and the full 16-tool admin
catalog to 40 KiB; the full 17-tool admin catalog including Gadget is limited to
46 KiB. These are byte budgets, not token estimates: clients differ in
how tool schemas are injected into prompts. Components still allow clients to load
only the domains they need. The server does not depend on dynamic tool discovery
or a model-generated execution DSL.

The official MCP Go SDK remains the protocol layer. Structured outputs, tool
annotations and the current discover flow remain supported, alongside tested older
initialization revisions. Asynchronous operations use explicit status actions;
no extra task tool or long-lived mutation call is required.
