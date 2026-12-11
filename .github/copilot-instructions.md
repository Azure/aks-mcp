# Repository development instructions

AKS-MCP is a local, single-user, read-only MCP diagnostics server. Follow
`docs/design/aks-mcp-vnext.md` for the reviewed tool and configuration contract.

- `cmd/aks-mcp` loads trusted startup settings and runs stdio.
- `internal/core` owns immutable target policy, typed registration, schemas,
  deadlines, provider budgets, output limits, audit records, and opaque cursors.
- `internal/azureops`, `internal/kubeops`, and `internal/diagnosticops` implement
  fixed operations with Azure APIs and client-go. Provider clients remain private.
- `internal/server` assembles the 33 tools and prompts with the official
  `github.com/modelcontextprotocol/go-sdk`. Default toolsets expose 18 tools.
- `internal/telemetry` provides explicit, optional OTLP tracing.

Do not reintroduce generic command/args, shell, URL, REST, KQL, manifest, credential
export, or write tools. Never add a hidden legacy implementation. Authentication
may use operator-controlled local credential plugins; tool inputs cannot choose
executables, contexts, endpoints, credentials, resource IDs, or API versions.

Adding a tool requires an explicit catalog/design update, typed input and projected
output, scope enforcement, bounded provider calls, and meaningful fake-API tests.
Keep stdout exclusively for MCP. Audit and tracing must not contain request/response
bodies, logs, query text, credentials, or raw provider errors.

Run `go test ./...`, `go test -race ./...`, `go vet ./...`, and
`go build ./cmd/aks-mcp`. Tests must use fake credentials and API transports without
contacting live Azure or Kubernetes resources.
