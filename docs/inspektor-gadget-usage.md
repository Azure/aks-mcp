# Inspektor Gadget migration

Inspektor Gadget deployment, removal and privileged collection are not part of the
read-only vNext release. There is no flag or confirmation parameter that restores
these operations. Existing installations are not changed by AKS-MCP.

Use the [supported diagnostic tools](design/aks-mcp-vnext.md) for scoped status, events,
metrics and logs. Privileged observation requires a separate capability design.
