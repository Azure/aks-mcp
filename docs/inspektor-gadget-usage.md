# Inspektor Gadget

For explicit JSON configuration, enable the `gadget` component and configure `gadget` on each
permitted cluster; see [examples/gadget.json](../examples/gadget.json). This adds
one public tool, `inspektor_gadget_observability`. Other tool counts are unchanged.
Use `aks_targets` to discover aliases and select a target whose `gadget_enabled`
field is true. `catalog` returns the eleven supported capture types without expanding
the tools/list schema into eleven tools.
For no-config startup, bootstrap targets allow workload captures when the `gadget`
component is enabled, including the default all-components selection. Node observation requires
explicit target configuration (`allow_cluster_scoped` and
`gadget.allow_node_observation`); the bootstrap path cannot enable node IO by itself.
Use `inspektor_gadget_observability` with `action=operations_list` to find durable
Gadget operations after a restart, filtered by cluster and status. The result is a
summary; call `operation_status` with the returned operation ID for details. History
queries use the same exclusive ledger as mutation status, so a second management
client must close the first and keep the configured `state_dir`.

The process identity needs Azure permissions for extension management and
Kubernetes permission to list Gadget pods and create their `pods/portforward`
subresource. Selecting a workload pod also requires permission to read that pod.
Azure and Kubernetes RBAC remain authoritative. Kubernetes connections use the same
on-demand AKS connection as other tools, or the operator-configured local context.
No CLI process, credential export, kubeconfig rewrite or server restart is needed.

With a local `kube_context`, the cluster's `resource_id` may be omitted. Captures,
session access and capture operation status then use the existing Gadget runtime
without Azure management permissions. `is_deployed`, `deploy` and `undeploy` manage
the Azure extension and require an AKS resource binding and Azure permissions.
Enable `kubernetes` alongside `gadget` if Kubernetes inspection is also needed;
`aks_targets` remains available with either component.

## Actions and parameters

All calls use `action`. Parameters marked `?` are optional. Every write requires a
UUID `request_id`; `dry_run?` defaults to false and performs preflight without a
write or capture. Process access and the cluster's access ceiling both apply.

| Action | Minimum access | Parameters besides action |
| --- | --- | --- |
| `catalog` | readonly | none |
| `is_deployed` | readonly | `cluster` |
| `list_gadgets` | readonly | `cluster` |
| `get_results` | readonly | `cluster`, `session_id` |
| `operation_status` | readonly | `cluster`, `operation_id` |
| `run` | readwrite | capture parameters below, `request_id`, `dry_run?` |
| `start` | readwrite | capture parameters below, `request_id`, `dry_run?` |
| `stop` | readwrite | `cluster`, `session_id`, `request_id`, `dry_run?` |
| `deploy` | admin | `cluster`, `request_id`, `dry_run?` |
| `undeploy` | admin | `cluster`, `request_id`, `dry_run?` |

Capture parameters are `cluster`, `gadget_name`, `namespace?`, `pod?`, `container?`,
`node?`, `labels?`, `duration_seconds?`, and `max_records?`. Labels are at most 16
`{"key":"app","value":"checkout"}` equality matches. Container requires pod.
For workload captures, omitting namespace uses the configured default, which must
match target policy; specify a matching namespace if a pattern-only policy excludes
the default. These captures never observe all namespaces at once. Node-scoped IO
gadgets retain their separate explicit authorization and node-selection rules.

`run` waits for a capture (default 10 seconds, maximum 30).
`start` returns a session ID immediately (default 60 seconds, maximum 300).
The client allows a bounded additional 20 seconds for startup and 10 seconds for
final events and stream cleanup. `run` also remains subject to the server's
overall request deadline, including preflight; use `start` and `get_results` when
startup or final batch processing is slow. An exhausted deadline reports
`failed` with `capture_timeout`, never a successful empty capture.
`get_results` returns the current bounded snapshot. `list_gadgets` lists only
sessions owned by this MCP process, with records omitted. `stop` cancels the
session and waits for cleanup. `operation_status` reports durable mutation status;
use `get_results` for the capture's running/completed/stopped/failed state.

