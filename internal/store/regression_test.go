package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"example.org/auguard/internal/events"
)

func TestEventAndAuditRollbackTogether(t *testing.T) {
	ctx := context.Background()
	for _, fail := range []bool{false, true} {
		name := "record_and_duplicate"
		if fail {
			name = "audit_failure"
		}
		t.Run(name, func(t *testing.T) {
			s := openTest(t, filepath.Join(t.TempDir(), "var", "state.db"))
			if fail {
				if _, err := s.db.Exec("CREATE TRIGGER fail_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT,'fixture failure'); END"); err != nil {
					t.Fatal(err)
				}
			}
			ev := testEvent()
			d := events.Rule(ev)
			err := s.RecordEvent(ctx, "ingest", "actor-11", ev, d)
			want := 1
			if fail {
				want = 0
				if err == nil {
					t.Fatal("audit error did not stop transaction")
				}
				if _, err := s.db.Exec("DROP TRIGGER fail_audit"); err != nil {
					t.Fatal(err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err := s.RecordEvent(ctx, "repeat", "actor-11", ev, d); !errors.Is(err, ErrDuplicateEvent) {
					t.Fatalf("duplicate: %v", err)
				}
			}
			if count(t, s, "SELECT COUNT(*) FROM events") != want ||
				count(t, s, "SELECT COUNT(*) FROM decisions") != want ||
				count(t, s, "SELECT COUNT(*) FROM audit") != want {
				t.Fatal("event, decision and audit counters differ")
			}
			t.Logf("events=%d decisions=%d audit=%d", want, want, want)
		})
	}
}

func createTestEffects(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.Exec("CREATE TABLE side_effects (id INTEGER PRIMARY KEY, label TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
}

var fixtureApplyError = errors.New("fixture apply failure")

func writeTestEffect(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO side_effects(label) VALUES(?)", "reviewed")
	return err
}

func TestIdempotencyRejectsChangedPayload(t *testing.T) {
	ctx := context.Background()
	s, a := approvalFixture11(t)
	createTestEffects(t, s)
	req := actionRequest11(a)
	fail := true
	calls := 0
	apply := func(ctx context.Context, tx *sql.Tx) ([]byte, error) {
		calls++
		if err := writeTestEffect(ctx, tx); err != nil {
			return nil, err
		}
		if fail {
			return nil, fixtureApplyError
		}
		return []byte("{\"applied\": true}\n"), nil
	}
	if _, err := s.ExecuteAction(ctx, req, apply); !errors.Is(err, fixtureApplyError) {
		t.Fatalf("first apply: %v", err)
	}
	state, err := s.GetApproval(ctx, a.ID)
	if err != nil || state.Status != Confirmed ||
		count(t, s, "SELECT COUNT(*) FROM side_effects") != 0 ||
		count(t, s, "SELECT COUNT(*) FROM idempotency_keys") != 0 {
		t.Fatal("failed apply left partial state")
	}
	t.Log("failed apply: approval=confirmed; side_effects=0; idempotency_keys=0")
	fail = false
	success, err := s.ExecuteAction(ctx, req, apply)
	if err != nil || success.Replayed {
		t.Fatalf("corrected retry: %+v, %v", success, err)
	}
	changed := req
	changed.ArgsHash = strings.Repeat("a", 64)
	if _, err := s.ExecuteAction(ctx, changed, apply); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed hash: %v", err)
	}
	replay, err := s.ExecuteAction(ctx, req, apply)
	if err != nil || !replay.Replayed || !bytes.Equal(success.JSON, replay.JSON) || calls != 2 ||
		count(t, s, "SELECT COUNT(*) FROM side_effects") != 1 ||
		count(t, s, "SELECT COUNT(*) FROM idempotency_keys") != 1 {
		t.Fatalf("replay invalid: apply calls=%d, %v", calls, err)
	}
	t.Log("corrected retry: side_effects=1; changed hash: conflict; exact replay: same JSON bytes; apply calls=2 (one failed + one successful)")
}

func TestConcurrentApprovalAppliesOnce(t *testing.T)       { checkConcurrentEffect(t, false) }
func TestConcurrentIdempotencyKeyAppliesOnce(t *testing.T) { checkConcurrentEffect(t, true) }

func checkConcurrentEffect(t *testing.T, reuseKey bool) {
	t.Helper()
	ctx := context.Background()
	s, a := approvalFixture11(t)
	path := ""
	if err := s.db.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	createTestEffects(t, s)
	other := openTest(t, path)
	var calls atomic.Int32
	apply := func(ctx context.Context, tx *sql.Tx) ([]byte, error) {
		calls.Add(1)
		return []byte("{\"applied\":true}"), writeTestEffect(ctx, tx)
	}
	type result struct {
		data ActionResult
		err  error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(2)
	for i, handle := range []*Store{s, other} {
		req := actionRequest11(a)
		if !reuseKey && i == 1 {
			req.Key = "key-12"
		}
		go func() {
			ready.Done()
			<-start
			data, err := handle.ExecuteAction(ctx, req, apply)
			results <- result{data, err}
		}()
	}
	ready.Wait()
	close(start)
	var successes, replayed, conflicts int
	for range 2 {
		res := <-results
		switch {
		case res.err == nil:
			if !bytes.Equal(res.data.JSON, []byte("{\"applied\":true}")) {
				t.Fatal("response changed")
			}
			if res.data.Replayed {
				replayed++
			} else {
				successes++
			}
		case errors.Is(res.err, ErrApprovalConflict):
			conflicts++
		default:
			t.Fatal(res.err)
		}
	}
	wantReplay, wantConflict := 0, 1
	if reuseKey {
		wantReplay, wantConflict = 1, 0
	}
	if calls.Load() != 1 || successes != 1 || replayed != wantReplay || conflicts != wantConflict {
		t.Fatalf("apply=%d successes=%d replay=%d conflict=%d", calls.Load(), successes, replayed, conflicts)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openTest(t, path)
	state, err := reopened.GetApproval(ctx, a.ID)
	if err != nil || state.Status != Consumed ||
		count(t, reopened, "SELECT COUNT(*) FROM side_effects") != 1 ||
		count(t, reopened, "SELECT COUNT(*) FROM idempotency_keys") != 1 ||
		count(t, reopened, "SELECT COUNT(*) FROM audit WHERE action='mark_reviewed' AND outcome='allowed'") != 1 {
		t.Fatal("reopen did not preserve exactly one effect and result")
	}
	t.Logf("apply=1; replay=%d; conflict=%d; reopen: approval=consumed, side_effects=1, idempotency_keys=1", replayed, conflicts)
}
