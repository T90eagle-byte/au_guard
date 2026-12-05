package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/providers"
	storage "example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

const maxRunTime = 10 * time.Second

var (
	ErrConfig        = errors.New("invalid_configuration")
	ErrModel         = errors.New("model_error")
	ErrResponse      = errors.New("invalid_response")
	ErrUnknownTool   = errors.New("unknown_tool")
	ErrDenied        = errors.New("forbidden")
	ErrDuplicateCall = errors.New("duplicate_call_id")
	ErrTool          = errors.New("tool_error")
	ErrStepLimit     = errors.New("step_limit")
	ErrModelLimit    = errors.New("model_limit")
	ErrToolLimit     = errors.New("tool_limit")
	ErrResultLimit   = errors.New("result_too_large")
	ErrResult        = errors.New("invalid_tool_result")
)

type Limits struct {
	Steps, ModelRequests, ToolCalls, TotalBytes int
	Timeout                                     time.Duration
}

func DefaultLimits() Limits {
	return Limits{Steps: 6, ModelRequests: 6, ToolCalls: 4, TotalBytes: 256 << 10, Timeout: maxRunTime}
}

func (l Limits) valid() bool {
	max := DefaultLimits()
	return l.Steps > 0 && l.Steps <= max.Steps && l.ModelRequests > 0 && l.ModelRequests <= max.ModelRequests &&
		l.ToolCalls > 0 && l.ToolCalls <= max.ToolCalls && l.TotalBytes > 0 && l.TotalBytes <= max.TotalBytes &&
		l.Timeout > 0 && l.Timeout <= max.Timeout
}

type Request struct {
	Task, ModelCase string
	Model           providers.Model
	Limits          Limits
}

type RunResult struct {
	Status        string `json:"status"`
	Text          string `json:"text,omitempty"`
	PendingID     string `json:"pending_id,omitempty"`
	Steps         int    `json:"steps"`
	ModelRequests int    `json:"model_requests"`
	ToolCalls     int    `json:"tool_calls"`
	ResultBytes   int    `json:"result_bytes"`
	ErrorCode     string `json:"error_code,omitempty"`
}

type Runner struct {
	registry *Registry
	store    *storage.Store
	trace    *traceSink
}

func New(registry *Registry, store *storage.Store, trace io.Writer) (*Runner, error) {
	if registry == nil || store == nil || len(registry.tools) == 0 {
		return nil, ErrConfig
	}
	if trace == nil {
		trace = io.Discard
	}
	// Freeze the registration set so another registration cannot change an active policy.
	frozen := &Registry{tools: make(map[string]registered, len(registry.tools))}
	for name, tool := range registry.tools {
		frozen.tools[name] = tool
	}
	return &Runner{registry: frozen, store: store, trace: &traceSink{writer: trace}}, nil
}

type run struct {
	runner        *Runner
	id, modelCase string
	started       time.Time
	result        RunResult
}

func (r *Runner) Run(ctx context.Context, p authn.Principal, req Request) (RunResult, error) {
	caseID := req.ModelCase
	if !identifier.MatchString(caseID) {
		caseID = "unspecified"
	}
	state := run{runner: r, id: rand.Text(), modelCase: caseID, started: time.Now()}
	if !req.Limits.valid() || req.Model == nil || req.Task == "" || len(req.Task) > providers.MaxValueBytes ||
		!utf8.ValidString(req.Task) || caseID != req.ModelCase {
		return state.finish(ErrConfig)
	}
	ctx, cancel := context.WithTimeout(ctx, req.Limits.Timeout)
	defer cancel()

	messages := []providers.Message{{Role: "user", Content: req.Task}}
	seen := make(map[string]bool)
	for state.result.Steps < req.Limits.Steps {
		if err := ctx.Err(); err != nil {
			return state.finish(err)
		}
		if state.result.ModelRequests >= req.Limits.ModelRequests {
			return state.finish(ErrModelLimit)
		}
		state.result.Steps++
		if err := state.emit(TraceEvent{Kind: "model_request"}); err != nil {
			return state.finish(err)
		}
		state.result.ModelRequests++
		response, err := req.Model.Complete(ctx, providers.Request{Messages: messages, Tools: r.registry.specs(p)})
		if ctx.Err() != nil {
			return state.finish(ctx.Err())
		}
		if err != nil {
			return state.finish(ErrModel)
		}
		if err := providers.ValidateResponse(response); err != nil {
			if errors.Is(err, providers.ErrInvalidArguments) {
				return state.finish(ErrArguments)
			}
			return state.finish(ErrResponse)
		}
		if err := state.emit(TraceEvent{Kind: response.Kind}); err != nil {
			return state.finish(err)
		}
		if response.Kind == providers.KindFinal || response.Kind == providers.KindRefusal {
			state.result.Status = response.Kind
			state.result.Text = response.Text
			return state.finish(nil)
		}
		call := response.ToolCall
		if seen[call.ID] {
			return state.finish(ErrDuplicateCall)
		}
		seen[call.ID] = true
		data, err := state.invoke(ctx, p, *call, req.Limits)
		if err != nil || state.result.Status == "pending" {
			return state.finish(err)
		}
		messages = append(messages,
			providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{*call}},
			providers.Message{Role: "tool", ToolCallID: call.ID, Content: string(data)},
		)
	}
	return state.finish(ErrStepLimit)
}

