package diagnosticops

import (
	"context"
	"fmt"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The provider functions are kept separate from protocol registration. This
// file is the only official-SDK adapter for this package.
type NamespaceOutput struct {
	Items      []MetricNamespace `json:"items"`
	Partial    bool              `json:"partial"`
	NextCursor string            `json:"next_cursor,omitempty"`
}
type DefinitionOutput struct {
	Items      []MetricDefinition `json:"items"`
	Partial    bool               `json:"partial"`
	NextCursor string             `json:"next_cursor,omitempty"`
}
type MetricOutput struct {
	Items   []MetricValue `json:"items"`
	Partial bool          `json:"partial"`
}
type HealthOutput struct {
	NextCursor string        `json:"next_cursor,omitempty"`
	Items      []HealthEvent `json:"items"`
	Partial    bool          `json:"partial"`
}
type SettingsOutput struct {
	NextCursor string              `json:"next_cursor,omitempty"`
	Items      []DiagnosticSetting `json:"items"`
	Partial    bool                `json:"partial"`
}
type LogOutput struct {
	Items   []LogRecord `json:"items"`
	Partial bool        `json:"partial"`
}
type TelemetryOutput struct {
	Items   []TelemetryRecord `json:"items"`
	Partial bool              `json:"partial"`
}
type RecommendationOutput struct {
	NextCursor string           `json:"next_cursor,omitempty"`
	Counts     map[string]int   `json:"counts,omitempty"`
	Items      []Recommendation `json:"items"`
	Partial    bool             `json:"partial"`
}
type DetectorListOutput struct {
	Items      []DetectorSummary `json:"items"`
	Partial    bool              `json:"partial"`
	NextCursor string            `json:"next_cursor,omitempty"`
}
type DetectorReportOutput struct {
	Items   []DetectorResult `json:"items"`
	Partial bool             `json:"partial"`
}

func Register(s *mcp.Server, rt *core.Runtime, credential azcore.TokenCredential) error {
	if s == nil || rt == nil {
		return fmt.Errorf("diagnosticops: server and runtime are required")
	}
	// Registration is written with core.Register so all schemas, scope checks,
	// budgets, output limits, and audit records share one implementation.
	if e := core.Register[MetricNamespaceInput, NamespaceOutput](s, rt, "aks_metric_namespaces_list", "monitor", "List Azure Monitor metric namespaces", func(c context.Context, i MetricNamespaceInput) (core.Result[NamespaceOutput], error) {
		v, e := metricNamespacesTyped(c, rt, credential, MetricDiscoveryInput{Cluster: i.Cluster, MetricTarget: i.MetricTarget, NodePool: i.NodePool, Pagination: i.Pagination})
		return convert[NamespaceOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[MetricDiscoveryInput, DefinitionOutput](s, rt, "aks_metric_definitions_list", "monitor", "List Azure Monitor metric definitions", func(c context.Context, i MetricDiscoveryInput) (core.Result[DefinitionOutput], error) {
		v, e := metricDefinitionsTyped(c, rt, credential, i)
		return convert[DefinitionOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[MetricsInput, MetricOutput](s, rt, "aks_metrics_get", "monitor", "Read Azure Monitor metric values", func(c context.Context, i MetricsInput) (core.Result[MetricOutput], error) {
		v, e := metricsTyped(c, rt, credential, i)
		return convert[MetricOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[HealthInput, HealthOutput](s, rt, "aks_resource_health_events_list", "monitor", "Read Resource Health events", func(c context.Context, i HealthInput) (core.Result[HealthOutput], error) {
		v, e := health(c, rt, credential, i)
		return convert[HealthOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[DiagnosticSettingsInput, SettingsOutput](s, rt, "aks_diagnostic_settings_list", "monitor", "Read AKS diagnostic settings", func(c context.Context, i DiagnosticSettingsInput) (core.Result[SettingsOutput], error) {
		v, e := diagnosticSettings(c, rt, credential, i)
		return convert[SettingsOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[ControlPlaneInput, LogOutput](s, rt, "aks_control_plane_logs_get", "monitor", "Read AKS control-plane logs", func(c context.Context, i ControlPlaneInput) (core.Result[LogOutput], error) {
		v, e := controlPlane(c, rt, credential, i)
		return convert[LogOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[ApplicationTelemetryInput, TelemetryOutput](s, rt, "aks_app_telemetry_get", "monitor", "Read fixed Application Insights telemetry", func(c context.Context, i ApplicationTelemetryInput) (core.Result[TelemetryOutput], error) {
		v, e := telemetry(c, rt, credential, i)
		return convert[TelemetryOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[AdvisorInput, RecommendationOutput](s, rt, "aks_advisor_recommendations_list", "advisor", "List AKS Advisor recommendations", func(c context.Context, i AdvisorInput) (core.Result[RecommendationOutput], error) {
		v, e := advisor(c, rt, credential, i)
		return convert[RecommendationOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[AdvisorReportInput, RecommendationOutput](s, rt, "aks_advisor_report_get", "advisor", "Summarize AKS Advisor recommendations", func(c context.Context, i AdvisorReportInput) (core.Result[RecommendationOutput], error) {
		v, e := advisorReport(c, rt, credential, i)
		return convert[RecommendationOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[DetectorListInput, DetectorListOutput](s, rt, "aks_detectors_list", "detectors", "List AKS detectors", func(c context.Context, i DetectorListInput) (core.Result[DetectorListOutput], error) {
		v, e := detectors(c, rt, credential, i)
		return convert[DetectorListOutput](v, e)
	}); e != nil {
		return e
	}
	if e := core.Register[DetectorReportInput, DetectorReportOutput](s, rt, "aks_detector_report_get", "detectors", "Run one AKS detector", func(c context.Context, i DetectorReportInput) (core.Result[DetectorReportOutput], error) {
		v, e := detectorReport(c, rt, credential, i)
		return convert[DetectorReportOutput](v, e)
	}); e != nil {
		return e
	}
	return core.Register[DetectorCategoryReportInput, DetectorReportOutput](s, rt, "aks_detector_category_report_get", "detectors", "Run a bounded AKS detector category", func(c context.Context, i DetectorCategoryReportInput) (core.Result[DetectorReportOutput], error) {
		v, e := detectorCategoryReport(c, rt, credential, i)
		return convert[DetectorReportOutput](v, e)
	})
}

func convert[T any](v T, e error) (core.Result[T], error) {
	if e != nil {
		return core.Result[T]{}, e
	}
	out := core.Success(v)
	switch value := any(v).(type) {
	case NamespaceOutput:
		out.Partial = value.Partial
	case DefinitionOutput:
		out.Partial = value.Partial
	case MetricOutput:
		out.Partial = value.Partial
	case HealthOutput:
		out.Partial = value.Partial
	case SettingsOutput:
		out.Partial = value.Partial
	case LogOutput:
		out.Partial = value.Partial
	case TelemetryOutput:
		out.Partial = value.Partial
	case RecommendationOutput:
		out.Partial = value.Partial
	case DetectorListOutput:
		out.Partial = value.Partial
	case DetectorReportOutput:
		out.Partial = value.Partial
	}
	if out.Partial {
		out.Warnings = append(out.Warnings, core.Warning{Code: "partial_result", Message: "Results are incomplete; narrow the filters or inspect detector outcomes"})
	}
	return out, nil
}
