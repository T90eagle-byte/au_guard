package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

func testReviewState(s *Server) *reviewState {
	return s.approvals.(*reviewState)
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

// Методы для проверок поведения ЛР09 на прежнем in-memory состоянии.
func (s *reviewState) CreateApproval(_ context.Context, _ string, actor string, tool policy.Tool, args tools.MarkReviewedArgs, _ time.Duration) (approval, error) {
	digest, err := args.Digest()
	if err != nil {
		return approval{}, err
	}
	return s.create(authn.Principal{ActorID: actor, Role: authn.Operator}, tool, args, digest)
}

func (s *reviewState) ConfirmApproval(_ context.Context, _ string, id, actor string) (approval, error) {
	return s.confirm(id, authn.Principal{ActorID: actor, Role: authn.Administrator})
}

func (s *reviewState) CancelApproval(_ context.Context, _ string, id, actor string) (approval, error) {
	return s.cancel(id, authn.Principal{ActorID: actor, Role: authn.Administrator})
}

func (s *reviewState) ConsumeApproval(ctx context.Context, _ string, actor, id, _ string, args tools.MarkReviewedArgs) (store.ActionResult, error) {
	digest, err := args.Digest()
	if err != nil {
		return store.ActionResult{}, err
	}
	entry, err := s.mark(ctx, id, authn.Principal{ActorID: actor, Role: authn.Operator}, policy.MarkReviewed, args, digest)
	if err != nil {
		return store.ActionResult{}, err
	}
	data, err := json.Marshal(entry)
	return store.ActionResult{JSON: append(data, '\n')}, err
}
