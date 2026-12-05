package agent

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	storage "example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

func (s *run) read(ctx context.Context, p authn.Principal, tool registered, args []byte, req storage.ActionRequest, limit int) ([]byte, error) {
	if req.Key != "" {
		saved, found, err := s.runner.store.LookupReadAction(ctx, req)
		if err != nil {
			return nil, actionError(ctx, err)
		}
		if found {
			if len(saved.JSON) > limit {
				return nil, ErrResultLimit
			}
			return saved.JSON, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.result.ToolCalls++
	raw, err := tool.tool.Execute(ctx, p, args)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, tools.ErrArtifactTooLarge) {
		return nil, ErrResultLimit
	}
	if err != nil {
		return nil, ErrTool
	}
	data, err := boundedJSON(raw, limit)
	if err != nil || req.Key == "" {
		return data, err
	}
	saved, err := s.runner.store.ExecuteAction(ctx, req, func(context.Context, *sql.Tx) ([]byte, error) { return data, nil })
	if err != nil {
		return nil, actionError(ctx, err)
	}
	return saved.JSON, nil
}

// Resume is for an authenticated caller after the separate approval flow.
// The durable pending row is the only source of the review arguments.
func (r *Runner) Resume(ctx context.Context, p authn.Principal, pendingID, confirmedApprovalID string) (storage.ActionResult, error) {
	state := run{runner: r, id: rand.Text(), modelCase: "resume", started: time.Now()}
	event := TraceEvent{Kind: "policy", ToolName: string(policy.MarkReviewed)}
	if !policy.CanRequestApproval(p, policy.MarkReviewed) || pendingID == "" || confirmedApprovalID == "" {
		return storage.ActionResult{}, state.deny(event, ErrDenied)
	}
	tool, ok := r.registry.tools[string(policy.MarkReviewed)]
	if !ok || !tool.allowed(p) {
		return storage.ActionResult{}, state.deny(event, ErrDenied)
	}
	ctx, cancel := context.WithTimeout(ctx, tool.descriptor.Timeout)
	defer cancel()
	pending, err := r.store.GetAgentPending(ctx, pendingID)
	if err != nil {
		return storage.ActionResult{}, state.deny(event, actionError(ctx, err))
	}
	if pending.ActorID != p.ActorID {
		return storage.ActionResult{}, state.deny(event, ErrDenied)
	}
	approved, err := r.store.GetApproval(ctx, confirmedApprovalID)
	if err != nil {
		return storage.ActionResult{}, state.deny(event, actionError(ctx, err))
	}
	event.ArgsSHA256 = pending.Digest
	if approved.ActorID != pending.ActorID || approved.Tool != pending.Tool || approved.Digest != pending.Digest ||
		approved.ID != pending.ID {
		return storage.ActionResult{}, state.deny(event, ErrDenied)
	}
	event.PolicyDecision = "allow"
	if err := state.emit(event); err != nil {
		return storage.ActionResult{}, err
	}

	// ConsumeApproval uses the same transactional engine as ExecuteAction, with
	// the existing typed review callback and exactly one SQLite effect.
	key := "agent-review:" + digest([]byte(pending.ID))
	result, err := r.store.ConsumeApprovalBounded(ctx, state.id, p.ActorID, approved.ID, key, pending.Arguments, tool.descriptor.MaxResult)
	if err != nil {
		return storage.ActionResult{}, state.deny(event, actionError(ctx, err))
	}
	if len(result.JSON) > tool.descriptor.MaxResult {
		return storage.ActionResult{}, state.deny(event, ErrResultLimit)
	}
	event.Kind = "tool_result"
	if result.Replayed {
		event.Kind = "replay"
	}
	event.EffectID = key
	event.ResultBytes = len(result.JSON)
	return result, state.emit(event)
}

func actionError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, storage.ErrApprovalForbidden), errors.Is(err, storage.ErrApprovalNotFound):
		return ErrDenied
	case errors.Is(err, storage.ErrApprovalConflict):
		return storage.ErrApprovalConflict
	case errors.Is(err, storage.ErrApprovalExpired):
		return storage.ErrApprovalExpired
	case errors.Is(err, storage.ErrActionResultLimit):
		return ErrResultLimit
	case errors.Is(err, storage.ErrIdempotencyConflict):
		return storage.ErrIdempotencyConflict
	default:
		return ErrTool
	}
}
