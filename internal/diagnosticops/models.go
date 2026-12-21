// Package diagnosticops contains the bounded, read-only Azure diagnostics
// contracts used by the vNext server.  These types deliberately contain no
// command strings, raw query fragments, URLs, or provider flags.
package diagnosticops

import (
	"fmt"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
)

type TargetInput struct {
	Cluster string `json:"cluster"`
}
type SubscriptionInput struct {
	Subscription string `json:"subscription,omitempty"`
	core.Pagination
}

type MetricTarget string

const (
	MetricTargetCluster      MetricTarget = "cluster"
	MetricTargetNodePoolVMSS MetricTarget = "nodepool_vmss"
)

type Aggregation string

const (
	AggregationAverage Aggregation = "Average"
	AggregationMinimum Aggregation = "Minimum"
	AggregationMaximum Aggregation = "Maximum"
	AggregationTotal   Aggregation = "Total"
	AggregationCount   Aggregation = "Count"
)

type MetricInterval string
type DimensionMatch struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}
type MetricsInput struct {
	Cluster         string           `json:"cluster"`
	MetricTarget    MetricTarget     `json:"metric_target,omitempty"`
	NodePool        string           `json:"node_pool,omitempty"`
	MetricNamespace string           `json:"metric_namespace"`
	MetricNames     []string         `json:"metric_names"`
	Aggregations    []Aggregation    `json:"aggregations,omitempty"`
	Interval        MetricInterval   `json:"interval,omitempty"`
	Dimensions      []DimensionMatch `json:"dimensions,omitempty"`
	MaxSeries       int              `json:"max_series,omitempty"`
	core.TimeRange
}
type MetricNamespaceInput struct {
	Cluster      string       `json:"cluster"`
	MetricTarget MetricTarget `json:"metric_target,omitempty"`
	NodePool     string       `json:"node_pool,omitempty"`
	core.Pagination
}
type MetricDiscoveryInput struct {
	Cluster         string       `json:"cluster"`
	MetricTarget    MetricTarget `json:"metric_target,omitempty"`
	NodePool        string       `json:"node_pool,omitempty"`
	MetricNamespace string       `json:"metric_namespace"`
	core.Pagination
}
type HealthStatus string

const (
	HealthAvailable   HealthStatus = "Available"
	HealthUnavailable HealthStatus = "Unavailable"
	HealthDegraded    HealthStatus = "Degraded"
	HealthUnknown     HealthStatus = "Unknown"
)

type HealthInput struct {
	Cluster      string       `json:"cluster"`
	HealthStatus HealthStatus `json:"health_status,omitempty"`
	core.TimeRange
	core.Pagination
}
type DiagnosticSettingsInput struct {
	Cluster string `json:"cluster"`
	core.Pagination
}
type ControlPlaneCategory string
type ControlPlaneInput struct {
	Cluster           string               `json:"cluster"`
	Category          ControlPlaneCategory `json:"category"`
	Level             string               `json:"level,omitempty"`
	DiagnosticSetting string               `json:"diagnostic_setting,omitempty"`
	core.TimeRange
	core.RecordLimit
}
type TelemetryTemplate string

const (
	TelemetryRequests     TelemetryTemplate = "requests"
	TelemetryDependencies TelemetryTemplate = "dependencies"
	TelemetryExceptions   TelemetryTemplate = "exceptions"
	TelemetryTraces       TelemetryTemplate = "traces"
)

type ApplicationTelemetryInput struct {
	Cluster         string            `json:"cluster"`
	Application     string            `json:"application"`
	Template        TelemetryTemplate `json:"template"`
	RoleName        string            `json:"role_name,omitempty"`
	OperationID     string            `json:"operation_id,omitempty"`
	Success         *bool             `json:"success,omitempty"`
	MinimumSeverity *int              `json:"minimum_severity,omitempty"`
	core.TimeRange
	core.RecordLimit
}

