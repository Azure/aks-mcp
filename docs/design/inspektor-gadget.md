# Bounded Inspektor Gadget capability

This extends [scoped management](scoped-management.md) with one optional tool,
`inspektor_gadget_observability`. The [usage contract](../inspektor-gadget-usage.md)
lists every action, parameter and supported gadget. It supersedes the initial
vNext decision to remove Gadget entirely.

## Boundaries

- Both the `gadget` toolset and a target's `gadget` configuration must be enabled.
- The core catalog authorizes actions independently; readwrite allows capture
  lifecycle, while admin allows extension installation/removal. Node IO needs an
  additional target opt-in and effective admin access, including result retrieval.
- Callers cannot select images, endpoints, API versions, operator parameters or
  remote instance IDs. The code constructs fixed Kubernetes and ARM requests.
- Namespace scope is enforced when constructing KubeManager parameters and again
  on enriched event output. Unproven scope fails closed. Node IO is explicitly
  cluster-scoped, with a required selected node.

## Providers

The ARM provider addresses only the `Microsoft.KubernetesConfiguration/extensions/`
`inspektor-gadget` child of the configured AKS resource. It uses fixed extension
identity, preview release train and configured runtime namespace. It reads the
parent's location through the fixed managed cluster API. Polling uses a private,
resource-bound reference, never a tool-supplied URL; delete completes only when the
extension is absent. There are no automatic mutation retries or redirects.

The collector obtains a fresh Kubernetes rest.Config per capture. Preparation
reads the workload pod (when supplied) and ready Gadget pods. Streaming uses a
context-bound SPDY port-forward to the selected pod's fixed Gadget port. It does
not create a local listener, execute a command or expose Kubernetes credentials.
Only generated Gadget gRPC APIs and datasource decoding are used from the SDK;
the generic runtime/CLI operator pipeline is not embedded in the MCP server.

## Durable dispatch and sessions

Capture intent uses the existing private operation ledger. A narrow
`core.DispatchGadget` consumes the one dispatch permit for run/start/stop; transport
setup consumes the original request budget separately. Preparation is read-only.
The local worker starts only after durable dispatch. A replay returns the original
session ID, including after process restart when the result buffer no longer exists.

`start` detaches from the tool request cancellation while preserving its budget,
then bounds the total worker lifetime to the observation duration (at most five
minutes), plus a 20-second startup and 10-second final-result allowance. This
accommodates image verification and stop-time syscall/histogram batches. Deadline
expiry is reported as a failed capture, including when the collector deadline
fires before the service deadline. It remains owned by the server lifecycle.
`run` also cancels when its caller stops. Sessions are bound to target and immutable
capture scope. Local stop, TTL, result caps and service shutdown close transport
resources; stop and shutdown wait for worker cleanup. Remote detached instances and
attach operations are deliberately absent because their timeout/ownership behavior
does not meet these guarantees.

Results are projected into a fixed field set. Command arguments, syscall parameter
contents, arbitrary nested objects and packet payload are excluded. Packet headers
are decoded locally; numeric histogram buckets are bounded. Remote errors and logs
are not returned verbatim. Failed captures report safe state and partial evidence.

## Validation

Tests exercise action schemas and access-filtered discovery, default opt-out,
configuration copying, single durable dispatch, replay and restart, scoped result
projection, cancellation and shutdown, and the fixed extension request lifecycle.
Transport and datasource tests use local protocol fixtures; they do not require
Azure credentials. Real AKS verification is tracked separately from unit tests.
