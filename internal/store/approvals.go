package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
)

const (
	Pending    = "pending"
	Confirmed  = "confirmed"
	Consumed   = "consumed"
	Expired    = "expired"
	Canceled   = "canceled"
	dbCanceled = "cancelled"
)

var (
	ErrApprovalNotFound  = errors.New("approval_not_found")
	ErrApprovalConflict  = errors.New("approval_conflict")
	ErrApprovalExpired   = errors.New("approval_expired")
	ErrApprovalForbidden = errors.New("forbidden")
	ErrTargetNotFound    = errors.New("event_not_found")
)

type Approval struct {
	ID          string                 `json:"id"`
	ActorID     string                 `json:"actor_id"`
	ConfirmerID string                 `json:"confirmer_id,omitempty"`
	CanceledBy  string                 `json:"canceled_by,omitempty"`
	Tool        policy.Tool            `json:"tool"`
	Arguments   tools.MarkReviewedArgs `json:"arguments"`
	Digest      string                 `json:"digest"`
	ExpiresAt   time.Time              `json:"expires_at"`
	Status      string                 `json:"status"`
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readApproval(ctx context.Context, q queryer, id string) (Approval, error) {
	var a Approval
	var expiry string
	err := q.QueryRowContext(ctx, "SELECT id,actor_id,COALESCE(confirmer_id,''),COALESCE(canceled_by,''),tool_name,target_id,resolution_code,args_hash,expires_at,status FROM approvals WHERE id=?", id).
		Scan(&a.ID, &a.ActorID, &a.ConfirmerID, &a.CanceledBy, &a.Tool, &a.Arguments.EventID, &a.Arguments.ResolutionCode, &a.Digest, &expiry, &a.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrApprovalNotFound
	}
	if err != nil {
		return Approval{}, err
	}
	a.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiry)
	if a.Status == dbCanceled {
		a.Status = Canceled
	}
	return a, err
}

func (s *Store) GetApproval(ctx context.Context, id string) (Approval, error) {
	return readApproval(ctx, s.db, id)
}

func (s *Store) CreateApproval(ctx context.Context, requestID, actor string, tool policy.Tool, args tools.MarkReviewedArgs, ttl time.Duration) (Approval, error) {
	return s.createApproval(ctx, requestID, actor, tool, args, ttl, "approval_create")
}

// CreateAgentPending stores the immutable review arguments and marks their origin in the same transaction.
func (s *Store) CreateAgentPending(ctx context.Context, requestID, actor string, args tools.MarkReviewedArgs, ttl time.Duration) (Approval, error) {
	return s.createApproval(ctx, requestID, actor, policy.MarkReviewed, args, ttl, "agent_pending")
}

func (s *Store) GetAgentPending(ctx context.Context, id string) (Approval, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM audit WHERE action='agent_pending' AND target_id=?)", id).Scan(&exists)
	if err != nil {
		return Approval{}, err
	}
	if !exists {
		return Approval{}, ErrApprovalNotFound
	}
	return readApproval(ctx, s.db, id)
}

func (s *Store) createApproval(ctx context.Context, requestID, actor string, tool policy.Tool, args tools.MarkReviewedArgs, ttl time.Duration, action string) (Approval, error) {
	hash, err := args.Digest()
	if err != nil || actor == "" || tool != policy.MarkReviewed || ttl <= 0 {
		return Approval{}, ErrApprovalForbidden
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Approval{}, err
	}
	now := s.now().UTC()
	a := Approval{
		ID: hex.EncodeToString(random[:]), ActorID: actor, Tool: tool, Arguments: args,
		Digest: hex.EncodeToString(hash[:]), ExpiresAt: now.Add(ttl), Status: Pending,
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO approvals(id,actor_id,tool_name,target_id,resolution_code,args_hash,status,created_at,expires_at) VALUES(?,?,?,?,?,?,'pending',?,?)",
		a.ID, a.ActorID, a.Tool, args.EventID, args.ResolutionCode, a.Digest, stamp(now), stamp(a.ExpiresAt)); err != nil {
		return Approval{}, err
	}
	if err := recordAudit(ctx, tx, requestID, actor, action, a.ID, "allowed", "", stamp(now)); err != nil {
		return Approval{}, err
	}
	return a, tx.Commit()
}

const confirmSQL = "UPDATE approvals SET status='confirmed',confirmer_id=?,confirmed_at=? WHERE id=? AND actor_id<>? AND status='pending' AND expires_at>?"
const cancelSQL = "UPDATE approvals SET status='cancelled',canceled_by=? WHERE id=? AND status IN ('pending','confirmed') AND expires_at>?"

func (s *Store) ConfirmApproval(ctx context.Context, requestID, id, actor string) (Approval, error) {
	return s.transition(ctx, requestID, id, actor, true)
}

func (s *Store) CancelApproval(ctx context.Context, requestID, id, actor string) (Approval, error) {
	return s.transition(ctx, requestID, id, actor, false)
}

func (s *Store) transition(ctx context.Context, requestID, id, actor string, confirm bool) (Approval, error) {
	if actor == "" {
		return Approval{}, ErrApprovalForbidden
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Approval{}, err
	}
	defer tx.Rollback()
	now := s.now()
	action := "approval_cancel"
	var result sql.Result
	if confirm {
		action = "approval_confirm"
		result, err = tx.ExecContext(ctx, confirmSQL, actor, stamp(now), id, actor, stamp(now))
	} else {
		result, err = tx.ExecContext(ctx, cancelSQL, actor, id, stamp(now))
	}
	if err != nil {
		return Approval{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Approval{}, err
	}
	a, err := readApproval(ctx, tx, id)
	if err != nil {
		return Approval{}, err
	}
	if count != 1 {
		if err := expireIfNeeded(ctx, tx, a, now); err != nil {
			return Approval{}, commitExpiry(tx, err)
		}
		if confirm && a.ActorID == actor {
			return Approval{}, ErrApprovalForbidden
		}
		return Approval{}, ErrApprovalConflict
	}
	if err := recordAudit(ctx, tx, requestID, actor, action, id, "allowed", "", stamp(now)); err != nil {
		return Approval{}, err
	}
	return a, tx.Commit()
}

func expireIfNeeded(ctx context.Context, tx *sql.Tx, a Approval, now time.Time) error {
	if a.Status == Expired {
		return ErrApprovalExpired
	}
	if (a.Status == Pending || a.Status == Confirmed) && !now.Before(a.ExpiresAt) {
		if _, err := tx.ExecContext(ctx, "UPDATE approvals SET status='expired' WHERE id=?", a.ID); err != nil {
			return err
		}
		return ErrApprovalExpired
	}
	return nil
}

func commitExpiry(tx *sql.Tx, err error) error {
	if errors.Is(err, ErrApprovalExpired) {
		if commitErr := tx.Commit(); commitErr != nil {
			return commitErr
		}
	}
	return err
}
