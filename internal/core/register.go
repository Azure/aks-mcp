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

// registeredOperation holds a strict per-action contract, independent of the public
// grouped schema. A group never accepts a union of arbitrary action parameters.
type registeredOperation struct {
	spec   OperationSpec
	schema *jsonschema.Schema
	call   func(context.Context, json.RawMessage) (*mcp.CallToolResult, error)
}

// Register keeps internal operation IDs stable for authorization, budgets and
// cursors while advertising a small number of domain tools.
func Register[I, O any](s *mcp.Server, rt *Runtime, name, toolset, description string, handler func(context.Context, I) (Result[O], error)) error {
	spec, ok := Operations[name]
	if !ok || spec.Toolset != toolset {
		return Error("internal_error", "operation is not in the reviewed catalog")
	}
	if !rt.Enabled(toolset) || accessRank(rt.settings.AccessLevel) < accessRank(spec.Access) {
		return nil
	}
	schema, e := jsonschema.ForType(reflect.TypeFor[I](), &jsonschema.ForOptions{})
	if e != nil {
		return e
	}
	constrain(schema)
	operationSchema(schema, name)
	inputValidator, e := schema.Resolve(nil)
	if e != nil {
		return e
	}
	outputSchema, e := jsonschema.ForType(reflect.TypeFor[Result[O]](), &jsonschema.ForOptions{})
	if e != nil {
		return e
	}
	outputValidator, e := outputSchema.Resolve(nil)
	if e != nil {
		return e
	}
	entry := registeredOperation{spec: spec, schema: schema}
	entry.call = func(ctx context.Context, raw json.RawMessage) (result *mcp.CallToolResult, err error) {
		start := time.Now()
		target := ""
		defer func() {
			if recover() != nil {
				result = nil
				err = Error("internal_error", "operation failed")
			}
			slog.Info("operation", "operation", name, "target", target, "duration_ms", time.Since(start).Milliseconds(), "success", err == nil)
		}()
		var fields map[string]any
		if e := json.Unmarshal(raw, &fields); e != nil || fields == nil {
			return nil, Invalid("arguments must be an object")
		}
		if e := inputValidator.Validate(fields); e != nil {
			return nil, validationFeedback(schema, fields)
		}
		for _, key := range []string{"cluster", "fleet"} {
			if alias, ok := fields[key].(string); ok {
				if key == "cluster" {
					if _, e := rt.Target(alias); e != nil {
						return nil, e
					}
				} else {
					if _, e := rt.Fleet(alias); e != nil {
						return nil, e
					}
				}
				// Fleet mutations can also reference a member cluster. The primary target
				// is always the fleet when present.
				if key == "fleet" || spec.Toolset != "fleet" {
					target = alias
				}
			}
		}
		if alias, ok := fields["application"].(string); ok {
			cluster, _ := fields["cluster"].(string)
			if _, e := rt.Application(cluster, alias); e != nil {
				return nil, e
			}
		}
		if e := rt.Authorize(name, target); e != nil {
			return nil, e
		}
		var in I
		if e := json.Unmarshal(raw, &in); e != nil {
			return nil, Invalid("invalid typed arguments")
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(rt.settings.TimeoutSeconds)*time.Second)
		defer cancel()
		ctx = WithBudget(ctx, name)
		ctx, span := otel.Tracer("aks-mcp").Start(ctx, name)
		defer func() {
			if recover() != nil {
				result = nil
				err = Error("internal_error", "operation failed")
			}
			span.SetAttributes(attribute.Bool("success", err == nil))
			span.End()
		}()
		span.SetAttributes(attribute.String("operation", name), attribute.String("target", target))
		out, e := handler(ctx, in)
		if e != nil {
			return nil, SafeError(e)
		}
		if out.FetchedAt.IsZero() {
			out.FetchedAt = time.Now().UTC()
		}
		if out.Warnings == nil {
			out.Warnings = []Warning{}
		}
		if e := boundOutput(&out); e != nil {
			return nil, e
		}
		data, e := json.Marshal(out)
		if e != nil {
			return nil, Error("internal_error", "invalid operation output")
		}
		var generic any
		if e = json.Unmarshal(data, &generic); e != nil {
			return nil, e
		}
		if e = outputValidator.Validate(generic); e != nil {
			return nil, Error("internal_error", "output does not match the operation contract")
		}
		return &mcp.CallToolResult{StructuredContent: json.RawMessage(data), Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil
	}
	if rt.groups == nil {
		rt.groups = map[string]map[string]registeredOperation{}
	}
	if rt.groups[spec.Tool] == nil {
		rt.groups[spec.Tool] = map[string]registeredOperation{}
	}
	rt.groups[spec.Tool][spec.Action] = entry
	return registerGroup(s, rt, spec.Tool)
}

func registerGroup(s *mcp.Server, rt *Runtime, name string) error {
	// Copy the registry so the handler's contract remains immutable after publish.
	actions := map[string]registeredOperation{}
	for action, entry := range rt.groups[name] {
		actions[action] = entry
	}
	schema, e := groupSchema(name, actions)
	if e != nil {
		return e
	}
	readonly := true
	for _, entry := range actions {
		readonly = readonly && entry.spec.Access == "readonly"
	}
	tool := &mcp.Tool{Name: name, Description: groupDescriptions[name], InputSchema: schema, OutputSchema: publicOutputSchema,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readonly, DestructiveHint: ptr(!readonly), IdempotentHint: readonly, OpenWorldHint: ptr(true)}}
	s.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var fields map[string]json.RawMessage
		rawArguments := req.Params.Arguments
		if len(rawArguments) == 0 {
			rawArguments = json.RawMessage(`{}`)
		}
		if e := json.Unmarshal(rawArguments, &fields); e != nil || fields == nil {
			return toolFailure(Invalid("arguments must be an object")), nil
		}
		selector := "action"
		if name == "aks_targets" {
			selector = "kind"
		}
		action := ""
		if _, single := actions[""]; !single {
			raw, ok := fields[selector]
			if !ok && name == "aks_targets" {
				action = "cluster"
			} else if !ok || json.Unmarshal(raw, &action) != nil {
				return toolFailure(Invalid("a valid %s is required", selector)), nil
			}
			delete(fields, selector)
		}
		entry, ok := actions[action]
		if !ok {
			return toolFailure(Invalid("unknown or unavailable action")), nil
		}
		raw, e := json.Marshal(fields)
		if e != nil {
			return nil, e
		}
		result, e := entry.call(ctx, raw)
		if e != nil {
			return toolFailure(SafeError(e)), nil
		}
		return result, nil
	})
	return nil
}

func toolFailure(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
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
		case "request_id":
			p.Pattern = `^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`
			p.MaxLength = ptr(36)
		case "replicas", "count", "min_count", "max_count":
			p.Minimum = fptr(0)
			p.Maximum = fptr(10000)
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
