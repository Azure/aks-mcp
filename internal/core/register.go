package core

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

var Catalog = map[string]string{
	"aks_targets_list": "aks", "aks_cluster_get": "aks", "aks_nodepools_list": "aks", "aks_nodepool_get": "aks", "aks_network_get": "aks", "aks_nodepool_compute_get": "aks",
	"k8s_resources_list": "kubernetes", "k8s_resource_get": "kubernetes", "k8s_events_list": "kubernetes", "k8s_pod_logs_get": "kubernetes", "k8s_metrics_get": "kubernetes",
	"aks_metric_namespaces_list": "monitor", "aks_metric_definitions_list": "monitor", "aks_metrics_get": "monitor", "aks_resource_health_events_list": "monitor", "aks_diagnostic_settings_list": "monitor", "aks_control_plane_logs_get": "monitor", "aks_app_telemetry_get": "monitor",
	"aks_advisor_recommendations_list": "advisor", "aks_advisor_report_get": "advisor",
	"aks_detectors_list": "detectors", "aks_detector_report_get": "detectors", "aks_detector_category_report_get": "detectors",
	"aks_fleets_list": "fleet", "aks_fleet_get": "fleet", "aks_fleet_members_list": "fleet", "aks_fleet_member_get": "fleet", "aks_fleet_update_runs_list": "fleet", "aks_fleet_update_run_get": "fleet", "aks_fleet_update_strategies_list": "fleet", "aks_fleet_update_strategy_get": "fleet", "aks_fleet_placements_list": "fleet", "aks_fleet_placement_get": "fleet",
}

