# AKS-MCP vNext: Design and Tool Contract

> **Historical baseline:** The [scoped management design](scoped-management.md) supersedes
> the public tool names, tool counts, startup contract, output schema advertisement,
> and readonly-only access model below. Read-operation parameters and result DTO
> descriptions remain applicable only through the current tool/action mapping.

Status: historical baseline (superseded). The current release is local, single-user,
stdio-only and supports readonly, readwrite, and admin access. See the
[README migration guide](../../README.md#migrating-from-the-command-based-release)
for retained startup flags and breaking tool-contract changes.

## Goals and architecture

This historical design proposed replacing general-purpose command execution with
33 reviewed tools. It is superseded by compact grouped tools and seven selectable
components: `aks`, `kubernetes`, `monitor`, `advisor`, `detectors`, `fleet`, and
`gadget`. Use `enabled_components` in JSON or `--enabled-components` on the CLI;
omitted or empty JSON selection means all seven.

The layers are MCP typed adapters, an operation catalog and policy, diagnostic services,
and private providers. Providers use Azure SDK/client-go or fixed service APIs. Business
code cannot select arbitrary executables, CLI flags, API destinations, or credentials.

Use the official MCP Go SDK v1.9.1. Support protocol 2026-07-28 and the SDK's older
revisions, with tests for 2025-11-25 and 2025-06-18. Typed input/output schemas, stable
listing, structured results, cancellation, and compatible text output are required.
The SDK handles modern `server/discover` and per-request protocol metadata, with legacy `initialize` negotiation for older clients. Discovery/list metadata is private-cacheable for five minutes. Annotations are hints, not authorization. Tasks, Skills, HTTP hosting, Roots, Sampling,
and protocol Logging are not added. Operational logging uses stderr; OTLP is opt-in.

There is no generic command, args, query, manifest, raw response, REST, or credentials
tool. Write operations, pod exec/cp, remote shells, privileged IG collection, and
Helm/Cilium/Hubble wrappers are absent. They cannot be enabled by a legacy flag.

## Target configuration and authentication

Configured targets are immutable aliases declared in trusted JSON passed with
`--config`; see [the configuration example](../../examples/diagnostics.json).
Without `--config`, enabling `kubernetes` or `gadget` pins the current local
kubeconfig context as `default`,
and an optional ARM resource flag creates a separate `aks` alias. No Azure calls,
login, CLI execution, or inventory discovery occur during startup. This zero-config
startup path and its namespace policy supersede the assumptions in this document.

- A cluster binds an AKS resource ID (optional with an explicit local kubeconfig
  context; see [the current connection design](scoped-management.md#runtime-aks-connections)), namespace
  policy, and permitted related resources. Azure-only targets are valid.
- A Fleet binds its ARM resource ID and optional hub context. Placement queries require
  that hub and explicit cluster-scoped permission.
- An application binds an Application Insights resource, a cluster alias, and a
  non-empty set of allowed role names.
- Subscription aliases filter configured targets. Listing does not discover every
  resource the process identity can access.

The operator owns kubeconfig and authentication plugins. Azure SDK credentials may
use the operator's existing `az login`; no tool executes business CLI commands, logs
in, changes account/context, or exports credentials. Tools cannot supply IDs, contexts,
URLs, certificates, tokens, file paths, or API versions to override configured targets.
Azure/Kubernetes RBAC remains the underlying authorization boundary; the service is
not a workstation sandbox. Configuration changes require restarting the process.

Configured namespace policy is explicit: use `allow_all_namespaces`, anchored
`namespace_patterns`, or concrete `namespaces`; every tool namespace is validated.
No-config `--allow-namespaces` may be empty (all namespaces), a list, or anchored
patterns. Cluster-scoped reads are enabled for no-config targets to preserve
node reads. Workload Gadget captures always select one concrete namespace; node IO
requires separate explicit authorization. Every call checks target
and namespace policy before reading resources.

## Shared inputs and results

All inputs are typed JSON objects. Unknown properties are rejected recursively.
A field shown as required below must be supplied. Optional fields are omitted, not
encoded inside a JSON string. Invalid explicit values are errors.

Common parameter groups expand to top-level fields:

| Group | Parameters |
|---|---|
| P | `page_size`: integer, default 100, range 1..1000; `cursor`: optional string |
| T | `start_time`, `end_time`: optional RFC3339 timestamps |
| R | `max_records`: integer, default 100, range 1..1000 |
| M | `metric_target`: `cluster` (default) or `nodepool_vmss`; `node_pool`: required only for `nodepool_vmss` |

For T, resolve the end to request time and start to one hour before end when absent.
Require start < end <= now and a maximum 24-hour interval, including when end was
omitted. Service retention limits additionally apply.

Cursors are opaque server-issued identifiers bound to the operation, target and
normalized filters, expiring after five minutes. They never accept an arbitrary next
URL. Restart invalidates cursors. Repeat the same filters when requesting the next page. Cursors are consumed once; a successful continuation rotates the token. Pages may contain fewer items than `page_size` to respect the response byte budget.

Each call is limited to 60 seconds, 20 provider requests including retries, four
concurrent requests, and a 1 MiB serialized response including text fallback. Operators
can lower the timeout. Cancellation reaches provider calls. Budget truncation and
partial provider failures are explicit; normal pagination alone is not a partial failure. Inventories collect at most 1,000 records within the request budget and mark remaining upstream data as partial. Provider responses are capped at 4 MiB; an oversized upstream response fails with `budget_exceeded` before parsing. Narrow the query when that limit is reached.

Namespace defaults to the target default. `namespaces` is a non-empty array of at most
16 permitted namespaces; omission selects only the default namespace. There is no
wildcard or all-namespaces argument. Cluster-scoped requests reject namespace arguments.

`labels` is at most 16 `{ "key": "app", "value": "checkout" }` equality pairs,
combined with AND. Validate Kubernetes label syntax; reject duplicate keys. No raw
label or field selector language is accepted.

Results use `Result<T> = {data:T, partial:boolean, warnings:[{code,message}], fetched_at}`.
Lists use `data:{items:[T],next_cursor?}`. Each tool's T is a concrete diagnostic DTO,
not an unfiltered provider object. No raw manifest, environment values, configuration
payload, arbitrary annotations, command arguments, or credential fields are emitted.

Errors have stable safe codes such as `invalid_argument`, `target_not_configured`,
`scope_denied`, `capability_unavailable`, `not_found`, `container_required`,
`diagnostic_setting_required`, `cursor_invalid`, `cursor_expired`, `upstream_forbidden`,
`upstream_unavailable`, `rate_limited`, and `deadline_exceeded`.
Raw provider error bodies are not returned. Audit/traces contain operation, configured
target alias, duration and outcome, never query/log/request/response bodies or tokens.

## Complete tool catalog

### AKS (default, six tools)

| Tool | Required | Optional | Result |
|---|---|---|---|
| `aks_targets_list` | None | `subscription`: alias; P | Configured target aliases, identity, capabilities and scope |
| `aks_cluster_get` | `cluster`: alias | None | Cluster configuration and provisioning status |
| `aks_nodepools_list` | `cluster` | P | Node pool summaries |
| `aks_nodepool_get` | `cluster`, `node_pool`: string | None | Node pool configuration and status |
| `aks_network_get` | `cluster` | `resource_type`: enum, default `all`; P | Associated network resource projections |
| `aks_nodepool_compute_get` | `cluster`, `node_pool` | `include_instances`: boolean=false; P | Associated VMSS configuration and optional instance status |

Network types: `all`, `vnet`, `subnet`, `nsg`, `route_table`, `load_balancer`,
`private_endpoint`. IDs are derived from the target cluster, not supplied by the caller.
The compute tool never runs commands. Target listing exposes available application
aliases and local `kube_context` names, but not kubeconfig contents, filesystem paths,
or credentials. Callers use the returned target `alias` as `cluster`; context names
and ARM IDs identify targets for selection but are not tool selectors.

### Kubernetes (default, five tools)

| Tool | Required | Optional | Result |
|---|---|---|---|
| `k8s_resources_list` | `cluster`, `kind`: ResourceKind | `namespaces`: string array; `labels`: equality pairs; P | Diagnostic resource summaries |
| `k8s_resource_get` | `cluster`, `kind`, `name`: string | `namespace`: string | Diagnostic view of one resource |
| `k8s_events_list` | `cluster` | `namespace`; `involved_object`: {kind,name}; `event_type`: Normal/Warning; T; P | Events |
| `k8s_pod_logs_get` | `cluster`, `pod`: string | `namespace`, `container`: string; `previous`: boolean=false; `since_time`: RFC3339; `tail_lines`: integer=500, 1..2000 | Bounded container log text |
| `k8s_metrics_get` | `cluster`, `resource`: pod/node | `namespace`, `name`: string; P | Current CPU/memory usage |

Namespaced ResourceKind: `pod`, `deployment`, `statefulset`, `daemonset`, `replicaset`,
`job`, `cronjob`, `service`, `endpointslice`, `ingress`, `persistentvolumeclaim`.
Cluster-scoped: `node`, `namespace`, `persistentvolume`.

A container may be omitted only when there is one regular container. An explicit
container must belong to the pod. No follow mode or shell filters. `since_time` cannot
be in the future. Node metrics require cluster-scoped permission. Missing Metrics API
returns capability_unavailable rather than invoking a CLI. Output is a projection of
status, conditions, replica counts, image references, resource quantities and related
identifiers, not a raw Kubernetes object.

### Monitor (default, seven tools)

| Tool | Required | Optional | Result |
|---|---|---|---|
| `aks_metric_namespaces_list` | `cluster` | M; P | Metric namespaces |
| `aks_metric_definitions_list` | `cluster`, `metric_namespace`: string | M; P | Metric definitions |
| `aks_metrics_get` | `cluster`, `metric_namespace`, `metric_names`: string array | M; T; `aggregations`: enum array=[Average]; `interval`: enum=PT5M; `dimensions`: DimensionMatch array; `max_series`: integer=20, 1..100 | Resource-labelled metric series |
| `aks_resource_health_events_list` | `cluster` | T; `health_status`: enum; P | ResourceHealth activity events |
| `aks_diagnostic_settings_list` | `cluster` | P | Diagnostic categories and destinations |
| `aks_control_plane_logs_get` | `cluster`, `category`: enum | T; R; `level`: info/warning/error; `diagnostic_setting`: string | Projected control-plane records |
| `aks_app_telemetry_get` | `cluster`, `application`: alias, `template`: enum | T; R; `role_name`, `operation_id`: string; `success`: boolean; `minimum_severity`: integer 0..4 | Projected application records |

Metric names: 1..10. Aggregations: non-empty subset of Average, Minimum, Maximum, Total,
Count. Intervals: PT1M, PT5M, PT15M, PT30M, PT1H. Up to eight DimensionMatch entries,
each `{name:string,values:string[1..10]}`; OR within a dimension, AND across dimensions.
Dimension names use the bounded identifier grammar `[A-Za-z0-9][A-Za-z0-9._-]{0,127}`; values are escaped by the provider. Metric discovery is optional, not a mandatory call.
Health statuses: Available, Unavailable, Degraded, Unknown. Preserve activity-event
semantics rather than replacing them with current-health-only data.

Control-plane categories: kube-apiserver, kube-audit, kube-audit-admin,
kube-controller-manager, kube-scheduler, cluster-autoscaler, cloud-controller-manager,
guard, csi-azuredisk-controller, csi-azurefile-controller, csi-snapshot-controller,
fleet-member-agent, fleet-member-net-controller-manager, fleet-mcs-controller-manager.
Resolve destinations from that cluster's diagnostic settings. If multiple settings match,
require `diagnostic_setting`. Always include the cluster resource predicate. Audit
categories reject `level`. Unsupported table/category combinations fail explicitly.

Application templates and allowed filters:

| Template | Filters | Projection |
|---|---|---|
| requests | role_name, operation_id, success | timestamp, name, result code, duration, success, role, operation ID |
| dependencies | role_name, operation_id, success | timestamp, dependency name/type, duration, success, result code, role, operation ID |
| exceptions | role_name, operation_id | timestamp, exception type/message, role, operation ID |
| traces | role_name, operation_id, minimum_severity | timestamp, severity, message, role, operation ID |

Reject template-inapplicable parameters. Always constrain application roles to the
configured set. Sort descending by time and bound records. No arbitrary KQL, custom
dimensions, request bodies, URL query strings, or dependency command text.

### Advisor (optional, two tools)

| Tool | Required | Optional | Result |
|---|---|---|---|
| `aks_advisor_recommendations_list` | `cluster` | `category`: enum; `impact`: High/Medium/Low; P | Recommendations |
| `aks_advisor_report_get` | `cluster` | `category`; `impact`; R | Summary and recommendations |

Categories: Cost, HighAvailability, Performance, Security. Reports do not execute actions.
Counts and savings derived from incomplete data are explicitly partial.

### Detectors (optional, three tools)

| Tool | Required | Optional | Result |
|---|---|---|---|
| `aks_detectors_list` | `cluster` | `category`: enum; P | Available detector metadata |
| `aks_detector_report_get` | `cluster`, `detector`: string | T; R | One bounded report |
| `aks_detector_category_report_get` | `cluster`, `category` | T; R; `max_detectors`: integer=5, 1..10 | Bounded category report with per-detector outcomes |

Categories: Best Practices; Cluster and Control Plane Availability and Performance;
Connectivity Issues; Create/Upgrade/Delete and Scale; Deprecations; Identity and
Security; Node Health; Storage. Detector IDs must be available for the selected cluster.
Periods must be within 30 days. Category reports use deterministic ID order, at most
two concurrent evaluations, a shared deadline, and a shared record limit. Completed,
failed and skipped detectors are distinguished; no background follow-up is started.

### Fleet (optional, ten tools)

| Tool | Required | Optional | Result |
|---|---|---|---|
| `aks_fleets_list` | None | `subscription`: alias; P | Configured Fleet targets |
| `aks_fleet_get` | `fleet`: alias | None | Fleet state |
| `aks_fleet_members_list` | `fleet` | P | Members |
| `aks_fleet_member_get` | `fleet`, `member`: string | None | Member state |
| `aks_fleet_update_runs_list` | `fleet` | P | Update runs |
| `aks_fleet_update_run_get` | `fleet`, `update_run`: string | None | Update progress |
| `aks_fleet_update_strategies_list` | `fleet` | P | Strategies |
| `aks_fleet_update_strategy_get` | `fleet`, `update_strategy`: string | None | Strategy |
| `aks_fleet_placements_list` | `fleet` | `labels`: equality pairs; P | Placement status |
| `aks_fleet_placement_get` | `fleet`, `placement`: string | None | One placement |

Placement operations use only the fixed ClusterResourcePlacement GVR on the configured
hub. Missing hub/CRD support fails explicitly. No membership mutations, rollout changes,
placement apply, or credential retrieval.

## Migration and acceptance

This section is retained as historical acceptance context. The current release
retains the bounded profiles and provider checks, but uses the startup and grouped
tool contract in `scoped-management.md`; details below that mention only readonly
access, the 33-tool catalog, or legacy startup flags are superseded.

The new release ships one implementation. Remove call_az, call_kubectl, legacy args
interfaces, CLI executors/classifiers, and obsolete dependencies. `USE_LEGACY_TOOLS`
is ignored for compatibility. Creation/image profiles and target configuration remain
required where lifecycle operations need them; arbitrary commands, manifests,
Helm/Cilium/Hubble, and dynamic targets remain unavailable.
Retain domain validation, replacing command-language validation with input and scope
checks. All three access levels remain: `readonly` is the default, `readwrite`
enables fixed modifications, and `admin` enables reviewed lifecycle actions.
None restores arbitrary commands.
Update built-in prompts to use aliases and reviewed tools, never CLI fallbacks.

Acceptance includes exact tool counts/schemas; unknown-field rejection; provider-level
method/path/namespace tests; target/application/hub binding; cursor integrity; omitted
end-time range validation; query escaping; no raw-object/credential output; bounded
logs/detector fan-out; cancellation; protocol interoperability; and no business CLI
execution. Tests use injected credentials and fake API transports. Architecture tests
forbid reintroducing command dependencies or exposing complete provider clients.

References: [official SDK](https://github.com/modelcontextprotocol/go-sdk/releases/tag/v1.9.1),
[typed handlers](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.1/docs/server.md),
[2026-07-28 changes](https://github.com/modelcontextprotocol/modelcontextprotocol/blob/main/docs/specification/2026-07-28/changelog.mdx).