type AdvisorCategory string

const (
	AdvisorCost             AdvisorCategory = "Cost"
	AdvisorHighAvailability AdvisorCategory = "HighAvailability"
	AdvisorPerformance      AdvisorCategory = "Performance"
	AdvisorSecurity         AdvisorCategory = "Security"
)

type AdvisorInput struct {
	Cluster  string          `json:"cluster"`
	Category AdvisorCategory `json:"category,omitempty"`
	Impact   string          `json:"impact,omitempty"`
	core.Pagination
}
type AdvisorReportInput struct {
	Cluster  string          `json:"cluster"`
	Category AdvisorCategory `json:"category,omitempty"`
	Impact   string          `json:"impact,omitempty"`
	core.RecordLimit
}

type DetectorCategory string

const (
	DetectorBestPractices DetectorCategory = "Best Practices"
	DetectorAvailability  DetectorCategory = "Cluster and Control Plane Availability and Performance"
	DetectorConnectivity  DetectorCategory = "Connectivity Issues"
	DetectorLifecycle     DetectorCategory = "Create/Upgrade/Delete and Scale"
	DetectorDeprecations  DetectorCategory = "Deprecations"
	DetectorIdentity      DetectorCategory = "Identity and Security"
	DetectorNodeHealth    DetectorCategory = "Node Health"
	DetectorStorage       DetectorCategory = "Storage"
)

type DetectorListInput struct {
	Cluster  string           `json:"cluster"`
	Category DetectorCategory `json:"category,omitempty"`
	core.Pagination
}
type DetectorReportInput struct {
	Cluster  string `json:"cluster"`
	Detector string `json:"detector"`
	core.TimeRange
	core.RecordLimit
}
type DetectorCategoryReportInput struct {
	Cluster      string           `json:"cluster"`
	Category     DetectorCategory `json:"category"`
	MaxDetectors int              `json:"max_detectors,omitempty"`
	core.TimeRange
	core.RecordLimit
}

