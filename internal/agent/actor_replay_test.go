package agent

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	storage "example.org/auguard/internal/store"
)

func TestLab15ActorScopedRetry(t *testing.T) {
	runner, db, path, _ := setup(t, nil)
	id := createPending(t, runner, db)
	confirm(t, db, admin, id)
	if first, err := runner.Resume(t.Context(), operator, id, id); err != nil || first.Replayed {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	if _, err := runner.Resume(t.Context(), other, id, id); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	approval, err := db.GetApproval(t.Context(), id)
	if err != nil || approval.Status != storage.Consumed {
		t.Fatalf("approval=%+v err=%v", approval, err)
	}
	callbacks := 0
	attempt := storage.ActionRequest{ActorID: operator.ActorID, Key: "agent-review:" + digest([]byte(id)),
		Tool: string(approval.Tool), ArgsHash: digest([]byte("different canonical arguments")), ApprovalID: id}
	if _, err := db.ExecuteAction(t.Context(), attempt, func(context.Context, *sql.Tx) ([]byte, error) {
		callbacks++
		return []byte("{}"), nil
	}); !errors.Is(err, storage.ErrIdempotencyConflict) {
		t.Fatal(err)
	}
	if callbacks != 0 || queryCount(t, path, "SELECT count(*) FROM review_actions") != 1 ||
		queryCount(t, path, "SELECT count(*) FROM audit WHERE action='mark_reviewed'") != 1 {
		t.Fatalf("unexpected effects: callbacks=%d", callbacks)
	}
	t.Log("op-2 repeat denied; approval=consumed; effects=1; audit=1")
	t.Log("same actor + agent-review:SHA256(pending_id) + changed hash: idempotency_conflict; callback=0")
}
