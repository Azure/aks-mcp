# Inspektor Gadget live validation — 2026-12-21

**Result: all eleven gadgets passed on a real AKS cluster after two fixes.**
The final matrix returned 498 projected records. Extension installation,
capture lifecycle, isolation, replay, timeout handling, uninstallation and cloud
cleanup were also verified. Initial failures and their fixes are retained below.

## Environment and execution

- Source baseline: `fcf9a02`; fixes are included with this report.
- The previous `cetirun test` tenant was expired (`AADSTS5000229`). This run used
  the currently authenticated `cetirun a` subscription in Australia East.
- Dedicated cluster `aks-mcp-gadget-20261221` in resource group
  `rg-aks-mcp-gadget-20261221`; one `Standard_D4as_v5` node.
- Preflight quota: DASv5 28/160 vCPUs; total regional 36/170 vCPUs.
- AKS v1.36.6, Ubuntu 24.04.5 LTS, Linux `6.8.0-1077-azure`, amd64,
  containerd `2.3.7-6`.
- Azure extension `0.56.2-0`, runtime image
  `mcr.microsoft.com/oss/v2/inspektor-gadget/inspektor-gadget:v0.56.2`.
- Final gadget images: the eleven reviewed names under
  `mcr.microsoft.com/oss/v2/inspektor-gadget/gadget`, pinned to `v0.56.2`.
  Runtime image signature verification remained enabled throughout.
- The server enabled `aks`, `kubernetes`, and `gadget`, exposing nine tools.
  Gadget adds one public tool with ten actions and eleven catalog entries.
- A freshly built server was driven through the official Go MCP SDK stdio client,
  exercising real MCP schemas and structured responses. Native tool injection
  into the already-running Codex session was not performed.
- Cluster creation, Kubernetes deployment, extension installation, captures,
  extension removal, workload removal and cluster deletion used MCP calls.
  Azure CLI was used for isolated resource-group/RBAC/provider prerequisites and
  independent read-only diagnostics. Diagnostics did not replace MCP captures.
- The initial MCP session created the managed-Entra cluster (local accounts
  disabled), connected to Kubernetes and deployed the workload without a
  kubeconfig file or server restart. Servers were subsequently restarted to load
  the fixes, and durable replay across restart was tested explicitly.

## Workload and capture assertions

An unprivileged `busybox:1.37.0` deployment in namespace `app` continuously ran
DNS lookups, an HTTP server/client on port 8080, file reads/writes, an 8 MiB
`dd` write with fsync, process execution, and SIGTERM delivery. Disk activity used
an `emptyDir` capped at 128 MiB. The workload had CPU/memory limits, dropped Linux
capabilities, and did not use host networking.

Workload captures selected the exact namespace, pod, container and `app=gadget-e2e`
label. Every returned workload record matched that scope. Node IO explicitly
selected the single node under admin access and the target's node-observation
opt-in. All records had the expected node identity.

The final matrix used ten-second observation requests and a 100-record limit.
A PASS requires nonempty records and gadget-specific fields, such as DNS names,
signals, syscall names, IO counters or packet addresses. The histogram also had
nonzero buckets. Command arguments, syscall parameters, environment, pod labels
and packet payloads were excluded from public output.

| Gadget | Result | Records | Result cap reached (`partial`) |
| --- | --- | ---: | --- |
| `observe_system_calls` | PASS | 100 | Yes |
| `observe_dns` | PASS | 40 | No |
| `observe_tcp` | PASS | 29 | No |
| `observe_file_open` | PASS | 100 | Yes |
| `observe_process_execution` | PASS | 31 | No |
| `observe_signal` | PASS | 10 | No |
| `top_file` | PASS | 100 | Yes |
| `top_tcp` | PASS | 20 | No |
| `top_blockio` | PASS | 18 | No |
| `profile_blockio` | PASS | 10 | No |
| `tcpdump` | PASS | 40 | No |

The three capped captures correctly stopped at 100 records; their results are
explicitly partial. Empty output was accepted only for the intentional
nonmatching-label isolation test.

## Lifecycle and isolation checks

All of these passed through the official MCP SDK:

- Catalog discovery, initially absent extension, deploy preview, real deployment,
  asynchronous operation polling, and installed version retrieval.
- Capture preview created no session. Background start returned immediately;
  polling retrieved live DNS records, while list returned session metadata only.
- Replayed start and stop requests returned the original operation/session IDs.
  Stopped snapshots remained stable, with no later events.
