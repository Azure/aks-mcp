# Target discovery and agent guidance verification — 2026-12-29

This report covers the selector descriptions, local-context identity, missing-target
guidance and debugging workflow added after the startup compatibility live run.
Validation used the current source build, the official Go MCP SDK and local stdio.
Kubernetes reads used a loopback fixture API. Azure credential configuration was
intentionally invalid. No Azure resources or real Kubernetes clusters were accessed
by this follow-up run; the earlier [live report](startup-compat-live-2026-12-29.md)
remains separate evidence for the earlier implementation.

## Results

Eight standalone-client scenarios passed, with 26 MCP protocol requests in total:
eight `tools/list` requests and 18 tool calls, including five successful local API
reads. Five calls using a context name instead of a discovered alias were rejected
before contacting the fixture API.

| Scenario | Observed aliases | Result |
| --- | --- | --- |
| No kubeconfig current context or ARM binding | None | Successful empty discovery with operator setup guidance |
| Local current context only | `default` | Context identity returned; discovered alias successfully read a pod |
| ARM ID from environment, no local context | `aks` | ARM target discovered without Azure credentials |
| Local context plus ARM flag overriding environment | `aks`, `default` | Separate identities retained; flag selected the intended ARM resource |
| Azure component only, local context also present | `aks` | Local context not registered |
| Explicit JSON, readonly | `chosen`, `planned` | Ambient context/ARM values did not add aliases; approved profile discoverable |
| Explicit JSON, readwrite | `chosen`, `planned` | Same discovery and local read flow; correct access-level tool catalog |
| Explicit JSON, admin | `chosen`, `planned` | Same discovery and local read flow; correct access-level tool catalog |

The protocol regression suite also verifies paginated target identity, cluster and
Fleet empty results, filtered empty results, schema descriptions after reference
compaction, initialization instructions, and actionable unknown-alias errors without
echoing caller input. The existing no-config stdio regression now obtains the alias
from discovery before reading a resource, and rejects the context name as a selector.

## Tool catalog size

These are compact JSON tool-array byte counts, not token counts or complete JSON-RPC
message sizes. All components were enabled; tool counts and existing size limits
were retained.

| Access | Tools | Bytes |
| --- | ---: | ---: |
| readonly | 11 | 26,028 |
| readwrite | 14 | 34,720 |
| admin | 17 | 45,879 |

## Repository checks

- `go test -race ./...` passed.
- `go vet ./...` passed.
- Pinned golangci-lint v2.16.0 passed with zero issues.
- Formatting and `git diff --check` passed.

The standalone checks used `scripts/live-mcp-client` with an isolated fixture
kubeconfig and optional trusted JSON. Client responses and schema exports were kept
locally; fixture connection files and generated binaries are not repository artifacts.
The checked-in protocol and startup tests reproduce the discovery/error behaviors
without Azure authentication or live infrastructure.
