package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/strictjson"
	"example.org/auguard/internal/tools"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	ClassRead     = "read"
	ClassWrite    = "write"
	ClassExternal = "external"
)

var (
	ErrDescriptor = errors.New("invalid_descriptor")
	ErrArguments  = errors.New("invalid_arguments")
	identifier    = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
)

type ToolDescriptor struct {
	Name, Class                  string
	InputSchema                  json.RawMessage
	Timeout                      time.Duration
	MaxResult                    int
	Idempotent, RequiresApproval bool
}

type Tool interface {
	Descriptor() ToolDescriptor
	Execute(context.Context, authn.Principal, json.RawMessage) (json.RawMessage, error)
}

type registered struct {
	descriptor ToolDescriptor
	tool       Tool
	schema     *jsonschema.Resolved
}

type Registry struct {
	tools map[string]registered
}

// Register configures the registry before its first use by a Runner.
func (r *Registry) Register(tool Tool) error {
	if tool == nil {
		return ErrDescriptor
	}
	d := tool.Descriptor()
	if !identifier.MatchString(d.Name) || d.Timeout < 100*time.Millisecond || d.Timeout > 10*time.Second ||
		d.MaxResult < 1 || d.MaxResult > providers.MaxValueBytes {
		return ErrDescriptor
	}
	switch d.Class {
	case ClassRead, ClassWrite, ClassExternal:
	default:
		return ErrDescriptor
	}
	if _, exists := r.tools[d.Name]; exists {
		return ErrDescriptor
	}
	schema, err := providers.CompileObjectSchema(d.InputSchema)
	if err != nil {
		return ErrDescriptor
	}
	d.InputSchema = bytes.Clone(d.InputSchema)
	if r.tools == nil {
		r.tools = make(map[string]registered)
	}
	r.tools[d.Name] = registered{descriptor: d, tool: tool, schema: schema}
	return nil
}

func (r *Registry) specs(p authn.Principal) []providers.ToolSpec {
	var specs []providers.ToolSpec
	for name, tool := range r.tools {
		if tool.allowed(p) {
			specs = append(specs, providers.ToolSpec{Name: name, InputSchema: bytes.Clone(tool.descriptor.InputSchema)})
		}
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	return specs
}

func (t registered) allowed(p authn.Principal) bool {
	d := t.descriptor
	switch {
	case d.Name == string(policy.ReadArtifact) && d.Class == ClassRead && !d.RequiresApproval:
		return policy.CanInvoke(p, policy.ReadArtifact)
	case d.Name == string(policy.MarkReviewed) && d.Class == ClassWrite && d.RequiresApproval && d.Idempotent:
		return policy.CanRequestApproval(p, policy.MarkReviewed)
	default:
		return false
	}
}

type readArgs struct {
	Path string `json:"path"`
}

func (t registered) decodeArgs(raw json.RawMessage) (any, error) {
	if len(raw) > providers.MaxValueBytes || providers.ValidateObject(t.schema, raw) != nil {
		return nil, ErrArguments
	}
	switch policy.Tool(t.descriptor.Name) {
	case policy.ReadArtifact:
		var args readArgs
		if strictjson.DecodeObject(raw, &args) != nil || tools.ValidateArtifactName(args.Path) != nil {
			return nil, ErrArguments
		}
		return args, nil
	case policy.MarkReviewed:
		args, err := tools.DecodeMarkReviewedArgs(raw)
		if err != nil {
			return nil, ErrArguments
		}
		return args, nil
	default:
		return nil, ErrDenied
	}
}
