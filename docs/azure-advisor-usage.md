# Azure Advisor diagnostics

The default component selection includes `advisor`. To select only Advisor, use
`--enabled-components advisor` or JSON `enabled_components: ["advisor"]`. Call `aks_targets` with
`kind=cluster` to select a configured alias, then call `aks_advisor` with
`action=recommendations_list` or `action=report_get`. Both are read-only and accept
optional category and impact filters. Reports never apply recommendations. The
selected target must have an Azure resource binding.
Advisor requires the Azure identity permissions needed by its API.

See the [current tool catalog](design/scoped-management.md) for actions, parameters
and limits. The [historical diagnostic baseline](design/aks-mcp-vnext.md) retains
the underlying DTO descriptions.