- A three-record limit produced exactly three records with `partial=true`.
- A nonmatching label yielded no records. A forbidden namespace, arbitrary args,
  unknown gadget, oversized duration/result limit, missing node, and mixed
  node/workload scope were rejected before dispatch.
- Readonly/readwrite process ceilings rejected forbidden capture or management
  actions; readwrite could not invoke admin-only node observation.
- Unknown session UUIDs were rejected. After server restart, replay returned the
  durable mutation and an expired-session warning without starting another capture.
- A real 30-second capture under a 15-second request budget returned
  `failed/capture_timeout` with an incomplete-result indication.
- Deploy rejected an already present extension at preflight. Undeploy rejected an
  active capture; after explicit stop, its preview left the extension installed.
  Real undeploy blocked new capture admission and completed only after absence.
  The test driver was corrected to recognize the durable `failed/conflict`
  mutation result for that rejection, in addition to MCP protocol errors.

## Failures found and fixed

### Signed gadget image compatibility

The original fixed GHCR `v0.50.1` images were rejected by the current Azure
extension's Notation signature verification. Moving only the registry to MCR
while retaining `v0.50.1` also failed: that tag lacked the required Notation
signature, despite legacy signature artifacts being present.

The catalog and collector now use the fixed official MCR repository and default
to the tested `v0.56.2` tag. No signature checks were disabled, and callers cannot
supply alternate image names or verification options. Regression tests reject
GHCR, arbitrary repositories/names and `latest` before cluster access.

References: [Azure extension configuration](https://learn.microsoft.com/en-us/azure/aks/inspektor-gadget-configure)
and [image verification troubleshooting](https://learn.microsoft.com/en-us/azure/aks/inspektor-gadget-troubleshoot#image-signature-verification-fails-when-running-gadgets).

### Final batches and deadline reporting

`traceloop` emits syscall batches at shutdown. The previous observation-duration
plus five-second lifetime could expire during initialization or final emission,
and the service could incorrectly report a completed empty capture. A direct
collector diagnostic of scoped output confirmed the event schema and projection
were correct; the missing data was a lifecycle timing problem.

Worker lifetime now has a bounded additional 20-second startup and 10-second
final-result allowance. The overall MCP request deadline remains authoritative.
Collector and service deadlines retain their identity and report
`failed/capture_timeout`; explicit stop and result-cap cancellation preserve their
separate semantics. Regression tests cover delayed final batches, deadline races,
request expiry and cancellation classification. The final MCP syscall test
returned 100 scoped syscall records.

Review also clarified that extension creation's existence check is best effort:
the provider has no documented conditional-create contract, so preflight cannot
exclude concurrent creation by a different process or administrator.

## Local verification

Passed after the final code changes with `GOTOOLCHAIN=go1.25.8`:

```text
go test -count=1 ./...
go test -race -count=1 -p 2 ./...
go vet ./...
go build ./cmd/aks-mcp
golangci-lint run --timeout=5m   # zero issues
```

A separate read-only review found no blocking issue in the scoped changes.
The existing Go SDK dependency remains `v0.50.1`: the used RunGadget protobuf,
datasource and JSON formatting contracts were checked against `v0.56.2`, and all
eleven actual capture types passed with that client code.

## Cleanup and limits

- Extension removal completed through MCP; an independent Kubernetes API read
  confirmed no Gadget runtime pods remained.
- Test deployment, namespace and cluster were deleted through MCP; subsequent
  cluster retrieval returned `not_found`.
- The temporary RG-scoped Kubernetes RBAC Cluster Admin assignment was removed
  and verified absent. Both test and managed-node resource groups were verified
  absent. The five preexisting clusters remained present and were not test targets.
- The KubernetesConfiguration provider remains registered as a shared subscription
  capability; there are no remaining test-created clusters, groups or roles.
- Validation covers this single-node Linux/amd64 environment and the versions
  above. Other kernels, multiple nodes and later extension versions need separate
  live validation. Ten-minute retention and 16-session/64-retained-session limits
  retain unit coverage; this run did not perform a live saturation or TTL soak.

Private, timestamped request/response evidence, test drivers and diagnostic logs
are retained under `~/.cache/aks-mcp/live/20261221-gadget/`, including
`calls.jsonl`, `capture-results.json`, `final-checks.log`, `cleanup-resume.log` and
`cleanup-verified.json`. Credentials are not stored in the repository.
