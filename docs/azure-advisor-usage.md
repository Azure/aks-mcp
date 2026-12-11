# Azure Advisor diagnostics

Enable the `advisor` toolset along with the default toolsets. Select a configured
cluster alias with `aks_targets_list`, then use `aks_advisor_recommendations_list`
or `aks_advisor_report_get`. Both are read-only and accept optional category and impact
filters. Reports never apply recommendations.

See the [tool catalog](design/aks-mcp-vnext.md) for parameter types and limits.
