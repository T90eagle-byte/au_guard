package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"example.org/auguard/internal/strictjson"
	"github.com/google/jsonschema-go/jsonschema"
)

var (
	ErrInvalidSchema = errors.New("invalid tool schema")
	ErrUnknownTool   = errors.New("unknown tool schema")
)

// ToolSchemas is immutable after construction. A later runtime can use it
// independently of the transport when authorizing and validating a proposal.
type ToolSchemas struct {
	tools map[string]registeredTool
}

type registeredTool struct {
	spec     ToolSpec
	resolved *jsonschema.Resolved
}

type objectSchema struct {
	Type                 string                  `json:"type"`
	Properties           map[string]scalarSchema `json:"properties"`
	Required             []string                `json:"required"`
	AdditionalProperties *bool                   `json:"additionalProperties"`
}

type scalarSchema struct {
	Type        string            `json:"type"`
	Description string            `json:"description,omitempty"`
	Enum        []json.RawMessage `json:"enum,omitempty"`
}

func CompileObjectSchema(raw json.RawMessage) (*jsonschema.Resolved, error) {
	var shape objectSchema
	if len(raw) > MaxValueBytes || strictjson.DecodeObject(raw, &shape) != nil ||
		shape.Type != "object" || shape.Properties == nil || shape.Required == nil ||
		shape.AdditionalProperties == nil || *shape.AdditionalProperties {
		return nil, ErrInvalidSchema
	}
	for _, property := range shape.Properties {
		switch property.Type {
		case "string", "boolean", "integer", "number":
		default:
			return nil, ErrInvalidSchema
		}
	}
	required := make(map[string]bool, len(shape.Required))
	for _, name := range shape.Required {
		if _, ok := shape.Properties[name]; !ok || required[name] {
			return nil, ErrInvalidSchema
		}
		required[name] = true
	}

	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, ErrInvalidSchema
	}
	// The strictly decoded subset has no reference keywords, and no loader is installed.
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, ErrInvalidSchema
	}
	return resolved, nil
}

func RegisterToolSchemas(specs []ToolSpec) (*ToolSchemas, error) {
	schemas := &ToolSchemas{tools: make(map[string]registeredTool, len(specs))}
	for _, spec := range specs {
		if !toolName.MatchString(spec.Name) || len(spec.Description) > MaxValueBytes ||
			!utf8.ValidString(spec.Description) {
			return nil, ErrInvalidSchema
		}
		if _, exists := schemas.tools[spec.Name]; exists {
			return nil, ErrInvalidSchema
		}
		resolved, err := CompileObjectSchema(spec.InputSchema)
		if err != nil {
			return nil, err
		}
		spec.InputSchema = bytes.Clone(spec.InputSchema)
		schemas.tools[spec.Name] = registeredTool{spec: spec, resolved: resolved}
	}
	return schemas, nil
}

func (s *ToolSchemas) Matches(spec ToolSpec) bool {
	tool, exists := s.tools[spec.Name]
	return exists && tool.spec.Description == spec.Description &&
		bytes.Equal(tool.spec.InputSchema, spec.InputSchema)
}

func (s *ToolSchemas) ValidateArguments(call ToolCall) error {
	tool, exists := s.tools[call.Name]
	if !exists {
		return ErrUnknownTool
	}
	if err := ValidateResponse(Response{Kind: KindToolCall, ToolCall: &call}); err != nil {
		return err
	}
	return ValidateObject(tool.resolved, call.Arguments)
}

// ValidateObject verifies a single JSON object from a buffer already limited by the caller.
func ValidateObject(schema *jsonschema.Resolved, raw []byte) error {
	var object map[string]any
	if strictjson.DecodeObject(raw, &object) != nil || schema.Validate(object) != nil {
		return ErrInvalidArguments
	}
	return nil
}