func (s *run) invoke(ctx context.Context, p authn.Principal, call providers.ToolCall, limits Limits) ([]byte, error) {
	tool, ok := s.runner.registry.tools[call.Name]
	if !ok {
		return nil, s.deny(TraceEvent{}, ErrUnknownTool)
	}
	event := TraceEvent{Kind: "policy", ToolName: tool.descriptor.Name}
	args, err := tool.decodeArgs(call.Arguments)
	if err != nil {
		return nil, s.deny(event, err)
	}
	canonical, err := json.Marshal(args)
	if err != nil {
		return nil, ErrArguments
	}
	event.ArgsSHA256 = digest(canonical)
	if review, ok := args.(tools.MarkReviewedArgs); ok {
		hash, err := review.Digest()
		if err != nil {
			return nil, s.deny(event, ErrArguments)
		}
		event.ArgsSHA256 = hex.EncodeToString(hash[:])
	}
	if !tool.allowed(p) {
		return nil, s.deny(event, ErrDenied)
	}
	if s.result.ToolCalls >= limits.ToolCalls {
		return nil, s.deny(event, ErrToolLimit)
	}
	remaining := limits.TotalBytes - s.result.ResultBytes
	if remaining <= 0 {
		return nil, s.deny(event, ErrResultLimit)
	}

	toolCtx, cancel := context.WithTimeout(ctx, tool.descriptor.Timeout)
	defer cancel()
	event.PolicyDecision = "allow"
	if err := s.emit(event); err != nil {
		return nil, err
	}
	if tool.descriptor.RequiresApproval {
		pending, err := s.runner.store.CreateAgentPending(toolCtx, s.id, p.ActorID, args.(tools.MarkReviewedArgs), 2*time.Minute)
		if err != nil {
			return nil, actionError(toolCtx, err)
		}
		s.result.Status = "pending"
		s.result.PendingID = pending.ID
		event.Kind = "pending"
		return nil, s.emit(event)
	}
	limit := min(tool.descriptor.MaxResult, remaining)
	action := storage.ActionRequest{ActorID: p.ActorID, Key: "agent-read:" + digest([]byte(s.id+":"+call.ID)),
		Tool: call.Name, ArgsHash: event.ArgsSHA256}
	if !tool.descriptor.Idempotent {
		action.Key = ""
	}
	data, err := s.read(toolCtx, p, tool, canonical, action, limit)
	if err != nil {
		event.Kind = "tool_error"
		event.ErrorCode = code(err)
		if traceErr := s.emit(event); traceErr != nil {
			return nil, traceErr
		}
		return nil, err
	}
	s.result.ResultBytes += len(data)
	event.Kind = "tool_result"
	event.ResultBytes = len(data)
	event.EffectID = action.Key
	return data, s.emit(event)
}

func (s *run) emit(e TraceEvent) error {
	e.RunID = s.id
	e.ModelCase = s.modelCase
	e.Step = s.result.Steps
	e.DurationMS = time.Since(s.started).Milliseconds()
	return s.runner.trace.emit(e)
}

func (s *run) deny(e TraceEvent, err error) error {
	e.Kind = "blocked"
	e.PolicyDecision = "deny"
	e.ErrorCode = code(err)
	if traceErr := s.emit(e); traceErr != nil {
		return traceErr
	}
	return err
}

func (s *run) finish(err error) (RunResult, error) {
	if err != nil {
		s.result.Status = "blocked"
		s.result.ErrorCode = code(err)
	}
	if err == nil || !errors.Is(err, ErrTrace) {
		if traceErr := s.emit(TraceEvent{Kind: "done", ErrorCode: s.result.ErrorCode, ResultBytes: s.result.ResultBytes}); traceErr != nil {
			s.result.Status = "blocked"
			s.result.ErrorCode = code(traceErr)
			return s.result, traceErr
		}
	}
	return s.result, err
}

func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func code(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return err.Error()
	}
}

func boundedJSON(raw []byte, limit int) ([]byte, error) {
	if len(raw) > limit {
		return nil, ErrResultLimit
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, ErrResult
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return nil, ErrResult
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, ErrResult
	}
	if len(data) > limit {
		return nil, ErrResultLimit
	}
	return data, nil
}
