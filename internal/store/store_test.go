package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"example.org/auguard/internal/events"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
	"github.com/mattn/go-sqlite3"
)

func openTest(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func count(t *testing.T, s *Store, statement string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(statement, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func testEvent() events.Event {
	return events.Event{ID: "evt-sql-01", Kind: "auth", Severity: 3, Message: "O'Reilly; SELECT 1"}
}

func TestMigrationsAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "var", "a ?# state.db")
	s := openTest(t, path)
	if count(t, s, "PRAGMA foreign_keys") != 1 || count(t, s, "PRAGMA busy_timeout") != 5000 {
		t.Fatal("SQLite pragmas not applied")
	}
	mode := func(path string) os.FileMode {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if mode(path) != 0600 || mode(filepath.Dir(path)) != 0700 {
		t.Fatal("wrong database permissions")
	}
	var versions string
	if err := s.db.QueryRow("SELECT group_concat(version, ',') FROM (SELECT version FROM schema_migrations ORDER BY version)").Scan(&versions); err != nil || versions != "1,2" {
		t.Fatalf("versions=%q err=%v", versions, err)
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO decisions(event_id,action,reason,created_at) VALUES(?,?,?,?)", "absent", "observe", "low_severity", stamp(time.Now()))
	if !sqliteConstraint(err, sqlite3.ErrConstraintForeignKey) {
		t.Fatalf("wanted foreign key rejection, got %v", err)
	}
	next := openTest(t, path)
	if count(t, next, "SELECT COUNT(*) FROM schema_migrations") != 2 {
		t.Fatal("reopen changed migrations")
	}
	t.Log("migrations: 1,2; foreign_keys=1; busy_timeout=5000; orphan decision rejected")
}

func TestEventParametersAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "var", "state.db")
	s := openTest(t, path)
	ev := testEvent()
	if err := s.RecordEvent(ctx, "request", "operator", ev, events.Decision{EventID: ev.ID, Action: "review"}); err == nil {
		t.Fatal("inconsistent decision accepted")
	}
	d := events.Rule(ev)
	if err := s.RecordEvent(ctx, "request", "operator", ev, d); err != nil {
		t.Fatal(err)
	}
	duplicate := ev
	duplicate.Message = "replacement"
	if err := s.RecordEvent(ctx, "duplicate", "operator", duplicate, d); !errors.Is(err, ErrDuplicateEvent) {
		t.Fatalf("duplicate: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, path)
	var message string
	if err := s.db.QueryRow("SELECT message FROM events WHERE id=?", ev.ID).Scan(&message); err != nil || message != ev.Message {
		t.Fatalf("message changed, err=%v", err)
	}
	result, err := s.ListDecisions(ctx)
	if err != nil || len(result) != 1 || result[0] != d ||
		count(t, s, "SELECT COUNT(*) FROM events") != 1 ||
		count(t, s, "SELECT COUNT(*) FROM audit WHERE action='ingest' AND target_id=? AND outcome='allowed'", ev.ID) != 1 {
		t.Fatalf("decisions=%v err=%v", result, err)
	}
	t.Log("restart: event=1 decision=1 audit=1; literal SQL-like text preserved; duplicate rejected")
}

func TestRecordEventRollback(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, filepath.Join(t.TempDir(), "var", "state.db"))
	if _, err := s.db.Exec("CREATE TRIGGER fail_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT,'test audit failure'); END"); err != nil {
		t.Fatal(err)
	}
	ev := testEvent()
	if err := s.RecordEvent(ctx, "request", "operator", ev, events.Rule(ev)); err == nil {
		t.Fatal("audit failure was not propagated")
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_audit"); err != nil {
		t.Fatal(err)
	}
	if count(t, s, "SELECT COUNT(*) FROM events") != 0 ||
		count(t, s, "SELECT COUNT(*) FROM decisions") != 0 ||
		count(t, s, "SELECT COUNT(*) FROM audit") != 0 {
		t.Fatal("partial ingest escaped rollback")
	}
	t.Log("trigger fail_audit: events=0 decisions=0 audit=0 after rollback")
}

func confirmedApproval(t *testing.T, s *Store) Approval {
	t.Helper()
	ctx := context.Background()
	args := tools.MarkReviewedArgs{EventID: testEvent().ID, ResolutionCode: "investigated"}
	a, err := s.CreateApproval(ctx, "create", "operator", policy.MarkReviewed, args, 2*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfirmApproval(ctx, "self", a.ID, "operator"); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("self confirm: %v", err)
	}
	a, err = s.ConfirmApproval(ctx, "confirm", a.ID, "admin")
	if err != nil || a.Status != Confirmed {
		t.Fatalf("confirm: %v", err)
	}
	return a
}

func TestApprovalAndReplayRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "var", "state.db")
	s := openTest(t, path)
	ev := testEvent()
	if err := s.RecordEvent(ctx, "event", "operator", ev, events.Rule(ev)); err != nil {
		t.Fatal(err)
	}
	a := confirmedApproval(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, path)
	entry, err := s.GetApproval(ctx, a.ID)
	if err != nil || entry.Status != Confirmed || entry.ConfirmerID != "admin" || entry.Digest != a.Digest {
		t.Fatalf("confirmed approval not restored: %v", err)
	}
	changed := a.Arguments
	changed.ResolutionCode = "follow_up"
	if _, err := s.ConsumeApproval(ctx, "wrong", "operator", a.ID, "key", changed); !errors.Is(err, ErrApprovalForbidden) {
		t.Fatalf("modified arguments: %v", err)
	}
	first, err := s.ConsumeApproval(ctx, "execute", "operator", a.ID, "key", a.Arguments)
	if err != nil || first.Replayed {
		t.Fatalf("first execution: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTest(t, path)
	saved, err := s.ConsumeApproval(ctx, "repeat", "operator", a.ID, "key", a.Arguments)
	if err != nil || !saved.Replayed || !bytes.Equal(first.JSON, saved.JSON) {
		t.Fatalf("stored response mismatch: %v", err)
	}
	if _, err := s.ConsumeApproval(ctx, "conflict", "operator", a.ID, "key", changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("key conflict: %v", err)
	}
	if count(t, s, "SELECT COUNT(*) FROM review_actions") != 1 ||
		count(t, s, "SELECT COUNT(*) FROM audit WHERE action='mark_reviewed'") != 1 ||
		count(t, s, "SELECT COUNT(*) FROM idempotency_keys") != 1 {
		t.Fatal("replay duplicated effects")
	}
	t.Log("restart: confirmed approval restored; response replayed byte for byte; conflicting key rejected")
}

func TestActionConcurrentReplay(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "var", "state.db")
	s := openTest(t, path)
	ev := testEvent()
	if err := s.RecordEvent(ctx, "event", "operator", ev, events.Rule(ev)); err != nil {
		t.Fatal(err)
	}
	a := confirmedApproval(t, s)
	other := openTest(t, path)
	req := ActionRequest{ActorID: a.ActorID, Key: "key", Tool: string(a.Tool), ArgsHash: a.Digest, ApprovalID: a.ID}
	var calls atomic.Int32
	apply := func(ctx context.Context, tx *sql.Tx) ([]byte, error) {
		calls.Add(1)
		_, err := tx.ExecContext(ctx, "INSERT INTO review_actions(approval_id,event_id,actor_id,resolution_code,created_at) VALUES(?,?,?,?,?)",
			a.ID, ev.ID, a.ActorID, a.Arguments.ResolutionCode, stamp(time.Now()))
		return json.RawMessage("{\"ok\":true}\n"), err
	}
	type outcome struct {
		result ActionResult
		err    error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for _, handle := range []*Store{s, other} {
		go func() {
			<-start
			res, err := handle.ExecuteAction(ctx, req, apply)
			results <- outcome{res, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || calls.Load() != 1 ||
		first.result.Replayed == second.result.Replayed || !bytes.Equal(first.result.JSON, second.result.JSON) ||
		count(t, s, "SELECT COUNT(*) FROM review_actions") != 1 {
		t.Fatalf("concurrent execution: calls=%d errors=%v, %v", calls.Load(), first.err, second.err)
	}
	t.Log("2 SQLite handles: apply=1 review_actions=1 replay=1")
}

func TestActionRollback(t *testing.T) {
	ctx := context.Background()
	for _, trigger := range []string{"apply", "audit", "idempotency_keys"} {
		t.Run(trigger, func(t *testing.T) {
			s := openTest(t, filepath.Join(t.TempDir(), "var", "state.db"))
			ev := testEvent()
			if err := s.RecordEvent(ctx, "event", "operator", ev, events.Rule(ev)); err != nil {
				t.Fatal(err)
			}
			a := confirmedApproval(t, s)
			req := ActionRequest{ActorID: a.ActorID, Key: "key", Tool: string(a.Tool), ArgsHash: a.Digest, ApprovalID: a.ID}
			// Имена триггера и таблицы выбираются только из фиксированного списка теста.
			if trigger != "apply" {
				if _, err := s.db.Exec("CREATE TRIGGER fail_write BEFORE INSERT ON " + trigger + " BEGIN SELECT RAISE(ABORT,'test write failure'); END"); err != nil {
					t.Fatal(err)
				}
			}
			_, err := s.ExecuteAction(ctx, req, func(ctx context.Context, tx *sql.Tx) ([]byte, error) {
				_, err := tx.ExecContext(ctx, "INSERT INTO review_actions(approval_id,event_id,actor_id,resolution_code,created_at) VALUES(?,?,?,?,?)",
					a.ID, ev.ID, a.ActorID, a.Arguments.ResolutionCode, stamp(time.Now()))
				if err == nil && trigger == "apply" {
					return nil, errors.New("test apply failure")
				}
				return []byte("{}"), err
			})
			if err == nil {
				t.Fatal("failure did not rollback")
			}
			current, err := s.GetApproval(ctx, a.ID)
			if err != nil || current.Status != Confirmed || count(t, s, "SELECT COUNT(*) FROM review_actions") != 0 ||
				count(t, s, "SELECT COUNT(*) FROM audit WHERE action='mark_reviewed'") != 0 ||
				count(t, s, "SELECT COUNT(*) FROM idempotency_keys") != 0 {
				t.Fatal("partial action escaped rollback")
			}
			t.Logf("%s failure: approval=confirmed, review_actions=0, action audit=0, keys=0", trigger)
		})
	}
}

func TestApprovalCancelAndExpiry(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "var", "state.db")
	s := openTest(t, path)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	a := confirmedApproval(t, s)
	result, err := s.CancelApproval(ctx, "cancel", a.ID, "admin")
	if err != nil || result.Status != Canceled || result.CanceledBy != "admin" {
		t.Fatalf("cancel: %v", err)
	}
	now = a.ExpiresAt.Add(time.Second)
	if _, err := s.ConsumeApproval(ctx, "mark", a.ActorID, a.ID, "", a.Arguments); !errors.Is(err, ErrApprovalConflict) {
		t.Fatalf("canceled after TTL: %v", err)
	}
	b := confirmedApproval(t, s)
	now = b.ExpiresAt
	if _, err := s.ConsumeApproval(ctx, "mark", b.ActorID, b.ID, "", b.Arguments); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("expired: %v", err)
	}
	reopened := openTest(t, path)
	for _, expected := range []Approval{{ID: a.ID, Status: Canceled}, {ID: b.ID, Status: Expired}} {
		value, err := reopened.GetApproval(ctx, expected.ID)
		if err != nil || value.Status != expected.Status {
			t.Fatalf("wanted %s after reopen: %v", expected.Status, err)
		}
	}
	t.Log("reopen: canceled and expired states preserved")
}
