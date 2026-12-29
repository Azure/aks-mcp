# Repository development instructions

AKS-MCP is a local, single-user MCP server for bounded diagnostics and scoped
management. Follow `docs/design/scoped-management.md` for the current tool and
configuration contract; `docs/design/aks-mcp-vnext.md` is the historical read baseline.

- `cmd/aks-mcp` loads trusted startup settings and runs stdio.
- `internal/core` owns immutable target policy, typed registration, schemas,
  deadlines, provider budgets, output limits, audit records, and opaque cursors.
- `internal/azureops`, `internal/kubeops`, and `internal/diagnosticops` implement
  fixed operations with Azure APIs and client-go. Provider clients remain private.
- `internal/gadgetops` implements fixed Gadget captures and extension lifecycle.
- `internal/server` assembles grouped tools and prompts with the official
  `github.com/modelcontextprotocol/go-sdk`. All seven components are enabled by
  default, exposing 11/14/17 tools at readonly/readwrite/admin access. Select a
  smaller catalog with `--enabled-components` or JSON `enabled_components`.
- `internal/telemetry` provides explicit, optional OTLP tracing.

Do not reintroduce generic command/args, shell, URL, REST, KQL, manifest or credential
export tools. Writes require fixed actions, access/scope checks, approved profiles
where applicable, and durable mutation tracking. Never add a hidden legacy implementation. Authentication
may use operator-controlled local credential plugins; tool inputs cannot choose
executables, contexts, endpoints, credentials, resource IDs, or API versions.

Adding a tool requires an explicit catalog/design update, typed input and projected
output, scope enforcement, bounded provider calls, and meaningful fake-API tests.
Keep stdout exclusively for MCP. Audit and tracing must not contain request/response
bodies, logs, query text, credentials, or raw provider errors.

Run `go test ./...`, `go test -race ./...`, `go vet ./...`, and
`go build ./cmd/aks-mcp`. Tests must use fake credentials and API transports without
contacting live Azure or Kubernetes resources.