type MetricNamespace struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
}
type MetricDefinition struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Unit        string   `json:"unit,omitempty"`
	Dimensions  []string `json:"dimensions,omitempty"`
}
type MetricValue struct {
	ResourceID  string            `json:"resource_id"`
	Time        time.Time         `json:"time"`
	Metric      string            `json:"metric"`
	Aggregation string            `json:"aggregation"`
	Value       float64           `json:"value"`
	Dimensions  map[string]string `json:"dimensions,omitempty"`
}
type HealthEvent struct {
	ID         string       `json:"id"`
	Status     HealthStatus `json:"status"`
	Title      string       `json:"title,omitempty"`
	Summary    string       `json:"summary,omitempty"`
	OccurredAt time.Time    `json:"occurred_at"`
}
type DiagnosticSetting struct {
	Name        string   `json:"name"`
	WorkspaceID string   `json:"workspace_id,omitempty"`
	StorageID   string   `json:"storage_id,omitempty"`
	EventHubID  string   `json:"eventhub_id,omitempty"`
	Categories  []string `json:"categories,omitempty"`
}
type LogRecord struct {
	Time     time.Time `json:"time"`
	Category string    `json:"category"`
	Level    string    `json:"level,omitempty"`
	Message  string    `json:"message,omitempty"`
}
type TelemetryRecord struct {
	Time        time.Time `json:"time"`
	Name        string    `json:"name,omitempty"`
	Type        string    `json:"type,omitempty"`
	ResultCode  string    `json:"result_code,omitempty"`
	DurationMS  float64   `json:"duration_ms,omitempty"`
	Success     *bool     `json:"success,omitempty"`
	RoleName    string    `json:"role_name,omitempty"`
	OperationID string    `json:"operation_id,omitempty"`
	Severity    int       `json:"severity,omitempty"`
	Message     string    `json:"message,omitempty"`
}
type Recommendation struct {
	ID          string `json:"id"`
	Category    string `json:"category,omitempty"`
	Impact      string `json:"impact,omitempty"`
	Description string `json:"description,omitempty"`
	ResourceID  string `json:"resource_id,omitempty"`
}
type DetectorSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category,omitempty"`
	Description string `json:"description,omitempty"`
}
type DetectorResult struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Status  string   `json:"status,omitempty"`
	Message string   `json:"message,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Rows    [][]any  `json:"rows,omitempty"`
}

var controlPlaneCategories = map[ControlPlaneCategory]bool{"kube-apiserver": true, "kube-audit": true, "kube-audit-admin": true, "kube-controller-manager": true, "kube-scheduler": true, "cluster-autoscaler": true, "cloud-controller-manager": true, "guard": true, "csi-azuredisk-controller": true, "csi-azurefile-controller": true, "csi-snapshot-controller": true, "fleet-member-agent": true, "fleet-member-net-controller-manager": true, "fleet-mcs-controller-manager": true}
var detectorCategories = map[DetectorCategory]bool{DetectorBestPractices: true, DetectorAvailability: true, DetectorConnectivity: true, DetectorLifecycle: true, DetectorDeprecations: true, DetectorIdentity: true, DetectorNodeHealth: true, DetectorStorage: true}

func validateAlias(s string) error {
	if s == "" || len(s) > 63 {
		return core.Invalid("target alias is required")
	}
	return nil
}
func (i MetricsInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.MetricTarget == "" {
		i.MetricTarget = MetricTargetCluster
	}
	if i.MetricTarget != MetricTargetCluster && i.MetricTarget != MetricTargetNodePoolVMSS {
		return core.Invalid("invalid metric_target")
	}
	if i.MetricTarget == MetricTargetNodePoolVMSS && i.NodePool == "" {
		return core.Invalid("node_pool is required for nodepool_vmss")
	}
	if i.MetricTarget == MetricTargetCluster && i.NodePool != "" {
		return core.Invalid("node_pool is not valid for cluster metrics")
	}
	if i.MetricNamespace == "" || len(i.MetricNames) < 1 || len(i.MetricNames) > 10 {
		return core.Invalid("metric namespace and 1..10 metric names are required")
	}
	if !i.Interval.Valid() {
		return core.Invalid("invalid metric interval")
	}
	for _, name := range i.MetricNames {
		if name == "" || len(name) > 256 || strings.ContainsAny(name, ",\r\n\x00") {
			return core.Invalid("invalid metric name")
		}
	}
	if len(i.Dimensions) > 8 || len(i.Aggregations) > 5 {
		return core.Invalid("too many metric filters")
	}
	if i.MaxSeries < 0 || i.MaxSeries > 100 {
		return core.Invalid("max_series must be 1..100")
	}
	for _, a := range i.Aggregations {
		if !map[Aggregation]bool{AggregationAverage: true, AggregationMinimum: true, AggregationMaximum: true, AggregationTotal: true, AggregationCount: true}[a] {
			return core.Invalid("invalid aggregation")
		}
	}
	for _, d := range i.Dimensions {
		if !safeName.MatchString(d.Name) || len(d.Values) == 0 || len(d.Values) > 10 {
			return core.Invalid("invalid metric dimension")
		}
		for _, v := range d.Values {
			if len(v) > 256 || strings.ContainsAny(v, "\r\n\x00") {
				return core.Invalid("invalid dimension value")
			}
		}
	}
	_, _, e := i.Resolve()
	return e
}
func (i MetricDiscoveryInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.MetricTarget != "" && i.MetricTarget != MetricTargetCluster && i.MetricTarget != MetricTargetNodePoolVMSS {
		return core.Invalid("invalid metric_target")
	}
	if i.MetricTarget == MetricTargetNodePoolVMSS && !safeName.MatchString(i.NodePool) {
		return core.Invalid("node_pool is required for nodepool_vmss")
	}
	if (i.MetricTarget == "" || i.MetricTarget == MetricTargetCluster) && i.NodePool != "" {
		return core.Invalid("node_pool is not valid for cluster metrics")
	}
	return nil
}
func (i HealthInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.HealthStatus != "" && !map[HealthStatus]bool{HealthAvailable: true, HealthUnavailable: true, HealthDegraded: true, HealthUnknown: true}[i.HealthStatus] {
		return core.Invalid("invalid health_status")
	}
	_, _, e := i.Resolve()
	return e
}
func (i DiagnosticSettingsInput) Validate() error { return validateAlias(i.Cluster) }
func (i ControlPlaneInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if !controlPlaneCategories[i.Category] {
		return core.Invalid("invalid control-plane category")
	}
	if i.Level != "" && (i.Category == "kube-audit" || i.Category == "kube-audit-admin") {
		return core.Invalid("audit categories do not support level")
	}
	if i.Level != "" && !map[string]bool{"info": true, "warning": true, "error": true}[i.Level] {
		return core.Invalid("invalid level")
	}
	_, _, e := i.Resolve()
	return e
}
func (i ApplicationTelemetryInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.Application == "" {
		return core.Invalid("application is required")
	}
	if !map[TelemetryTemplate]bool{TelemetryRequests: true, TelemetryDependencies: true, TelemetryExceptions: true, TelemetryTraces: true}[i.Template] {
		return core.Invalid("invalid telemetry template")
	}
	if i.Success != nil && i.Template != TelemetryRequests && i.Template != TelemetryDependencies {
		return core.Invalid("success is not valid for this template")
	}
	if i.MinimumSeverity != nil && i.Template != TelemetryTraces {
		return core.Invalid("minimum_severity is not valid for this template")
	}
	if i.MinimumSeverity != nil && (*i.MinimumSeverity < 0 || *i.MinimumSeverity > 4) {
		return core.Invalid("minimum_severity must be 0..4")
	}
	_, _, e := i.Resolve()
	return e
}
func (i AdvisorInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.Category != "" && !map[AdvisorCategory]bool{AdvisorCost: true, AdvisorHighAvailability: true, AdvisorPerformance: true, AdvisorSecurity: true}[i.Category] {
		return core.Invalid("invalid advisor category")
	}
	if i.Impact != "" && !map[string]bool{"High": true, "Medium": true, "Low": true}[i.Impact] {
		return core.Invalid("invalid impact")
	}
	return nil
}
func (i AdvisorReportInput) Validate() error {
	return AdvisorInput{Cluster: i.Cluster, Category: i.Category, Impact: i.Impact}.Validate()
}
func (i DetectorListInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.Category != "" && !detectorCategories[i.Category] {
		return core.Invalid("invalid detector category")
	}
	return nil
}
func (i DetectorReportInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if i.Detector == "" || strings.ContainsAny(i.Detector, "/\\?#") {
		return core.Invalid("invalid detector")
	}
	_, _, e := i.Resolve()
	return e
}
func (i DetectorCategoryReportInput) Validate() error {
	if e := validateAlias(i.Cluster); e != nil {
		return e
	}
	if !detectorCategories[i.Category] {
		return core.Invalid("invalid detector category")
	}
	if i.MaxDetectors == 0 {
		i.MaxDetectors = 5
	}
	if i.MaxDetectors < 1 || i.MaxDetectors > 10 {
		return core.Invalid("max_detectors must be 1..10")
	}
	_, _, e := i.Resolve()
	return e
}
func (i ControlPlaneCategory) String() string { return string(i) }
func (i MetricInterval) Valid() bool {
	return i == "" || i == "PT1M" || i == "PT5M" || i == "PT15M" || i == "PT30M" || i == "PT1H"
}
func (i DimensionMatch) String() string {
	return fmt.Sprintf("%s=%s", i.Name, strings.Join(i.Values, ","))
}
