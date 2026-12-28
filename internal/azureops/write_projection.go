package azureops

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"

	"github.com/Azure/aks-mcp/internal/core"
)

// Generated from AKS 2024-10-01 and Fleet 2024-04-01 definitions, including inherited
// and nested schemas. Source URLs/hashes live in the artifact. Regenerate with
// scripts/generate-arm-write-shapes.py; no runtime schema fetching is allowed.
//
//go:embed write_projection_schema.json
var writeProjectionJSON []byte

type writeShape struct {
	Type       string                 `json:"type"`
	Properties map[string]*writeShape `json:"properties,omitempty"`
	Required   []string               `json:"required,omitempty"`
	Items      *writeShape            `json:"items,omitempty"`
	Additional *writeShape            `json:"additionalProperties,omitempty"`
}

var writeShapes = func() map[string]*writeShape {
	var artifact struct {
		Schemas map[string]*writeShape `json:"schemas"`
	}
	if e := json.Unmarshal(writeProjectionJSON, &artifact); e != nil {
		panic("invalid embedded ARM write schemas")
	}
	return artifact.Schemas
}()

func projectAKSWrite(raw []byte, nodePool bool) (map[string]any, error) {
	return projectAKSWriteMode(raw, nodePool, false)
}

func projectAKSWriteMode(raw []byte, nodePool, rejectUnknown bool) (map[string]any, error) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, core.Invalid("invalid AKS resource JSON")
	}
	name := "ManagedCluster"
	if nodePool {
		name = "AgentPool"
	}
	out, e := projectWriteValueMode(value, writeShapes[name], rejectUnknown)
	if e != nil {
		return nil, core.Invalid("AKS resource does not match the fixed writable schema: %s", e)
	}
	object, ok := out.(map[string]any)
	if !ok {
		return nil, core.Invalid("AKS resource must be an object")
	}
	if props, ok := object["properties"].(map[string]any); !ok || props == nil {
		return nil, core.Invalid("AKS resource requires properties")
	}
	if !nodePool {
		if location, ok := object["location"].(string); !ok || location == "" {
			return nil, core.Invalid("cluster profile requires location")
		}
	}
	return object, nil
}

func projectWriteValueMode(value any, shape *writeShape, rejectUnknown bool) (any, error) {
	if shape == nil {
		return nil, fmt.Errorf("missing writable shape")
	}
	switch shape.Type {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expected object")
		}
		result := map[string]any{}
		for key, v := range object {
			child, known := shape.Properties[key]
			if !known {
				child = shape.Additional
			}
			if child == nil && rejectUnknown {
				return nil, fmt.Errorf("unsupported property in profile")
			}
			if child == nil || v == nil {
				continue
			}
			projected, e := projectWriteValueMode(v, child, rejectUnknown)
			if e != nil {
				return nil, e
			}
			result[key] = projected
		}
		for _, required := range shape.Required {
			if _, ok := result[required]; !ok {
				return nil, fmt.Errorf("required writable property is missing")
			}
		}
		return result, nil
	case "array":
		items, ok := value.([]any)
		if !ok {
			return nil, fmt.Errorf("expected array")
		}
		result := make([]any, 0, len(items))
		for _, v := range items {
			projected, e := projectWriteValueMode(v, shape.Items, rejectUnknown)
			if e != nil {
				return nil, e
			}
			result = append(result, projected)
		}
		return result, nil
	case "string":
		if _, ok := value.(string); !ok {
			return nil, fmt.Errorf("expected string")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return nil, fmt.Errorf("expected boolean")
		}
	case "integer":
		n, ok := value.(float64)
		if !ok || math.Trunc(n) != n {
			return nil, fmt.Errorf("expected integer")
		}
	case "number":
		if _, ok := value.(float64); !ok {
			return nil, fmt.Errorf("expected number")
		}
	default:
		return nil, fmt.Errorf("unsupported writable schema type")
	}
	return value, nil
}
