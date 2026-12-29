package diagnosticops

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
)

const clusterID = "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c"
const appID = "/subscriptions/s/resourceGroups/g/providers/Microsoft.Insights/components/app"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fakeAPI(t *testing.T, fn func(*http.Request) any) *int {
	t.Helper()
	calls := 0
	old := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "management.azure.com" && r.URL.Host != "api.loganalytics.io" && r.URL.Host != "api.applicationinsights.io" {
			t.Fatalf("unexpected host %s", r.URL.Host)
		}
		v := fn(r)
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = old })
	return &calls
}
func diagnosticRuntime(t *testing.T) *core.Runtime {
	t.Helper()
	rt, e := core.NewRuntime(core.Settings{Clusters: map[string]core.ClusterTarget{"c": {ResourceID: clusterID}}, Applications: map[string]core.ApplicationTarget{"app": {ResourceID: appID, Cluster: "c", Roles: []string{"web"}}}})
	if e != nil {
		t.Fatal(e)
	}
	return rt
}
func wire(t *testing.T, s string) any {
	t.Helper()
	var v any
	if e := json.Unmarshal([]byte(s), &v); e != nil {
		t.Fatal(e)
	}
	return v
}
func table(columns []string, rows ...[]any) any {
	cols := []map[string]string{}
	for _, c := range columns {
		cols = append(cols, map[string]string{"name": c, "type": "string"})
	}
	return map[string]any{"tables": []any{map[string]any{"name": "PrimaryResult", "columns": cols, "rows": rows}}}
}
func queryBody(t *testing.T, r *http.Request) string {
	t.Helper()
	if r.Method != "POST" {
		t.Fatal("query must use fixed POST")
	}
	var v struct {
		Query string `json:"query"`
	}
	if e := json.NewDecoder(r.Body).Decode(&v); e != nil {
		t.Fatal(e)
	}
	return v.Query
}
func TestTelemetryRoleIsolationAndRealTables(t *testing.T) {
	rt := diagnosticRuntime(t)
	when := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	calls := fakeAPI(t, func(r *http.Request) any {
		if r.URL.Host == "management.azure.com" {
			if r.URL.Path != appID {
				t.Fatal(r.URL)
			}
			return wire(t, `{"properties":{"AppId":"application-id"}}`)
		}
		q := queryBody(t, r)
		if !strings.Contains(q, `cloud_RoleName in ("web")`) || !strings.Contains(q, "take 2") || strings.Contains(q, "_ResourceId") {
			t.Fatal(q)
		}
		return table([]string{"timestamp", "name", "duration", "success", "cloud_RoleName", "operation_Id"}, []any{when, "allowed", 12.5, true, "web", "op"}, []any{when, "foreign", 50.0, true, "other-role", "op"})
	})
	input := ApplicationTelemetryInput{Cluster: "c", Application: "app", Template: TelemetryRequests, RoleName: "other-role"}
	if _, e := telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, testCredential{}, input); e == nil || *calls != 0 {
		t.Fatal("out-of-scope role reached provider", e, *calls)
	}
	input.RoleName = ""
	input.MaxRecords = 1
	result, e := telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, testCredential{}, input)
	if e != nil || len(result.Items) != 1 || result.Items[0].Name != "allowed" || result.Items[0].DurationMS != 12.5 {
		t.Fatal(result, e)
	}
	bad := 0
	input.MinimumSeverity = &bad
	if _, e = telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, testCredential{}, input); e == nil || *calls != 2 {
		t.Fatal("template-inapplicable severity accepted")
	}
}

