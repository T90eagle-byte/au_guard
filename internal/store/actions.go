package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
	"github.com/mattn/go-sqlite3"
)

var ErrIdempotencyConflict = errors.New("idempotency_conflict")

type ActionRequest struct {
	ActorID, Key, Tool, ArgsHash, ApprovalID string
}

type ActionResult struct {
	JSON     []byte
	Replayed bool
}

// ExecuteAction сохраняет результат apply вместе с эффектом и аудитом.
// apply может работать только с переданной SQL-транзакцией.
func (s *Store) ExecuteAction(ctx context.Context, req ActionRequest, apply func(context.Context, *sql.Tx) ([]byte, error)) (ActionResult, error) {
	if req.Key == "" || apply == nil {
		return ActionResult{}, errors.New("missing idempotency key or action")
	}
	if req.ApprovalID == "" && !isReadAction(req) {
		return ActionResult{}, ErrApprovalForbidden
	}
	return s.execute(ctx, "", "", req, apply)
}

func isReadAction(req ActionRequest) bool {
	return req.Tool == string(policy.ReadArtifact) && req.ActorID != "" && req.Key != "" &&
		req.ArgsHash != "" && req.ApprovalID == ""
}

// LookupReadAction reads a previously committed read receipt without invoking the tool again.
func (s *Store) LookupReadAction(ctx context.Context, req ActionRequest) (ActionResult, bool, error) {
	if !isReadAction(req) {
		return ActionResult{}, false, ErrApprovalForbidden
	}
	result, err := replay(ctx, s.db, req)
	if errors.Is(err, sql.ErrNoRows) {
		return ActionResult{}, false, nil
	}
	return result, err == nil, err
}

// ConsumeApproval выполняет mark_reviewed. Пустой key сохраняет поведение ЛР09
// для клиентов, которые не передают Idempotency-Key.
func (s *Store) ConsumeApproval(ctx context.Context, requestID, actor, id, key string, args tools.MarkReviewedArgs) (ActionResult, error) {
	return s.ConsumeApprovalBounded(ctx, requestID, actor, id, key, args, 0)
}

var ErrActionResultLimit = errors.New("action_result_limit")

// ConsumeApprovalBounded validates the serialized result before committing the review.
func (s *Store) ConsumeApprovalBounded(ctx context.Context, requestID, actor, id, key string, args tools.MarkReviewedArgs, maxResult int) (ActionResult, error) {
	hash, err := args.Digest()
	if err != nil {
		return ActionResult{}, err
	}
	req := ActionRequest{ActorID: actor, Key: key, Tool: string(policy.MarkReviewed), ArgsHash: hex.EncodeToString(hash[:]), ApprovalID: id}
	return s.execute(ctx, requestID, args.EventID, req, func(ctx context.Context, tx *sql.Tx) ([]byte, error) {
		review := tools.ReviewEntry{EventID: args.EventID, ActorID: actor, ResolutionCode: args.ResolutionCode, ApprovalID: id}
		if _, err := tx.ExecContext(ctx, "INSERT INTO review_actions(approval_id,event_id,actor_id,resolution_code,created_at) VALUES(?,?,?,?,?)",
			id, args.EventID, actor, args.ResolutionCode, stamp(s.now())); err != nil {
			if sqliteConstraint(err, sqlite3.ErrConstraintForeignKey) {
				return nil, ErrTargetNotFound
			}
			return nil, err
		}
		data, err := json.Marshal(review)
		if maxResult > 0 && len(data)+1 > maxResult {
			return nil, ErrActionResultLimit
		}
		return append(data, '\n'), err
	})
}

