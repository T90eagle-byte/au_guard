package httpapi

import (
	"context"
	"errors"
	"time"

	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

const approvalTTL = 2 * time.Minute

type approvalStatus = string
type approval = store.Approval

const (
	pending   = store.Pending
	confirmed = store.Confirmed
	consumed  = store.Consumed
	canceled  = store.Canceled
	expired   = store.Expired
)

var (
	errApprovalNotFound  = store.ErrApprovalNotFound
	errApprovalConflict  = store.ErrApprovalConflict
	errApprovalExpired   = store.ErrApprovalExpired
	errApprovalForbidden = store.ErrApprovalForbidden
	errApprovalID        = errors.New("approval_id_unavailable")
)

type approvalRepository interface {
	CreateApproval(context.Context, string, string, policy.Tool, tools.MarkReviewedArgs, time.Duration) (approval, error)
	ConfirmApproval(context.Context, string, string, string) (approval, error)
	CancelApproval(context.Context, string, string, string) (approval, error)
	ConsumeApproval(context.Context, string, string, string, string, tools.MarkReviewedArgs) (store.ActionResult, error)
}