| gadget_name | Observation |
| --- | --- |
| `observe_dns` | DNS queries, responses and latency |
| `observe_tcp` | TCP connection events |
| `observe_file_open` | File open metadata |
| `observe_process_execution` | Process metadata; command arguments excluded |
| `observe_signal` | Process signals |
| `observe_system_calls` | System call metadata; argument contents excluded |
| `top_file` | File IO counters |
| `top_tcp` | TCP traffic counters |
| `tcpdump` | Packet header summary; packet payload excluded |
| `top_blockio` | Node block IO counters; kernel support required |
| `profile_blockio` | Node block IO latency histogram |

The two node-level gadgets require effective **admin**, `allow_cluster_scoped:true`,
and `gadget.allow_node_observation:true`. They require an explicit `node` and reject
namespace, pod, container and label filters because these cannot isolate node IO.

## Example workflow

```json
{"action":"deploy","cluster":"dev","request_id":"c89e9661-a1b5-4f36-a20c-57f559f242a2"}
```

Poll its `operation_id` with `operation_status`, then check runtime readiness before
capturing. `deploy` rejects an extension found during preflight. The provider does
not expose a documented conditional-create contract, so this check cannot exclude
a concurrent creation by another process or administrator.

`undeploy` requires all local captures to finish and blocks new captures while
removal is in progress. A confirmed rejection releases that block. If a dispatched
deletion has an uncertain outcome (`unknown`), the block remains for the lifetime
of this process; `operation_status` does not retry or reconcile an unknown write.
An operator must check the actual extension state before restarting the MCP
process to resume capture admission. The durable ledger still prevents replay of
the original deletion after restart.

```json
{"action":"start","cluster":"dev","gadget_name":"observe_dns","namespace":"app","pod":"checkout-abc","duration_seconds":60,"max_records":100,"request_id":"bfb5e6da-63c7-41b7-82d3-570e44df70de"}
```

Use the returned `mutation.session_id` for `get_results` and `stop`. Reusing the
same request ID returns the original mutation without starting another capture.
Use a new request ID only for a genuinely new operation.

## Bounds and migration

At most 16 captures run concurrently, each selecting at most four nodes. Specify a
pod or node for larger clusters. Each capture retains at most `max_records` (default
100, maximum 1000) and 256 KiB of projected events. Reaching a result limit stops the
capture and sets `partial`. Upstream streams have independent message/data budgets.
Top gadgets use a fixed one-second interval and at most 20 entries per update.

Completed results expire after ten minutes; a global 64-session retention cap can
evict older completed results sooner. Session IDs are local to this process and
become unavailable after restart. The durable mutation ledger prevents a restart
or replay from silently repeating a capture. Shutdown cancels and joins all workers.
A successful start mutation means the local capture was accepted; connection or
runtime errors subsequently appear in its capture state. `running` means accepted
and still progressing, `succeeded` means the provider API completed, and neither
means the observed workload is healthy.

Images come from fixed reviewed names under `mcr.microsoft.com/oss/v2/inspektor-gadget/gadget`, with an
operator-configured version tag (`v0.56.2` by default). No `latest` fallback exists.
These are the signed images supported by the Azure extension. The extension's
image signature verification remains enabled; GHCR images are not substituted.
The default image version was validated with extension `0.56.2-0`. Older tags,
including `v0.50.1`, can lack the Notation signatures required by that runtime,
even when legacy signature tags exist in the registry.
The extension is installed through a fixed ARM API using the preview release train;
its runtime version and the pinned gadget image version are separate settings.

Old arbitrary `filter_params`, CLI arguments, image/endpoint overrides, raw BPF
expressions, remote instance IDs and unbounded detached captures are not supported.
This version exposes common workload/label/node selection; old gadget-specific
free-form filters are not translated. Raw events are projected, and events whose
namespace, pod, container or label scope cannot be verified are discarded.

Operation recovery uses a conservative binding to the entire opted-in target policy.
Changing its namespace allowlist can make prior Gadget operations unavailable even
when the changed namespace was unrelated. This differs from the narrower binding
used for Kubernetes resource mutations. Capture data is still local to the process;
retaining the ledger does not preserve capture results after restart.
