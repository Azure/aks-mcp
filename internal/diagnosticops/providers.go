package diagnosticops

import (
	"context"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

func health(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i HealthInput) (HealthOutput, error) {
	out := HealthOutput{Items: []HealthEvent{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if _, e := i.Size(); e != nil {
		return out, e
	}
	t, e := target(rt, i.Cluster)
	if e != nil {
		return out, e
	}
	partial := false
	if i.Cursor == "" {
		start, end, e := i.Resolve()
		if e != nil {
			return out, e
		}
		// ResourceHealth events are Activity Log records, scoped to this cluster.
		filter := "eventTimestamp ge '" + start.Format(time.RFC3339) + "' and eventTimestamp le '" + end.Format(time.RFC3339) + "' and resourceUri eq '" + strings.ReplaceAll(t.ResourceID, "'", "''") + "'"
		raw := "https://management.azure.com/subscriptions/" + url.PathEscape(t.SubscriptionID) + "/providers/microsoft.insights/eventtypes/management/values?api-version=2015-04-01&$filter=" + url.QueryEscape(filter)
		values, p, e := collection(ctx, cred, raw)
		if e != nil {
			return out, e
		}
		partial = p
		for _, v := range values {
			if !strings.EqualFold(str(v["resourceId"]), t.ResourceID) || !strings.EqualFold(str(obj(v["category"])["value"]), "ResourceHealth") {
				continue
			}
			tm := stamp(v["eventTimestamp"])
			if tm.IsZero() || tm.Before(start) || tm.After(end) {
				continue
			}
			props := obj(v["properties"])
			status := HealthStatus(str(props["currentHealthStatus"]))
			if !slices.Contains([]HealthStatus{HealthAvailable, HealthUnavailable, HealthDegraded, HealthUnknown}, status) {
				status = HealthUnknown
			}
			if i.HealthStatus != "" && i.HealthStatus != status {
				continue
			}
			out.Items = append(out.Items, HealthEvent{ID: str(v["eventDataId"]), Status: status, Title: str(props["title"]), Summary: str(props["details"]), OccurredAt: tm})
		}
		sort.Slice(out.Items, func(a, b int) bool { return out.Items[a].OccurredAt.After(out.Items[b].OccurredAt) })
	}
	p, e := core.Paginate(ctx, rt, i.Pagination, i, out.Items, partial)
	out.Items = p.Items
	out.NextCursor = p.NextCursor
	out.Partial = p.Partial
	return out, e
}

func readSettings(ctx context.Context, cred azcore.TokenCredential, t core.ClusterTarget) ([]map[string]any, bool, error) {
	return collection(ctx, cred, resourceURL(t, "/providers/microsoft.insights/diagnosticSettings?api-version=2021-05-01-preview"))
}
func enabledCategories(props map[string]any) []string {
	out := []string{}
	for _, log := range arr(props["logs"]) {
		if enabled, _ := log["enabled"].(bool); !enabled {
			continue
		}
		c := str(log["category"])
		if c == "" {
			c = str(log["categoryGroup"])
		}
		if c != "" {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}
func diagnosticSettings(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i DiagnosticSettingsInput) (SettingsOutput, error) {
	out := SettingsOutput{Items: []DiagnosticSetting{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if _, e := i.Size(); e != nil {
		return out, e
	}
	t, e := target(rt, i.Cluster)
	if e != nil {
		return out, e
	}
	partial := false
	if i.Cursor == "" {
		values, p, e := readSettings(ctx, cred, t)
		if e != nil {
			return out, e
		}
		partial = p
		for _, v := range values {
			p := obj(v["properties"])
			out.Items = append(out.Items, DiagnosticSetting{Name: str(v["name"]), WorkspaceID: str(p["workspaceId"]), StorageID: str(p["storageAccountId"]), EventHubID: str(p["eventHubAuthorizationRuleId"]), Categories: enabledCategories(p)})
		}
		sort.Slice(out.Items, func(a, b int) bool { return out.Items[a].Name < out.Items[b].Name })
	}
	p, e := core.Paginate(ctx, rt, i.Pagination, i, out.Items, partial)
	out.Items = p.Items
	out.NextCursor = p.NextCursor
	out.Partial = p.Partial
	return out, e
}
func controlPlane(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i ControlPlaneInput) (LogOutput, error) {
	out := LogOutput{Items: []LogRecord{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	limit, e := i.Limit()
	if e != nil {
		return out, e
	}
	t, e := target(rt, i.Cluster)
	if e != nil {
		return out, e
	}
	settings, partial, e := readSettings(ctx, cred, t)
	if e != nil {
		return out, e
	}
	if partial {
		return out, core.Error("capability_unavailable", "diagnostic destination inventory is incomplete")
	}
	matches := []map[string]any{}
	for _, setting := range settings {
		if i.DiagnosticSetting != "" && str(setting["name"]) != i.DiagnosticSetting {
			continue
		}
		p := obj(setting["properties"])
		if str(p["workspaceId"]) == "" {
			continue
		}
		categories := enabledCategories(p)
		if slices.Contains(categories, string(i.Category)) || slices.Contains(categories, "allLogs") || (slices.Contains(categories, "audit") && (i.Category == "kube-audit" || i.Category == "kube-audit-admin")) {
			matches = append(matches, p)
		}
	}
	if len(matches) == 0 {
		return out, core.Error("capability_unavailable", "category has no enabled Log Analytics destination")
	}
	if len(matches) > 1 {
		return out, core.Error("diagnostic_setting_required", "multiple diagnostic destinations match; specify diagnostic_setting")
	}
	p := matches[0]
	raw, e := armURL(str(p["workspaceId"]), "2022-10-01")
	if e != nil {
		return out, e
	}
	w, e := request(ctx, cred, "GET", raw)
	if e != nil {
		return out, e
	}
	customer := str(obj(w["properties"])["customerId"])
	if !safeName.MatchString(customer) {
		return out, core.Error("upstream_unavailable", "workspace customer ID is unavailable")
	}
	start, end, e := i.Resolve()
	if e != nil {
		return out, e
	}
	q, e := controlPlaneQuery(i.Category, t.ResourceID, start, end, i.Level, str(p["logAnalyticsDestinationType"]) == "Dedicated")
	if e != nil {
		return out, e
	}
	q += " | take " + strconv.Itoa(limit+1)
	v, e := requestBody(ctx, cred, "api.loganalytics.io", "https://api.loganalytics.io", "/v1/workspaces/"+url.PathEscape(customer)+"/query", map[string]any{"query": q, "timespan": startEndJSON(start, end)})
	if e != nil {
		return out, e
	}
	rows, presult, e := queryRows(v)
	if e != nil {
		return out, e
	}
	out.Partial = presult || len(rows) > limit
	if len(rows) > limit {
		rows = rows[:limit]
	}
	for _, r := range rows {
		out.Items = append(out.Items, LogRecord{Time: stamp(r["TimeGenerated"]), Category: string(i.Category), Level: str(r["Level"]), Message: str(r["Message"])})
	}
	return out, nil
}
func telemetry(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i ApplicationTelemetryInput) (TelemetryOutput, error) {
	out := TelemetryOutput{Items: []TelemetryRecord{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	limit, e := i.Limit()
	if e != nil {
		return out, e
	}
	a, e := rt.Application(i.Cluster, i.Application)
	if e != nil {
		return out, e
	}
	if i.RoleName != "" && !slices.Contains(a.Roles, i.RoleName) {
		return out, core.Error("scope_denied", "application role is outside the configured scope")
	}
	st, en, e := i.Resolve()
	if e != nil {
		return out, e
	}
	severity := 0
	if i.MinimumSeverity != nil {
		severity = *i.MinimumSeverity
	}
	q, e := fixedTelemetryQuery(i.Template, a.ResourceID, st.Format(time.RFC3339Nano), en.Format(time.RFC3339Nano), i.RoleName, i.OperationID, i.Success, severity)
	if e != nil {
		return out, core.Invalid("invalid telemetry filter")
	}
	roles := make([]string, 0, len(a.Roles))
	for _, role := range a.Roles {
		v, e := KQLLiteral(role)
		if e != nil {
			return out, core.Error("capability_unavailable", "configured application role is invalid")
		}
		roles = append(roles, v)
	}
	// App Insights appId scopes the query resource. Role scope is mandatory even
	// when role_name is omitted and is applied before sorting and limiting.
	marker := " | order by timestamp desc"
	q = strings.Replace(q, marker, " | where cloud_RoleName in ("+strings.Join(roles, ",")+")"+marker, 1) + " | take " + strconv.Itoa(limit+1)
	raw, e := armURL(a.ResourceID, "2020-02-02")
	if e != nil {
		return out, e
	}
	meta, e := request(ctx, cred, "GET", raw)
	if e != nil {
		return out, e
	}
	props := obj(meta["properties"])
	appID := str(props["AppId"])
	if appID == "" {
		appID = str(props["appId"])
	}
	if !safeName.MatchString(appID) {
		return out, core.Error("upstream_unavailable", "Application Insights appId is unavailable")
	}
	v, e := requestBody(ctx, cred, "api.applicationinsights.io", "https://api.applicationinsights.io", "/v1/apps/"+url.PathEscape(appID)+"/query", map[string]any{"query": q, "timespan": startEndJSON(st, en)})
	if e != nil {
		return out, e
	}
	rows, partial, e := queryRows(v)
	if e != nil {
		return out, e
	}
	out.Partial = partial
	for _, r := range rows {
		role := str(r["cloud_RoleName"])
		if !slices.Contains(a.Roles, role) || (i.RoleName != "" && role != i.RoleName) {
			continue
		}
		tm := stamp(r["timestamp"])
		if tm.IsZero() || tm.Before(st) || tm.After(en) {
			continue
		}
		record := TelemetryRecord{Time: tm, Name: str(r["name"]), Type: str(r["type"]), ResultCode: str(r["resultCode"]), RoleName: role, OperationID: str(r["operation_Id"]), Message: str(r["message"])}
		if record.Message == "" {
			record.Message = str(r["outerMessage"])
		}
		if b, ok := r["success"].(bool); ok {
			record.Success = &b
		}
		record.DurationMS, _ = r["duration"].(float64)
		if n, ok := r["severityLevel"].(float64); ok {
			record.Severity = int(n)
		}
		if i.OperationID != "" && record.OperationID != i.OperationID {
			continue
		}
		if i.Success != nil && (record.Success == nil || *record.Success != *i.Success) {
			continue
		}
		if i.Template == TelemetryTraces && record.Severity < severity {
			continue
		}
		out.Items = append(out.Items, record)
	}
	sort.Slice(out.Items, func(a, b int) bool { return out.Items[a].Time.After(out.Items[b].Time) })
	if len(out.Items) > limit {
		out.Partial = true
		out.Items = out.Items[:limit]
	}
	return out, nil
}

// queryRows decodes only tabular query results. Callers project selected columns.
func queryRows(v map[string]any) ([]map[string]any, bool, error) {
	tables, ok := v["tables"].([]any)
	if !ok {
		return nil, false, core.Error("upstream_unavailable", "query returned no result table")
	}
	out := []map[string]any{}
	for _, raw := range tables {
		t := obj(raw)
		if name := str(t["name"]); name != "" && name != "PrimaryResult" {
			continue
		}
		cols := arr(t["columns"])
		rows, ok := t["rows"].([]any)
		if !ok {
			return nil, false, core.Error("upstream_unavailable", "invalid query table")
		}
		for _, row := range rows {
			cells, ok := row.([]any)
			if !ok || len(cells) != len(cols) {
				return nil, false, core.Error("upstream_unavailable", "invalid query row")
			}
			m := map[string]any{}
			for j, c := range cols {
				m[str(c["name"])] = cells[j]
			}
			out = append(out, m)
		}
	}
	_, partial := v["error"]
	return out, partial, nil
}
func advisorValues(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i AdvisorInput) ([]Recommendation, bool, error) {
	if e := i.Validate(); e != nil {
		return nil, false, e
	}
	t, e := target(rt, i.Cluster)
	if e != nil {
		return nil, false, e
	}
	raw := "https://management.azure.com/subscriptions/" + url.PathEscape(t.SubscriptionID) + "/providers/Microsoft.Advisor/recommendations?api-version=2023-01-01&$filter=" + url.QueryEscape("ResourceGroup eq '"+strings.ReplaceAll(t.ResourceGroup, "'", "''")+"'")
	values, partial, e := collection(ctx, cred, raw)
	if e != nil {
		return nil, false, e
	}
	out := []Recommendation{}
	for _, v := range values {
		p := obj(v["properties"])
		rid := str(obj(p["resourceMetadata"])["resourceId"])
		if !strings.EqualFold(rid, t.ResourceID) {
			continue
		}
		category := str(p["category"])
		impact := str(p["impact"])
		if i.Category != "" && category != string(i.Category) || i.Impact != "" && impact != i.Impact {
			continue
		}
		desc := obj(p["shortDescription"])
		out = append(out, Recommendation{ID: str(v["id"]), Category: category, Impact: impact, Description: str(desc["solution"]), ResourceID: rid})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, partial, nil
}
func advisor(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i AdvisorInput) (RecommendationOutput, error) {
	out := RecommendationOutput{Items: []Recommendation{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	if _, e := i.Size(); e != nil {
		return out, e
	}
	partial := false
	var e error
	if i.Cursor == "" {
		out.Items, partial, e = advisorValues(ctx, rt, cred, i)
		if e != nil {
			return out, e
		}
	}
	p, e := core.Paginate(ctx, rt, i.Pagination, i, out.Items, partial)
	out.Items = p.Items
	out.NextCursor = p.NextCursor
	out.Partial = p.Partial
	return out, e
}
func advisorReport(ctx context.Context, rt *core.Runtime, cred azcore.TokenCredential, i AdvisorReportInput) (RecommendationOutput, error) {
	out := RecommendationOutput{Items: []Recommendation{}}
	if e := i.Validate(); e != nil {
		return out, e
	}
	limit, e := i.Limit()
	if e != nil {
		return out, e
	}
	out.Items, out.Partial, e = advisorValues(ctx, rt, cred, AdvisorInput{Cluster: i.Cluster, Category: i.Category, Impact: i.Impact})
	if e != nil {
		return out, e
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		out.Partial = true
	}
	out.Counts = map[string]int{}
	for _, r := range out.Items {
		out.Counts[r.Category]++
	}
	return out, nil
}
