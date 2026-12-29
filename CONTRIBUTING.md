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

## Releases and provenance

The `Release binaries` workflow builds Linux, macOS, and Windows binaries for
amd64 and arm64. Every action is pinned to a full commit SHA. Builds run without
signing or release-write permissions; separate jobs attest the six binaries,
verify their signatures and source identity, and then publish them.

Release assets include the existing `aks-mcp-<os>-<arch>` binary names (with
`.exe` on Windows), `SHA256SUMS`, and `attestation.json`. These are GitHub artifact
attestations using the SLSA provenance v1 predicate. They replace the legacy
SLSA Go builder and its per-binary `.intoto.jsonl` files; this workflow does not
claim the old builder's SLSA Build Level 3 isolation guarantee.

Before merging release-workflow changes, run a manual validation on the branch:

```sh
gh workflow run go-ossf-slsa3-publish.yml --ref YOUR_BRANCH -f publish=false
```

This builds and attests the exact workflow commit and saves a `release-assets`
workflow artifact without modifying a GitHub release. Pull requests that change
the workflow, Makefile, or Go dependencies also exercise all six release builds,
without signing credentials.

After merging, push a new version tag such as `v0.0.24` to publish automatically.
A manual publishing run must select a version tag containing the updated workflow
and set `publish=true`. The workflow creates the release if needed or fills an
existing empty release; it refuses to overwrite existing assets. Inspect partial
uploads before retrying rather than replacing already published artifacts.

An old tag such as `v0.0.23` still contains the old workflow. Rerunning that release
cannot pick up the fix. Do not move a published tag or build old-tag source from a
newer workflow ref while claiming that the standard attestation belongs to the
old commit. Use a new patch tag so the workflow ref, built source, and signed
source identity agree.

Verify a downloaded binary using a current GitHub CLI, the release tag, and the
published bundle (substitute the binary name and tag as appropriate):

```sh
gh attestation verify aks-mcp-linux-amd64 \
  --repo Azure/aks-mcp \
  --bundle attestation.json \
  --source-ref refs/tags/v0.0.24 \
  --signer-workflow Azure/aks-mcp/.github/workflows/go-ossf-slsa3-publish.yml \
  --deny-self-hosted-runners
```

For stricter verification, also pass `--source-digest` with the expected full
commit SHA. When all six binaries are downloaded, check the complete inventory
with `sha256sum --check SHA256SUMS`.
