# Explicit live MCP client

This client connects to a real server using the official Go MCP SDK. It does not
provision infrastructure or call tools automatically. Ordinary unit tests never
run cloud operations.

```sh
go build -o /tmp/aks-mcp ./cmd/aks-mcp
go build -o /tmp/aks-mcp-live-client ./scripts/live-mcp-client
/tmp/aks-mcp-live-client --server /tmp/aks-mcp --config /private/live-config.json --access-level admin
```

Send one JSON command per stdin line; each stdout line is a matching response:

```json
{"id":"catalog","method":"tools/list"}
{"id":"targets","method":"tools/call","name":"aks_targets","arguments":{}}
{"id":"inspect","method":"tools/call","name":"aks_inspect","arguments":{"action":"cluster_get","cluster":"live"}}
```

Responses contain `id`, `result`, and an optional `error`. Inspect both the client
error and MCP `result.isError`. A mutation's `running` result only confirms
submission: poll its opaque operation ID and verify actual resource state before
declaring success. Never retry an `unknown` write blindly.

The client uses a 90-second deadline per command, paginates discovery, sends server
diagnostics to stderr, and closes its server connection on EOF. Keep credentials,
private polling references and kubeconfigs out of recorded evidence. Use an
isolated test resource group and startup configuration, and delete test resources
after validation. Do not run multiple server instances against one operation
ledger.
