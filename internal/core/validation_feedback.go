package core

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// validationFeedback uses schema-owned field names and constraints only. The
// validator's error text may contain user values, so it must never be returned.
func validationFeedback(root *jsonschema.Schema, value map[string]any) error {
	var visit func(*jsonschema.Schema, any, string, int) error
	visit = func(schema *jsonschema.Schema, value any, path string, depth int) error {
		if schema == nil || depth > 8 {
			return Invalid("arguments do not match the selected action schema")
		}
		for schema.Ref != "" {
			next := root.Defs[strings.TrimPrefix(schema.Ref, "#/$defs/")]
			if next == nil || depth > 8 {
				return Invalid("arguments do not match the selected action schema")
			}
			schema = next
			depth++
		}
		if fields, ok := value.(map[string]any); ok && len(schema.Properties) > 0 {
			for _, name := range schema.Required {
				if _, present := fields[name]; !present {
					return Invalid("%s.%s is required", path, name)
				}
			}
			names := make([]string, 0, len(schema.Properties))
			for name := range schema.Properties {
				names = append(names, name)
			}
			slices.Sort(names)
			for name := range fields {
				if _, known := schema.Properties[name]; !known && schema.AdditionalProperties != nil && schema.AdditionalProperties.Not != nil {
					return Invalid("%s contains an unexpected field; allowed fields: %s", path, strings.Join(names, ", "))
				}
			}
			for _, name := range names {
				if child, present := fields[name]; present {
					node := *schema.Properties[name]
					node.Defs = root.Defs
					validator, err := node.Resolve(nil)
					if err == nil && validator.Validate(child) != nil {
						return visit(schema.Properties[name], child, path+"."+name, depth+1)
					}
				}
			}
		}
		if array, ok := value.([]any); ok && schema.Items != nil {
			node := *schema.Items
			node.Defs = root.Defs
			validator, err := node.Resolve(nil)
			if err == nil {
				for i, item := range array {
					if validator.Validate(item) != nil {
						return visit(schema.Items, item, path+"["+strconv.Itoa(i)+"]", depth+1)
					}
				}
			}
		}
		constraints := []string{}
		if schema.Type != "" {
			constraints = append(constraints, "type="+schema.Type)
		}
		if len(schema.Types) > 0 {
			constraints = append(constraints, "type="+strings.Join(schema.Types, "|"))
		}
		if len(schema.Enum) > 0 {
			constraints = append(constraints, fmt.Sprint("allowed=", schema.Enum))
		}
		if schema.Minimum != nil {
			constraints = append(constraints, fmt.Sprint("minimum=", *schema.Minimum))
		}
		if schema.Maximum != nil {
			constraints = append(constraints, fmt.Sprint("maximum=", *schema.Maximum))
		}
		if schema.MinLength != nil {
			constraints = append(constraints, fmt.Sprint("min_length=", *schema.MinLength))
		}
		if schema.MaxLength != nil {
			constraints = append(constraints, fmt.Sprint("max_length=", *schema.MaxLength))
		}
		if schema.Pattern != "" {
			constraints = append(constraints, "format="+schema.Pattern)
		}
		if len(constraints) == 0 {
			return Invalid("%s does not match the selected action schema", path)
		}
		return Invalid("%s is invalid; %s", path, strings.Join(constraints, "; "))
	}
	return visit(root, value, "arguments", 0)
}
