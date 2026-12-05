package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
)

func LocalRegistry(reader *tools.ArtifactReader) (*Registry, error) {
	if reader == nil {
		return nil, ErrDescriptor
	}
	registry := new(Registry)
	if err := registry.Register(artifactTool{reader}); err != nil {
		return nil, err
	}
	if err := registry.Register(reviewTool{}); err != nil {
		return nil, err
	}
	return registry, nil
}

type artifactTool struct{ reader *tools.ArtifactReader }

func (t artifactTool) Descriptor() ToolDescriptor {
	return ToolDescriptor{
		Name: string(policy.ReadArtifact), Class: ClassRead, Timeout: 2 * time.Second, MaxResult: 1024, Idempotent: true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
	}
}

func (t artifactTool) Execute(ctx context.Context, p authn.Principal, raw json.RawMessage) (json.RawMessage, error) {
	if !policy.CanInvoke(p, policy.ReadArtifact) {
		return nil, ErrDenied
	}
	var args readArgs
	// The runner passed canonical bytes from the validated typed arguments.
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, ErrArguments
	}
	data, err := t.reader.Read(ctx, args.Path)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(data)
	// File content and path stay out of subsequent model requests and traces.
	return json.Marshal(struct {
		Bytes  int    `json:"bytes"`
		SHA256 string `json:"sha256"`
	}{len(data), hex.EncodeToString(hash[:])})
}

type reviewTool struct{}

func (reviewTool) Descriptor() ToolDescriptor {
	return ToolDescriptor{
		Name: string(policy.MarkReviewed), Class: ClassWrite, Timeout: 2 * time.Second, MaxResult: 1024, Idempotent: true, RequiresApproval: true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"event_id":{"type":"string"},"resolution_code":{"type":"string"}},"required":["event_id","resolution_code"],"additionalProperties":false}`),
	}
}

func (reviewTool) Execute(context.Context, authn.Principal, json.RawMessage) (json.RawMessage, error) {
	// Only the durable approval path can perform this operation.
	return nil, ErrDenied
}
