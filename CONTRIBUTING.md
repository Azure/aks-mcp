# Contributing to AKS-MCP

Read [the design and tool contract](docs/design/scoped-management.md) before changing a
capability. The supported runtime is a local, single-user, stdio service for scoped
diagnostics and management.

## Build and validate

Use the Go version declared in go.mod or a newer supported version.

```sh
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/aks-mcp
make security
```

`make security` uses pinned Gosec and govulncheck versions and the same policy as CI.
Gosec checks source patterns; govulncheck checks reachable dependency and Go standard
library vulnerabilities against the Go vulnerability database. The target is also
included in `make check` and `make ci`. Investigate each finding; document any
false positive at the specific call site with its enforced trust boundary.
Do not exclude security rules globally to make a check pass.

Provider tests must inject credentials and fake API clients or local HTTP transports;
normal tests must not use a developer's real Azure or Kubernetes identity.

## Adding an operation

A new capability requires a reviewed operation ID, a toolset, typed input/output,
target and namespace policy, an execution budget, projected output, and provider-level
tests. Update the tool catalog and protocol tests together. Never add a generic CLI,
REST, query, manifest, or raw output escape hatch. Never use tool annotations or a
model-provided confirmation as an authorization decision.

Keep credential setup and complete SDK/client-go clients private to provider code.
Business services must depend on concrete diagnostic methods. Reject invalid inputs
before fetching data. Bind related resources and continuation state to the selected
target. SDK retries, pagination and fan-out share the operation budget.

## Logging and security

Log operation IDs, configured aliases, timing and outcome only. Do not log request
arguments, workload logs, queries, SDK bodies or credential material. Keep diagnostics
on stderr so stdout remains valid MCP traffic. See SECURITY.md for reporting guidance.

## Pull requests

Describe the concrete behavior change, compatibility effects and relevant validation.
Include tests of actual provider requests and denial paths, not just string classifiers.