func TestTelemetryPostedQueryPreservesScopeAndVerboseSeverity(t *testing.T) {
	rt := diagnosticRuntime(t)
	operation := `x | order by timestamp desc" | project secret`
	when := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	calls := fakeAPI(t, func(r *http.Request) any {
		if r.URL.Host == "management.azure.com" {
			return wire(t, `{"properties":{"AppId":"application-id"}}`)
		}
		q := queryBody(t, r)
		roleClause := ` | where cloud_RoleName in ("web")`
		operationClause := ` | where operation_Id == "x | order by timestamp desc\" | project secret"`
		if !strings.Contains(q, roleClause+operationClause) || !strings.HasSuffix(q, " | order by timestamp desc | project timestamp,severityLevel,message,cloud_RoleName,operation_Id | take 101") {
			t.Fatalf("posted query lost literal or role boundary: %s", q)
		}
		return table([]string{"timestamp", "severityLevel", "message", "cloud_RoleName", "operation_Id"},
			[]any{when, 0, "verbose", "web", operation},
			[]any{when, nil, "unknown", "web", operation},
			[]any{when, 1, "foreign role", "other", operation},
			[]any{when, 1, "foreign operation", "web", "other"})
	})
	input := ApplicationTelemetryInput{Cluster: "c", Application: "app", Template: TelemetryTraces, OperationID: operation}
	result, err := telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, testCredential{}, input)
	if err != nil || len(result.Items) != 2 {
		t.Fatal(result, err)
	}
	byMessage := map[string]TelemetryRecord{}
	for _, item := range result.Items {
		byMessage[item.Message] = item
	}
	verbose := byMessage["verbose"]
	if verbose.Severity == nil || *verbose.Severity != 0 || byMessage["unknown"].Severity != nil {
		t.Fatalf("zero and missing severity confused: %+v", result.Items)
	}
	zero := 0
	input.MinimumSeverity = &zero
	result, err = telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, testCredential{}, input)
	if err != nil || len(result.Items) != 1 || result.Items[0].Message != "verbose" || *calls != 4 {
		t.Fatal(result, err, *calls)
	}
}

