package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
)

const approvalTTL = 2 * time.Minute

type approvalStatus string

const (
	pending   approvalStatus = "pending"
	confirmed approvalStatus = "confirmed"
	consumed  approvalStatus = "consumed"
	canceled  approvalStatus = "canceled"
	expired   approvalStatus = "expired"
)

var (
	errApprovalNotFound  = errors.New("approval_not_found")
	errApprovalConflict  = errors.New("approval_conflict")
	errApprovalExpired   = errors.New("approval_expired")
	errApprovalForbidden = errors.New("forbidden")
	errApprovalID        = errors.New("approval_id_unavailable")
)

type approval struct {
	ID          string                 `json:"id"`
	ActorID     string                 `json:"actor_id"`
	ConfirmerID string                 `json:"confirmer_id,omitempty"`
	CanceledBy  string                 `json:"canceled_by,omitempty"`
	Tool        policy.Tool            `json:"tool"`
	Arguments   tools.MarkReviewedArgs `json:"arguments"`
	Digest      string                 `json:"digest"`
	ExpiresAt   time.Time              `json:"expires_at"`
	Status      approvalStatus         `json:"status"`
}

type reviewState struct {
	mu        sync.Mutex
	approvals map[string]approval
	reviews   []tools.ReviewEntry
	now       func() time.Time
}

func newReviewState() *reviewState {
	return &reviewState{approvals: make(map[string]approval), now: time.Now}
}

func (s *reviewState) create(p authn.Principal, tool policy.Tool, args tools.MarkReviewedArgs, digest [sha256.Size]byte) (approval, error) {
	if !policy.CanRequestApproval(p, tool) {
		return approval{}, errApprovalForbidden
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return approval{}, errApprovalID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := approval{
		ID: hex.EncodeToString(id[:]), ActorID: p.ActorID, Tool: tool, Arguments: args,
		Digest: hex.EncodeToString(digest[:]), ExpiresAt: s.now().UTC().Add(approvalTTL), Status: pending,
	}
	if _, exists := s.approvals[entry.ID]; exists {
		return approval{}, errApprovalID
	}
	s.approvals[entry.ID] = entry
	return entry, nil
}

// current вызывается только под mu.
func (s *reviewState) current(id string) (approval, error) {
	entry, exists := s.approvals[id]
	if !exists {
		return approval{}, errApprovalNotFound
	}
	if entry.Status == expired || ((entry.Status == pending || entry.Status == confirmed) && !s.now().Before(entry.ExpiresAt)) {
		entry.Status = expired
		s.approvals[id] = entry
		return approval{}, errApprovalExpired
	}
	return entry, nil
}

func (s *reviewState) confirm(id string, p authn.Principal) (approval, error) {
	if !policy.CanConfirm(p) {
		return approval{}, errApprovalForbidden
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, err := s.current(id)
	if err != nil {
		return approval{}, err
	}
	if p.ActorID == entry.ActorID {
		return approval{}, errApprovalForbidden
	}
	if entry.Status != pending {
		return approval{}, errApprovalConflict
	}
	entry.ConfirmerID = p.ActorID
	entry.Status = confirmed
	s.approvals[id] = entry
	return entry, nil
}

func (s *reviewState) cancel(id string, p authn.Principal) (approval, error) {
	if !policy.CanCancel(p) {
		return approval{}, errApprovalForbidden
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, err := s.current(id)
	if err != nil {
		return approval{}, err
	}
	if entry.Status != pending && entry.Status != confirmed {
		return approval{}, errApprovalConflict
	}
	entry.Status = canceled
	entry.CanceledBy = p.ActorID
	s.approvals[id] = entry
	return entry, nil
}

func (s *reviewState) mark(ctx context.Context, id string, p authn.Principal, tool policy.Tool, args tools.MarkReviewedArgs, digest [sha256.Size]byte) (tools.ReviewEntry, error) {
	if !policy.CanRequestApproval(p, tool) {
		return tools.ReviewEntry{}, errApprovalForbidden
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return tools.ReviewEntry{}, err
	}
	entry, err := s.current(id)
	if err != nil {
		return tools.ReviewEntry{}, err
	}
	if entry.ActorID != p.ActorID || entry.Tool != tool || entry.Digest != hex.EncodeToString(digest[:]) {
		return tools.ReviewEntry{}, errApprovalForbidden
	}
	if entry.Status != confirmed {
		return tools.ReviewEntry{}, errApprovalConflict
	}
	review := tools.ReviewEntry{EventID: args.EventID, ActorID: p.ActorID, ResolutionCode: args.ResolutionCode, ApprovalID: id}
	s.reviews = append(s.reviews, review)
	entry.Status = consumed
	s.approvals[id] = entry
	return review, nil
}