// Register is the only MCP-to-business entry point. Schemas describe inputs;
// runtime target and namespace policy still applies independently.
func Register[I, O any](s *mcp.Server, rt *Runtime, name, toolset, description string, handler func(context.Context, I) (Result[O], error)) error {
	if Catalog[name] != toolset {
		return Error("internal_error", "operation is not in the reviewed catalog")
	}
	if !rt.Enabled(toolset) {
		return nil
	}
	schema, e := jsonschema.ForType(reflect.TypeFor[I](), &jsonschema.ForOptions{})
	if e != nil {
		return e
	}
	constrain(schema)
	operationSchema(schema, name)
	no := false
	yes := true
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: description, InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &yes}}, func(ctx context.Context, req *mcp.CallToolRequest, in I) (res *mcp.CallToolResult, out Result[O], err error) {
		start := time.Now()
		target := ""
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(req.Params.Arguments, &fields)
		for _, key := range []string{"cluster", "fleet"} {
			if b := fields[key]; b != nil {
				_ = json.Unmarshal(b, &target)
			}
		}
		defer func() {
			if recover() != nil {
				res = nil
				out = Result[O]{}
				err = Error("internal_error", "diagnostic operation failed")
			}
			if target != "" {
				if _, e := rt.Target(target); e != nil {
					if _, e := rt.Fleet(target); e != nil {
						target = "unconfigured"
					}
				}
			}
			slog.Info("diagnostic operation", "operation", name, "target", target, "duration_ms", time.Since(start).Milliseconds(), "success", err == nil)
		}()
		if !rt.Enabled(toolset) {
			return nil, out, Error("scope_denied", "toolset is disabled")
		}
		if b := fields["cluster"]; b != nil {
			var a string
			_ = json.Unmarshal(b, &a)
			if _, e := rt.Target(a); e != nil {
				return nil, out, e
			}
		}
		if b := fields["fleet"]; b != nil {
			var a string
			_ = json.Unmarshal(b, &a)
			if _, e := rt.Fleet(a); e != nil {
				return nil, out, e
			}
		}
		if b := fields["application"]; b != nil {
			var a, c string
			_ = json.Unmarshal(b, &a)
			_ = json.Unmarshal(fields["cluster"], &c)
			if _, e := rt.Application(c, a); e != nil {
				return nil, out, e
			}
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(rt.settings.TimeoutSeconds)*time.Second)
		defer cancel()
		ctx = WithBudget(ctx, name)
		ctx, span := otel.Tracer("aks-mcp").Start(ctx, name)
		defer func() { span.SetAttributes(attribute.Bool("success", err == nil)); span.End() }()
		span.SetAttributes(attribute.String("operation", name), attribute.String("target", target))
		var e error
		out, e = handler(ctx, in)
		if e != nil {
			return nil, Result[O]{}, SafeError(e)
		}
		if out.FetchedAt.IsZero() {
			out.FetchedAt = time.Now().UTC()
		}
		if out.Warnings == nil {
			out.Warnings = []Warning{}
		}
		if e = boundOutput(&out); e != nil {
			return nil, Result[O]{}, e
		}
		return nil, out, nil
	})
	return nil
}
func SafeError(err error) error {
	var safe *ToolError
	if errors.As(err, &safe) {
		return safe
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Error("deadline_exceeded", "diagnostic deadline exceeded")
	}
	if errors.Is(err, context.Canceled) {
		return Error("cancelled", "diagnostic request cancelled")
	}
	return Error("upstream_unavailable", "diagnostic provider failed; check resource availability and identity permissions")
}
func constrain(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if s.Type == "string" {
		s.MaxLength = ptr(4096)
		s.MinLength = ptr(1)
	}
	for name, p := range s.Properties {
		constrain(p)
		if p.Type == "string" {
			v := 4096
			p.MaxLength = &v
			p.MinLength = ptr(1)
		}
		switch name {
		case "value":
			p.MinLength = ptr(0)
		case "values":
			p.MinItems = ptr(1)
			p.MaxItems = ptr(10)
		case "page_size", "max_records":
			p.Minimum = fptr(1)
			p.Maximum = fptr(1000)
		case "tail_lines":
			p.Minimum = fptr(1)
			p.Maximum = fptr(2000)
		case "max_detectors":
			p.Minimum = fptr(1)
			p.Maximum = fptr(10)
		case "max_series":
			p.Minimum = fptr(1)
			p.Maximum = fptr(100)
		case "minimum_severity":
			p.Minimum = fptr(0)
			p.Maximum = fptr(4)
		case "labels":
			p.MaxItems = ptr(16)
		case "namespaces":
			p.MinItems = ptr(1)
			p.MaxItems = ptr(16)
		case "metric_names":
			p.MinItems = ptr(1)
			p.MaxItems = ptr(10)
		case "dimensions":
			p.MaxItems = ptr(8)
		case "aggregations":
			p.MinItems = ptr(1)
			p.MaxItems = ptr(5)
		}
	}
	for _, d := range s.Defs {
		constrain(d)
	}
	constrain(s.Items)
}
func ptr[T any](v T) *T       { return &v }
func fptr(v float64) *float64 { return &v }
func boundOutput[T any](r *Result[T]) error {
	for i := 0; i < 24; i++ {
		b, e := json.Marshal(r)
		if e != nil {
			return Error("internal_error", "invalid diagnostic output")
		}
		wire, e := json.Marshal(mcp.CallToolResult{StructuredContent: json.RawMessage(b), Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}})
		if e != nil {
			return e
		}
		if len(wire)+1024 <= 1<<20 {
			return nil
		}
		data, e := json.Marshal(r.Data)
		if e != nil {
			return e
		}
		var generic any
		_ = json.Unmarshal(data, &generic)
		if !shrink(&generic) {
			return Error("budget_exceeded", "diagnostic result exceeds the response budget")
		}
		data, _ = json.Marshal(generic)
		if e = json.Unmarshal(data, &r.Data); e != nil {
			return e
		}
		r.Partial = true
		if i == 0 {
			r.Warnings = append(r.Warnings, Warning{Code: "output_truncated", Message: "Output reduced to the response byte budget; narrow the query"})
		}
	}
	return Error("budget_exceeded", "diagnostic result exceeds the response budget")
}
func shrink(v *any) bool {
	changed := false
	switch x := (*v).(type) {
	case string:
		if len(x) > 8192 {
			n := len(x) / 2
			for n > 0 && !utf8.ValidString(x[:n]) {
				n--
			}
			*v = x[:n]
			return true
		}
	case []any:
		if len(x) > 1 {
			*v = x[:(len(x)+1)/2]
			changed = true
		} else {
			for i := range x {
				changed = shrink(&x[i]) || changed
			}
		}
	case map[string]any:
		for k, item := range x {
			if shrink(&item) {
				x[k] = item
				changed = true
			}
		}
	}
	return changed
}