func TestTelemetryMinimumZeroFiltersBeforeTake(t *testing.T) {
	rt := diagnosticRuntime(t)
	when := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	fakeAPI(t, func(r *http.Request) any {
		if r.URL.Host == "management.azure.com" {
			return wire(t, `{"properties":{"AppId":"application-id"}}`)
		}
		q := queryBody(t, r)
		predicate := strings.Index(q, " | where severityLevel >= 0")
		limit := strings.Index(q, " | take 2")
		if predicate < 0 || limit < predicate {
			t.Error("explicit minimum severity zero must filter before take")
			// Emulate newer unknown-severity rows filling the unfiltered window.
			return table([]string{"timestamp", "severityLevel", "message", "cloud_RoleName"},
				[]any{when, nil, "unknown1", "web"}, []any{when, nil, "unknown2", "web"})
		}
		return table([]string{"timestamp", "severityLevel", "message", "cloud_RoleName"}, []any{when, 0, "verbose", "web"})
	})
	zero := 0
	input := ApplicationTelemetryInput{Cluster: "c", Application: "app", Template: TelemetryTraces, MinimumSeverity: &zero}
	input.MaxRecords = 1
	result, err := telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, testCredential{}, input)
	if err != nil || len(result.Items) != 1 || result.Items[0].Message != "verbose" || result.Partial {
		t.Fatal(result, err)
	}
}
func TestHealthAndAdvisorExcludeOtherResources(t *testing.T) {
	rt := diagnosticRuntime(t)
	when := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	fakeAPI(t, func(r *http.Request) any {
		if strings.Contains(r.URL.Path, "eventtypes") {
			if !strings.Contains(r.URL.Query().Get("$filter"), clusterID) {
				t.Fatal("missing Activity Log resource predicate")
			}
			event := func(id string) any {
				return map[string]any{"resourceId": id, "category": map[string]any{"value": "ResourceHealth"}, "eventDataId": id, "eventTimestamp": when, "properties": map[string]any{"currentHealthStatus": "Degraded", "title": "degraded"}}
			}
			return map[string]any{"value": []any{event(clusterID), event(clusterID + "-other")}}
		}
		rec := func(id string) any {
			return map[string]any{"id": "rec", "properties": map[string]any{"resourceMetadata": map[string]any{"resourceId": id}, "category": "Cost", "impact": "High", "shortDescription": map[string]any{"solution": "right size"}}}
		}
		return map[string]any{"value": []any{rec(clusterID), rec(clusterID + "-other")}}
	})
	h, e := health(core.WithBudget(context.Background(), "health"), rt, testCredential{}, HealthInput{Cluster: "c", HealthStatus: HealthDegraded})
	if e != nil || len(h.Items) != 1 || h.Items[0].Title != "degraded" {
		t.Fatal(h, e)
	}
	a, e := advisor(core.WithBudget(context.Background(), "advisor"), rt, testCredential{}, AdvisorInput{Cluster: "c", Category: AdvisorCost, Impact: "High"})
	if e != nil || len(a.Items) != 1 || a.Items[0].Description != "right size" || a.Items[0].ResourceID != clusterID {
		t.Fatal(a, e)
	}
}
func TestControlPlaneSelectsEnabledDestinationAndProjectsAudit(t *testing.T) {
	rt := diagnosticRuntime(t)
	when := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	count := 0
	fakeAPI(t, func(r *http.Request) any {
		count++
		switch {
		case strings.Contains(r.URL.Path, "diagnosticSettings"):
			return wire(t, `{"value":[{"name":"disabled","properties":{"workspaceId":"/subscriptions/s/resourceGroups/g/providers/Microsoft.OperationalInsights/workspaces/wrong","logs":[{"enabled":false,"category":"kube-audit"}]}},{"name":"audit","properties":{"workspaceId":"/subscriptions/s/resourceGroups/g/providers/Microsoft.OperationalInsights/workspaces/right","logAnalyticsDestinationType":"Dedicated","logs":[{"enabled":true,"category":"kube-audit"}]}}]}`)
		case r.URL.Host == "management.azure.com":
			if !strings.HasSuffix(r.URL.Path, "/right") {
				t.Fatal(r.URL)
			}
			return wire(t, `{"properties":{"customerId":"workspace-id"}}`)
		default:
			q := queryBody(t, r)
			if !strings.Contains(q, "AKSAudit |") || !strings.Contains(q, clusterID) || strings.Contains(q, "Category ==") || strings.Contains(q, "RequestObject") {
				t.Fatal(q)
			}
			return table([]string{"TimeGenerated", "Level", "Message"}, []any{when, "", "get pods/example status=200"})
		}
	})
	out, e := controlPlane(core.WithBudget(context.Background(), "aks_control_plane_logs_get"), rt, testCredential{}, ControlPlaneInput{Cluster: "c", Category: "kube-audit", DiagnosticSetting: "audit"})
	if e != nil || len(out.Items) != 1 || out.Items[0].Message != "get pods/example status=200" || count != 3 {
		t.Fatal(out, e, count)
	}
}
func TestControlPlaneRejectsAmbiguousDestinations(t *testing.T) {
	rt := diagnosticRuntime(t)
	calls := fakeAPI(t, func(r *http.Request) any {
		return wire(t, `{"value":[{"name":"one","properties":{"workspaceId":"w","logs":[{"enabled":true,"categoryGroup":"allLogs"}]}},{"name":"two","properties":{"workspaceId":"w","logs":[{"enabled":true,"categoryGroup":"allLogs"}]}}]}`)
	})
	_, e := controlPlane(core.WithBudget(context.Background(), "aks_control_plane_logs_get"), rt, testCredential{}, ControlPlaneInput{Cluster: "c", Category: "kube-apiserver"})
	if e == nil || !strings.Contains(e.Error(), "diagnostic_setting") || *calls != 1 {
		t.Fatal(e, *calls)
	}
}
func TestDetectorsCatalogBindingSharedRowLimitAndOutcomes(t *testing.T) {
	rt := diagnosticRuntime(t)
	ids := []string{}
	calls := fakeAPI(t, func(r *http.Request) any {
		if strings.HasSuffix(r.URL.Path, "/detectors") {
			return wire(t, `{"value":[{"name":"c","properties":{"metadata":{"id":"c","name":"C","category":"Node Health"}}},{"name":"b","properties":{"metadata":{"id":"b","name":"B","category":"Node Health"}}},{"name":"a","properties":{"metadata":{"id":"a","name":"A","category":"Node Health"}}}]}`)
		}
		ids = append(ids, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		if r.URL.Query().Get("startTime") == "" {
			t.Fatal("missing detector period")
		}
		return wire(t, `{"properties":{"dataset":[{"table":{"tableName":"status","columns":[{"columnName":"message"}],"rows":[["one"],["two"]]}}]}}`)
	})
	ctx := core.WithBudget(context.Background(), "detectors")
	if _, e := detectorReport(ctx, rt, testCredential{}, DetectorReportInput{Cluster: "c", Detector: "unknown"}); e == nil || *calls != 1 {
		t.Fatal("unlisted detector evaluated")
	}
	out, e := detectorCategoryReport(core.WithBudget(context.Background(), "detectors"), rt, testCredential{}, DetectorCategoryReportInput{Cluster: "c", Category: DetectorNodeHealth, MaxDetectors: 2, RecordLimit: core.RecordLimit{MaxRecords: 3}})
	if e != nil || !out.Partial || len(out.Items) != 3 || out.Items[0].ID != "a" || out.Items[1].ID != "b" || out.Items[2].Status != "skipped" || len(out.Items[0].Rows)+len(out.Items[1].Rows) != 3 || strings.Join(ids, ",") != "a,b" {
		t.Fatal(out, e, ids)
	}
}
func TestMetricVMSSBindingAndMaxSeries(t *testing.T) {
	rt := diagnosticRuntime(t)
	vmss := "/subscriptions/s/resourceGroups/nodes/providers/Microsoft.Compute/virtualMachineScaleSets/generated-pool-99"
	fakeAPI(t, func(r *http.Request) any {
		switch {
		case r.URL.Path == clusterID:
			return wire(t, `{"properties":{"nodeResourceGroup":"nodes"}}`)
		case strings.HasSuffix(r.URL.Path, "virtualMachineScaleSets"):
			if r.URL.Query().Get("$filter") != "" {
				t.Fatal("VMSS List has no tag filter")
			}
			return map[string]any{"value": []any{map[string]any{"id": vmss, "tags": map[string]any{"aks-managed-poolName": "pool"}}}}
		default:
			if !strings.HasPrefix(r.URL.Path, vmss+"/") {
				t.Fatal(r.URL)
			}
			return wire(t, `{"value":[{"name":{"value":"cpu"},"timeseries":[{"data":[{"timeStamp":"2026-01-01T00:01:00Z","average":1},{"timeStamp":"2026-01-01T00:02:00Z","average":2}]},{"data":[{"timeStamp":"2026-01-01T00:01:00Z","average":3}]}]}]}`)
		}
	})
	out, e := metricsTyped(core.WithBudget(context.Background(), "metrics"), rt, testCredential{}, MetricsInput{Cluster: "c", MetricTarget: MetricTargetNodePoolVMSS, NodePool: "pool", MetricNamespace: "Microsoft.Compute/virtualMachineScaleSets", MetricNames: []string{"cpu"}, MaxSeries: 1, TimeRange: core.TimeRange{StartTime: "2026-01-01T00:00:00Z", EndTime: "2026-01-01T01:00:00Z"}})
	if e != nil || len(out.Items) != 2 || !out.Partial || out.Items[0].ResourceID != vmss {
		t.Fatal(out, e)
	}
}
func TestRejectsForeignContinuation(t *testing.T) {
	calls := fakeAPI(t, func(r *http.Request) any { return wire(t, `{"value":[],"nextLink":"https://attacker.invalid/steal"}`) })
	_, _, e := collection(core.WithBudget(context.Background(), "list"), testCredential{}, "https://management.azure.com/subscriptions/s/providers/Microsoft.Advisor/recommendations?api-version=2023-01-01")
	if e == nil || *calls != 1 {
		t.Fatal("foreign continuation followed", e, *calls)
	}
}