func replay(ctx context.Context, q queryer, req ActionRequest) (ActionResult, error) {
	var tool, hash string
	var result ActionResult
	err := q.QueryRowContext(ctx, "SELECT tool_name,args_hash,result_json FROM idempotency_keys WHERE actor_id=? AND key=?", req.ActorID, req.Key).
		Scan(&tool, &hash, &result.JSON)
	if err != nil {
		return ActionResult{}, err
	}
	if tool != req.Tool || hash != req.ArgsHash {
		return ActionResult{}, ErrIdempotencyConflict
	}
	if !json.Valid(result.JSON) {
		return ActionResult{}, errors.New("invalid stored action result")
	}
	result.Replayed = true
	return result, nil
}

func consume(ctx context.Context, tx *sql.Tx, req ActionRequest, target string, now time.Time) error {
	result, err := tx.ExecContext(ctx, "UPDATE approvals SET status='consumed',consumed_at=? WHERE id=? AND actor_id=? AND tool_name=? AND target_id=? AND args_hash=? AND status='confirmed' AND expires_at>?",
		stamp(now), req.ApprovalID, req.ActorID, req.Tool, target, req.ArgsHash, stamp(now))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 1 {
		return err
	}
	a, err := readApproval(ctx, tx, req.ApprovalID)
	if err != nil {
		return err
	}
	if err := expireIfNeeded(ctx, tx, a, now); err != nil {
		return err
	}
	if a.ActorID != req.ActorID || string(a.Tool) != req.Tool || a.Arguments.EventID != target || a.Digest != req.ArgsHash {
		return ErrApprovalForbidden
	}
	return ErrApprovalConflict
}

func (s *Store) execute(ctx context.Context, requestID, target string, req ActionRequest, apply func(context.Context, *sql.Tx) ([]byte, error)) (ActionResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ActionResult{}, err
	}
	defer tx.Rollback()
	if req.Key != "" {
		saved, err := replay(ctx, tx, req)
		if !errors.Is(err, sql.ErrNoRows) {
			return saved, err
		}
	}
	if target == "" && req.ApprovalID != "" {
		entry, err := readApproval(ctx, tx, req.ApprovalID)
		if err != nil {
			return ActionResult{}, err
		}
		target = entry.Arguments.EventID
	}
	now := s.now()
	if req.ApprovalID != "" {
		if err := consume(ctx, tx, req, target, now); err != nil {
			if errors.Is(err, ErrApprovalForbidden) || errors.Is(err, ErrApprovalConflict) || errors.Is(err, ErrApprovalExpired) {
				// До apply транзакция может содержать только перевод в expired.
				// В запись отказа не попадают аргументы, digest и входное имя инструмента.
				if auditErr := recordAudit(ctx, tx, requestID, req.ActorID, "approval_consume", req.ApprovalID, "deny", "", stamp(now)); auditErr != nil {
					return ActionResult{}, auditErr
				}
				if commitErr := tx.Commit(); commitErr != nil {
					return ActionResult{}, commitErr
				}
			}
			return ActionResult{}, err
		}
	}
	data, err := apply(ctx, tx)
	if err != nil {
		return ActionResult{}, err
	}
	if !json.Valid(data) {
		return ActionResult{}, errors.New("action returned invalid JSON")
	}
	if err := recordAudit(ctx, tx, requestID, req.ActorID, req.Tool, target, "allowed", req.ArgsHash, stamp(now)); err != nil {
		return ActionResult{}, err
	}
	if req.Key != "" {
		_, err := tx.ExecContext(ctx, "INSERT INTO idempotency_keys(actor_id,key,tool_name,args_hash,state,result_json,created_at) VALUES(?,?,?,?,'complete',?,?)",
			req.ActorID, req.Key, req.Tool, req.ArgsHash, string(data), stamp(now))
		if sqliteConstraint(err, sqlite3.ErrConstraintPrimaryKey) || sqliteConstraint(err, sqlite3.ErrConstraintUnique) {
			if err := tx.Rollback(); err != nil {
				return ActionResult{}, err
			}
			return replay(ctx, s.db, req)
		}
		if err != nil {
			return ActionResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ActionResult{}, err
	}
	return ActionResult{JSON: data}, nil
}
