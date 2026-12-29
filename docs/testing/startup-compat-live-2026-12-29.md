# Live startup compatibility validation — 2026-12-29

Status: **COMPLETED**. The current startup/dependency implementation passed real
AKS, Kubernetes and Gadget validation in Australia East. All test-created cloud
resources and temporary role assignments were removed; the five preexisting
clusters remain present.

## Environment and execution

- Server source: `d52e98af32cafc6a30f28cd5b501f0e3ab5fe307`, built with Go 1.27.5.
  This follow-up changes documentation, a startup regression test and the
  standalone live client's startup-argument handling; production server code is
  unchanged from the tested source.
- Tested server SHA-256: `e86808ff6f70e670d9a225b09e28e2fa3d3797d9cb79b01a34dd6b508e80d23b`.
- Subscription: current authenticated `cetirun a`; region: `australiaeast`.
- Run: `20261229-015012`. Dedicated cluster `aks-mcp-compat-20261229-015012`;
  resource group `rg-aks-mcp-compat-20261229-015012`.
- Quota before creation: DASv5 28/160 vCPUs; total regional 36/170 vCPUs.
  One `Standard_D4as_v5` system node. Autoscaler tests fixed min/max at one and
  restored the original disabled state, retaining one node throughout.
- Kubernetes `v1.36.6`, Ubuntu 24.04.5 LTS, kernel
  `6.8.0-1077-azure`, amd64, containerd://2.3.7-6.
  Managed Entra and Azure Kubernetes RBAC enabled; local accounts disabled.
- Gadget extension `0.56.2-0`, pinned signed MCR gadget images `v0.56.2`.
  Image signature verification remained enabled.
- Official Go MCP SDK client over actual stdio, with 191 tool calls
  including polling and negative cases. 13 public tools had successful
  real-service calls. Native injection into an already-running Codex session was
  not part of this test.

Azure CLI and kubectl were used only for isolated resource-group/RBAC prerequisites,
a namespace-scoped ServiceAccount fixture, independent verification and final
resource-group cleanup. Cluster creation, application deployment/modification,
autoscaler changes, Gadget lifecycle/captures and resource deletion used MCP.
Existing clusters were only inventoried to verify preservation.

## Lifecycle and startup compatibility

| Scenario | Result and assertion |
| --- | --- |
| Default component discovery | PASS: 11/14/17 tools at readonly/readwrite/admin; no command passthrough tools. |
| Same-session create and deploy | PASS: MCP created AKS, established an automatic Entra connection, created a Namespace/Deployment, observed ready=1 and read the unique application log marker. Same client/server session and unchanged config; no kubeconfig was generated. |
| Azure writes | PASS: autoscaler preview left the pool unchanged; real enable/disable completed through MCP polling and independent Azure reads confirmed both states. |
| No-config local startup | PASS: current context discovered as `default`, no Azure binding, all namespaces authorized by default; actual reads/logs in non-default namespace `app`. |
| Kubernetes without Azure access | PASS: a dedicated ServiceAccount with namespace-only read/log and Deployment update rights performed real reads and scaling. Server Azure credential configuration was intentionally invalid. |
| Legacy environment | PASS: `USE_LEGACY_TOOLS=true`, `false`, and empty all started and served real Kubernetes calls. |
| Legacy startup flags | PASS: stdio, access level, timeout 600, namespace filters and default ARM ID worked through the subprocess launch path. |
| Write preview and replay | PASS: scaling preview preserved one replica; execution reached two replicas; same UUID returned the same operation, and changed parameters conflicted. Workload restored to one replica. |
| Namespace narrowing across restart | PASS: all namespaces to anchored `a.*` retained authorized replay and history; omitted/default namespace outside the pattern was rejected. |
| Namespace revocation | PASS: narrowing to `default` rejected replay of the `app` mutation with `operation_conflict` and excluded it from history. |
| JSON authority | PASS: ambient current context/ARM environment did not add targets; an empty namespace flag did not widen JSON scope. CLI patterns narrowed the configured literal scope. |
| Component precedence | PASS: explicit empty CLI selection overrode JSON `kubernetes` and exposed all readonly tools. |
| ARM aliases and precedence | PASS: explicit ARM flag overrode the environment ID; independent `aks` and `default` aliases both connected to the real cluster. Environment fallback without local kubeconfig retained the `aks` alias. |
| Azure-only component selection | PASS: a malformed kubeconfig did not block `--enabled-components aks`; real AKS inspection succeeded. |
| Bootstrap Gadget behavior | PASS: default no-config components captured ten real DNS records. Admin access alone still could not enable node IO without explicit target opt-in. |
| Removed inputs | PASS: old component names returned valid-value guidance; removed tool names and arbitrary `args` were rejected. |
| Durable configured history | PASS: after restart, history remained available and replay of the completed cluster-create UUID returned the original operation without another create. |
| Deletion preconditions | PASS: wrong UID rejected workload deletion; correct UID/resourceVersion deleted the workload. |

