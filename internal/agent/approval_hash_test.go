package agent

import (
	"errors"
	"testing"
	"time"

	"example.org/auguard/internal/policy"
	storage "example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

func TestLab15ApprovalRejectsDifferentHash(t *testing.T) {
	runner, db, path, _ := setup(t, nil)
	pending := createPending(t, runner, db)
	alternate, err := db.CreateApproval(t.Context(), "alternate", operator.ActorID, policy.MarkReviewed,
		tools.MarkReviewedArgs{EventID: "lab15-event", ResolutionCode: "false_positive"}, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	confirm(t, db, admin, alternate.ID)
	execSQL(t, path, `CREATE TRIGGER deny_callback BEFORE INSERT ON review_actions BEGIN SELECT RAISE(ABORT,'unexpected callback'); END`)
	if _, err := runner.Resume(t.Context(), operator, pending, alternate.ID); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	original, err := db.GetApproval(t.Context(), pending)
	if err != nil || original.Status != storage.Pending || original.Digest == alternate.Digest {
		t.Fatalf("original=%+v err=%v", original, err)
	}
	alternate, err = db.GetApproval(t.Context(), alternate.ID)
	if err != nil || alternate.Status != storage.Confirmed || queryCount(t, path, "SELECT count(*) FROM review_actions") != 0 {
		t.Fatalf("alternate=%+v err=%v", alternate, err)
	}
	t.Log("different approval hash: forbidden; callback=0; original=pending; alternate=confirmed; effects=0")
}
