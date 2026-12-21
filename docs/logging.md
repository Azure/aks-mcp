# Operational logging

AKS-MCP writes JSON operation audit records to stderr. Stdout carries MCP messages only.
Records include the operation ID, configured target alias, elapsed time and outcome.
They do not contain raw tool arguments, resource objects, log bodies, queries or tokens.

Use `--log-level debug|info|warn|error` to select the local logging level. Optional
OpenTelemetry export is enabled with the trusted startup flag `--otlp-endpoint`.
No workload payloads are added to traces. Returned diagnostic data can itself contain
sensitive workload messages; namespace and target permissions apply to that data.

OTLP accepts `host:port` or an `https://host:port` URL with TLS. An explicit
`http://host:port` URL enables plaintext transport to the operator-selected collector.
No machine fingerprint or implicit Application Insights exporter is created.
