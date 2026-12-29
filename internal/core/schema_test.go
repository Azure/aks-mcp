package core

import (
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestAggregationEnumValidatesArrayItems(t *testing.T) {
	for _, nullable := range []bool{false, true} {
		items := &jsonschema.Schema{Type: "string"}
		property := &jsonschema.Schema{Type: "array", Items: items}
		if nullable {
			property.Type = ""
			property.Types = []string{"null", "array"}
		}
		schema := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"aggregations": property}}
		operationSchema(schema, "aks_metrics_get")
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, values := range [][]any{{"Average"}, {"Minimum", "Maximum"}} {
			if err := resolved.Validate(map[string]any{"aggregations": values}); err != nil {
				t.Fatalf("valid aggregation array rejected (nullable=%v): %v", nullable, err)
			}
		}
		for _, value := range []any{[]any{"Average", "arbitrary"}, "Average", []any{123}} {
			if err := resolved.Validate(map[string]any{"aggregations": value}); err == nil {
				t.Fatalf("invalid aggregation accepted: %v", value)
			}
		}
	}
}
