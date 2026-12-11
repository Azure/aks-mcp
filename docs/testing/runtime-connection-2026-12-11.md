# Runtime AKS connection validation — 2026-12-11

Status: **COMPLETED**. The corrected server created an AKS cluster, deployed an
approved application, verified it was running, read its logs, and deleted the
application and cluster in **one continuous MCP session**. No kubeconfig update,
credential export, kubelogin execution or MCP restart was needed for that flow.

## Environment

- Source commit: `9518010`.
- Run: `20261211T021550Z`; subscription: `cetirun test`.
- Region: `australiaeast`; Kubernetes `1.36.6`; one `Standard_D4as_v5` system node.
- Managed Microsoft Entra integration and Azure Kubernetes RBAC enabled; local
  cluster accounts disabled. Authentication used the server's existing Azure CLI
  identity through DefaultAzureCredential, including the fixed AKS token audience.
- Before server startup, Azure CLI created the isolated resource group and granted
  the current identity Kubernetes RBAC Writer at that group's scope. This was test
  setup; the MCP server never grants roles automatically. Existing resources and
  their authorization were not modified.
- Official Go SDK client over real MCP stdio. Client PID `319582`
  remained unchanged throughout the successful flow. Startup configuration had no
  kube_context/kubeconfig; KUBECONFIG pointed to a nonexistent sentinel file.
- Configuration SHA-256 remained `12fe18f2e24cba6c749ca1728430f55ffce4b16807c2d6a16785bc3c08ed7c1d`. The sentinel file
  remained absent after the client/server exited.

## Live results

| Check | Result |
| --- | --- |
| Target advertises automatic Kubernetes capability before creation | PASS |
| Kubernetes read before creation reports not ready, without permanent failure caching | PASS |
| Cluster creation reaches terminal success through MCP polling | PASS |
| Automatic Entra connection after creation, with local accounts disabled | PASS |
| Deployment dry-run resolves a connection without writing or consuming the mutation permit | PASS |
| Deployment creation and request-ID replay | PASS |
| Application reaches ready=1, desired=1 | PASS |
| Application logs contain the unique run marker | PASS |
| Deployment deletion with UID/resourceVersion preconditions | PASS |
| Cluster deletion reaches terminal success and cluster_get returns not_found | PASS |
| Same corrected MCP session; unchanged config; no kubeconfig generated | PASS |

## Correction discovered during live testing

The first implementation used the plural SDK method name in the REST path. Azure
returned HTTP 404 because the wire action is singular `listClusterUserCredential`.
The path and regression fixtures were corrected against the official Azure SDK.
The corrected binary first verified real Entra Kubernetes access to that initial
cluster, then deleted it through MCP. It subsequently repeated the complete
create/deploy/delete flow in one continuous corrected session. The failed initial
attempt is retained in the private journal and was not counted as a passing flow.

## Local validation

Uncached full UT, full race testing, go vet and golangci-lint passed with
`GOTOOLCHAIN=go1.25.8`; lint reported 0 issues. After correcting the wire path, full
UT/vet/lint and race tests for the affected connection/server packages passed again.

Regression coverage includes pre-creation failure recovery, same-session creation
and deployment, deletion/recreation with a different endpoint, concurrent calls,
dry-run/replay, authorization before connection retrieval, request budgets,
static-context/disabled-mode behavior, bounded responses, endpoint binding,
TLS hostname verification, no redirect, no returned plugin execution, file-reference
and impersonation rejection, safe errors, and credential non-disclosure. Embedded
user-certificate authentication is covered locally; this live run used Entra.

## Cleanup and evidence

Both generations of the AKS cluster were deleted through MCP. Azure CLI then
removed the test parent resource group. At `2026-12-11T02:40:03.721142+00:00`, both groups
and the temporary group-scoped role assignment were confirmed absent:

- `rg-aks-mcp-connect-20261211-021550`
- `rg-aks-mcp-connect-nodes-20261211-021550`

A final scan of 4 private polling references found none in the recorded
MCP calls, server diagnostics or report. No Kubernetes credential material was
written to these artifacts. Private evidence is retained under
`~/.cache/aks-mcp/live/20261211-runtime-connection/`, including calls, execution
journal, test driver, unchanged startup config and the private operation ledger.

This validates the AKS create-to-deploy flow for configured targets and approved
profiles. Fleet hub connection setup remains unchanged. Native injection into the
already-running Codex session was not part of this test.
