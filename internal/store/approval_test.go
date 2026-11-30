package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.org/auguard/internal/events"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
)

func approvalFixture11(t *testing.T) (*Store, Approval) {
	t.Helper()
	ctx := context.Background()
	s := openTest(t, filepath.Join(t.TempDir(), "var", "state.db"))
	for _, id := range []string{"evt-11", "evt-12"} {
		ev := events.Event{ID: id, Kind: "auth", Severity: 3, Message: "fixture-message-11"}
		if err := s.RecordEvent(ctx, "event", "operator-1", ev, events.Rule(ev)); err != nil {
			t.Fatal(err)
		}
	}
	a, err := s.CreateApproval(ctx, "create", "operator-1", policy.MarkReviewed,
		tools.MarkReviewedArgs{EventID: "evt-11", ResolutionCode: "investigated"}, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmApproval(ctx, "self", a.ID, "operator-1"); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("self-confirm: %v", err)
	}
	a, err = s.ConfirmApproval(ctx, "confirm", a.ID, "admin-2")
	if err != nil || a.ConfirmerID != "admin-2" || a.ActorID == a.ConfirmerID || a.Status != Confirmed {
		t.Fatalf("confirm: %+v %v", a, err)
	}
	return s, a
}

func actionRequest11(a Approval) ActionRequest {
	return ActionRequest{ActorID: a.ActorID, Tool: string(a.Tool), ArgsHash: a.Digest, ApprovalID: a.ID, Key: "key-11"}
}

type bindingCase struct {
	name       string
	change     func(*Store, Approval, *ActionRequest, *string)
	wantError  error
	wantStatus string
}

func checkBindingCases(t *testing.T, cases []bindingCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, a := approvalFixture11(t)
			req, target := actionRequest11(a), a.Arguments.EventID
			tc.change(s, a, &req, &target)
			calls := 0
			_, err := s.execute(ctx, "deny-11", target, req, func(context.Context, *sql.Tx) ([]byte, error) {
				calls++
				return []byte("{}"), nil
			})
			if !errors.Is(err, tc.wantError) || calls != 0 {
				t.Fatalf("error=%v; apply calls=%d", err, calls)
			}
			assertDeniedApproval(t, s, a.ID, req.ActorID, tc.wantStatus)
			t.Logf("%s: %v; status=%s; apply=0; review_actions=0; audit=deny", tc.name, err, tc.wantStatus)
		})
	}
}

func assertDeniedApproval(t *testing.T, s *Store, id, actor, status string) {
	t.Helper()
	a, err := s.GetApproval(context.Background(), id)
	if err != nil || a.Status != status ||
		count(t, s, "SELECT COUNT(*) FROM review_actions") != 0 ||
		count(t, s, "SELECT COUNT(*) FROM idempotency_keys") != 0 {
		t.Fatalf("denied action changed state: %+v, %v", a, err)
	}
	if count(t, s, "SELECT COUNT(*) FROM audit WHERE request_id=? AND actor_id=? AND action=? AND target_id=? AND outcome=? AND details_hash=?",
		"deny-11", actor, "approval_consume", id, "deny", "") != 1 {
		t.Fatal("expected one sanitized deny audit record")
	}
}

func TestApprovalBinding(t *testing.T) {
	checkBindingCases(t, []bindingCase{
		{"actor_id", func(_ *Store, _ Approval, r *ActionRequest, _ *string) { r.ActorID = "operator-2" }, ErrApprovalForbidden, Confirmed},
		{"tool_name", func(_ *Store, _ Approval, r *ActionRequest, _ *string) { r.Tool = "hash_artifact" }, ErrApprovalForbidden, Confirmed},
		{"event_id", func(_ *Store, _ Approval, _ *ActionRequest, target *string) { *target = "evt-12" }, ErrApprovalForbidden, Confirmed},
		{"args_hash", func(_ *Store, _ Approval, r *ActionRequest, _ *string) { r.ArgsHash = strings.Repeat("a", 64) }, ErrApprovalForbidden, Confirmed},
		{"ttl", func(s *Store, a Approval, _ *ActionRequest, _ *string) {
			s.now = func() time.Time { return a.ExpiresAt }
		}, ErrApprovalExpired, Expired},
	})
}

func TestApprovalCannotChangeArguments(t *testing.T) {
	t.Run("resolution_code", func(t *testing.T) {
		s, a := approvalFixture11(t)
		changed := a.Arguments
		changed.ResolutionCode = "false_positive"
		_, err := s.ConsumeApproval(context.Background(), "deny-11", a.ActorID, a.ID, "key-11", changed)
		if !errors.Is(err, ErrApprovalForbidden) {
			t.Fatalf("changed resolution: %v", err)
		}
		assertDeniedApproval(t, s, a.ID, a.ActorID, Confirmed)
		t.Log("resolution_code: deny; status=confirmed; review_actions=0; audit=deny")
	})
}

func TestApprovalExactArgumentsAndConsumedRepeat(t *testing.T) {
	ctx := context.Background()
	s, a := approvalFixture11(t)
	res, err := s.ConsumeApproval(ctx, "consume", a.ActorID, a.ID, "", a.Arguments)
	if err != nil || res.Replayed {
		t.Fatalf("exact request: %v", err)
	}
	if _, err := s.ConsumeApproval(ctx, "repeat", a.ActorID, a.ID, "", a.Arguments); !errors.Is(err, ErrApprovalConflict) {
		t.Fatalf("consumed repeat: %v", err)
	}
	done, err := s.GetApproval(ctx, a.ID)
	if err != nil || done.Status != Consumed ||
		count(t, s, "SELECT COUNT(*) FROM review_actions WHERE approval_id=? AND actor_id=? AND event_id=? AND resolution_code=?", a.ID, a.ActorID, a.Arguments.EventID, a.Arguments.ResolutionCode) != 1 ||
		count(t, s, "SELECT COUNT(*) FROM audit WHERE action='mark_reviewed' AND outcome='allowed'") != 1 {
		t.Fatal("unexpected effect count or consumed state")
	}
	t.Log("actor operator-1 and confirmer admin-2; exact request consumed; consumed repeat denied; review_actions=1")
}