## Real diagnostics

Successful reads covered AKS cluster/node-pool inspection, network/compute
projection, diagnostic settings, Resource Health, Advisor, detector discovery and
a detector report, Kubernetes events/Pod metrics, Azure metric namespaces and
27 metric definitions. The node VMSS CPU query returned 5
real data points. The new cluster's platform CPU query returned an empty result;
empty Resource Health/Advisor/settings responses were recorded as valid empty
responses, without claiming nonempty telemetry.

Successful public tools: `aks_admin`, `aks_advisor`, `aks_detectors`, `aks_inspect`, `aks_metrics`, `aks_modify`, `aks_monitor`, `aks_targets`, `inspektor_gadget_observability`, `k8s_admin`, `k8s_inspect`, `k8s_logs`, `k8s_modify`.

This rerun did not recreate Fleet, ingest Application Insights/control-plane logs,
or repeat cluster upgrades and stop/start. Earlier dated reports retain evidence
for those scenarios; this report does not extend that evidence to the current
binary. Default catalog discovery covered all seven components.

## Gadget capture and lifecycle results

Every capture returned nonempty records with expected type-specific fields.
Workload records matched namespace, pod and container; all records matched the
selected node. Node IO used explicit target opt-in and admin access. Public output
excluded command arguments, environment, pod labels and packet payloads.

| Gadget | Result | Records | Result cap reached (`partial`) |
| --- | --- | ---: | --- |
| `observe_system_calls` | PASS | 100 | Yes |
| `observe_dns` | PASS | 40 | No |
| `observe_tcp` | PASS | 29 | No |
| `observe_file_open` | PASS | 100 | Yes |
| `observe_process_execution` | PASS | 44 | No |
| `observe_signal` | PASS | 10 | No |
| `top_file` | PASS | 100 | Yes |
| `top_tcp` | PASS | 18 | No |
| `top_blockio` | PASS | 21 | No |
| `profile_blockio` | PASS | 10 | No |
| `tcpdump` | PASS | 40 | No |

The eleven-type matrix returned **512 records**.
Additional checks passed deploy/undeploy previews, installation/removal,
background start, live results/list, start/stop replay, stable stopped snapshots,
a three-record cap, nonmatching-label isolation, unknown-session rejection and
rejection of replacement deployment. The no-config bootstrap capture is counted
separately from this matrix.

## Initial failures and resolution

- A Python fixture method used `name` for its tool selector, conflicting with the
  resource's `name` parameter. It failed before sending the request. Renaming the
  fixture parameter allowed deployment to continue in the original MCP session.
- The first no-config Kubernetes read returned `upstream_unavailable`. Independent
  reads using both fixture identities succeeded; the unchanged binary and
  kubeconfig subsequently passed all legacy-environment variants, real writes
  and the remaining startup matrix. The initial request failure did not recur;
  its underlying cause was not established. No mutation was retried because of it.
- The revocation fixture initially expected `scope_denied`; durable replay
  correctly returned `operation_conflict` for an existing UUID after authority
  changed. The assertion was corrected, and both replay rejection and history
  filtering passed. Server behavior was unchanged.

Initial attempts remain in the private journal and are not counted as passing
attempts. No production server code change was required by this run.

## Local checks and cleanup

Full UT, race tests, vet, lint (zero issues), Gosec (zero issues), govulncheck
(no vulnerabilities), and Linux/Windows builds passed. The new regression test
covers Azure-only startup skipping malformed local kubeconfig while Kubernetes
startup rejects it. The standalone SDK client now accepts optional JSON plus
operator-selected server flags after `--`, enabling real no-config E2E.

MCP removed the Gadget extension, Deployment, Namespace and AKS cluster. Cluster
inspection returned `not_found`. Azure independently confirmed the test resource
group, managed-node group and temporary RG-scoped role assignment absent.
All five preexisting clusters remain present. Temporary kubeconfig/token files
were removed after verification. No real credentials or Chinese reports were
added to the repository. An independent scan found the fixture bearer token and
six private polling references absent from MCP responses and server logs.

Private timestamped calls, assertions, drivers, logs and cleanup proof are under
`~/.cache/aks-mcp/live/20261229-startup-compat/`; this directory is outside the
repository. Key files are `calls.jsonl`, `results.jsonl`, `capture-results.json`
and `cleanup-verified.json`.
