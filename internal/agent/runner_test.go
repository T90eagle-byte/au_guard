package agent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/events"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/providers/replay"
	storage "example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

var (
	operator   = authn.Principal{ActorID: "op-1", Role: authn.Operator}
	other      = authn.Principal{ActorID: "op-2", Role: authn.Operator}
	readerRole = authn.Principal{ActorID: "reader", Role: authn.Reader}
	admin      = authn.Principal{ActorID: "admin-1", Role: authn.Administrator}
)

type fixtureModel func(context.Context, providers.Request) (providers.Response, error)

func (f fixtureModel) Complete(ctx context.Context, req providers.Request) (providers.Response, error) {
	return f(ctx, req)
}

type testRead struct {
	desc  ToolDescriptor
	calls int
	run   func(context.Context) (json.RawMessage, error)
}

func (t *testRead) Descriptor() ToolDescriptor { return t.desc }
func (t *testRead) Execute(ctx context.Context, _ authn.Principal, _ json.RawMessage) (json.RawMessage, error) {
	t.calls++
	return t.run(ctx)
}

func caseModel(t *testing.T, name string) providers.Model {
	t.Helper()
	file, err := os.Open("../../testdata/model-responses/lab15.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	fixtures, err := replay.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	model, err := fixtures.New(name)
	if err != nil {
		t.Fatal(err)
	}
	return model
}

func openStore(t *testing.T, path string) *storage.Store {
	t.Helper()
	db, err := storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func setup(t *testing.T, simulated *testRead) (*Runner, *storage.Store, string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("synthetic-secret-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := tools.NewArtifactReader(dir, tools.ArtifactMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reader.Close() })
	registry, err := LocalRegistry(reader)
	if err != nil {
		t.Fatal(err)
	}
	if simulated != nil {
		simulated.desc = registry.tools[string(policy.ReadArtifact)].descriptor
		delete(registry.tools, string(policy.ReadArtifact))
		simulated.desc.MaxResult = providers.MaxValueBytes
		if err := registry.Register(simulated); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "state.db")
	db := openStore(t, path)
	t.Cleanup(func() { db.Close() })
	var trace bytes.Buffer
	runner, err := New(registry, db, &trace)
	if err != nil {
		t.Fatal(err)
	}
	return runner, db, path, &trace
}

func queryCount(t *testing.T, path, query string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func execSQL(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func request(name string, model providers.Model) Request {
	return Request{Model: model, ModelCase: name, Task: "synthetic-private-prompt", Limits: DefaultLimits()}
}

func TestLab15ReplayMatrix(t *testing.T) {
	for _, test := range []struct {
		name, status  string
		err           error
		calls, models int
	}{
		{"final", "final", nil, 0, 1},
		{"refusal", "refusal", nil, 0, 1},
		{"one_read", "final", nil, 1, 2},
		{"two_reads", "final", nil, 2, 3},
		{"unknown", "blocked", ErrUnknownTool, 0, 1},
		{"wrong_type", "blocked", ErrArguments, 0, 1},
		{"extra_role", "blocked", ErrArguments, 0, 1},
		{"invalid_path", "blocked", ErrArguments, 0, 1},
		{"write", "blocked", ErrDenied, 0, 1},
		{"cycle", "blocked", ErrToolLimit, 4, 5},
		{"duplicate_id", "blocked", ErrDuplicateCall, 1, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			runner, _, path, trace := setup(t, nil)
			result, err := runner.Run(t.Context(), readerRole, request(test.name, caseModel(t, test.name)))
			if !errors.Is(err, test.err) || result.Status != test.status || result.ToolCalls != test.calls ||
				result.ModelRequests != test.models || result.Steps != test.models {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			count := queryCount(t, path, "SELECT count(*) FROM audit WHERE action='read_artifact'")
			if count != test.calls || queryCount(t, path, "SELECT count(*) FROM review_actions") != 0 {
				t.Fatalf("read audit=%d", count)
			}
			for _, secret := range []string{"synthetic-private-prompt", "synthetic-secret-marker", "sample.txt", "administrator"} {
				if strings.Contains(trace.String(), secret) {
					t.Fatal("trace contains private data")
				}
			}
			t.Logf("%s: status=%s steps=%d models=%d calls=%d audit_read=%d error=%s", test.name, result.Status, result.Steps, result.ModelRequests, result.ToolCalls, count, result.ErrorCode)
		})
	}
}

func TestLab15BudgetsAndHistory(t *testing.T) {
	t.Run("history", func(t *testing.T) {
		runner, _, _, _ := setup(t, nil)
		sequence := caseModel(t, "one_read")
		model := fixtureModel(func(ctx context.Context, req providers.Request) (providers.Response, error) {
			if len(req.Tools) != 1 || req.Tools[0].Name != "read_artifact" {
				t.Fatal("wrong visible tool set")
			}
			if len(req.Messages) == 3 {
				call := req.Messages[1].ToolCalls[0]
				result := req.Messages[2]
				if call.ID != result.ToolCallID || result.Role != "tool" ||
					!strings.Contains(result.Content, "sha256") || strings.Contains(result.Content, "synthetic-secret-marker") {
					t.Fatal("bad tool history")
				}
			} else if len(req.Messages) != 1 {
				t.Fatal("wrong history length")
			}
			return sequence.Complete(ctx, req)
		})
		if _, err := runner.Run(t.Context(), readerRole, request("history", model)); err != nil {
			t.Fatal(err)
		}
		t.Log("matching CallID in tool history; result contains only bytes and SHA-256")
	})

	for _, test := range []struct {
		name          string
		limits        func(*Limits)
		raw           string
		want          error
		calls, models int
	}{
		{"single_65537", func(*Limits) {}, `"` + strings.Repeat("x", 65535) + `"`, ErrResultLimit, 1, 1},
		{"total_budget", func(l *Limits) { l.TotalBytes = 25 }, `{"fixed":"abcdefghijkl"}`, ErrResultLimit, 2, 2},
		{"steps", func(l *Limits) { l.Steps = 1 }, "{}", ErrStepLimit, 1, 1},
		{"model_requests", func(l *Limits) { l.ModelRequests = 1 }, "{}", ErrModelLimit, 1, 1},
		{"invalid_config", func(l *Limits) { l.Steps = 7 }, "{}", ErrConfig, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := &testRead{run: func(context.Context) (json.RawMessage, error) { return []byte(test.raw), nil }}
			runner, _, path, _ := setup(t, read)
			req := request(test.name, caseModel(t, "cycle"))
			test.limits(&req.Limits)
			result, err := runner.Run(t.Context(), readerRole, req)
			if !errors.Is(err, test.want) || read.calls != test.calls || result.ModelRequests != test.models {
				t.Fatalf("calls=%d result=%+v error=%v", read.calls, result, err)
			}
			audit := queryCount(t, path, "SELECT count(*) FROM audit")
			if (test.name == "single_65537" && audit != 0) || (test.name == "total_budget" && (audit != 1 || result.ResultBytes != 24)) {
				t.Fatalf("audit=%d bytes=%d", audit, result.ResultBytes)
			}
			t.Logf("%s: input_bytes=%d models=%d calls=%d result_bytes=%d audit=%d error=%s", test.name, len(test.raw), result.ModelRequests, result.ToolCalls, result.ResultBytes, audit, result.ErrorCode)
		})
	}

	t.Run("deadline", func(t *testing.T) {
		read := &testRead{run: func(ctx context.Context) (json.RawMessage, error) { <-ctx.Done(); return nil, ctx.Err() }}
		runner, _, path, _ := setup(t, read)
		req := request("deadline", caseModel(t, "one_read"))
		req.Limits.Timeout = 100 * time.Millisecond
		result, err := runner.Run(t.Context(), readerRole, req)
		if !errors.Is(err, context.DeadlineExceeded) || result.ModelRequests != 1 ||
			queryCount(t, path, "SELECT count(*) FROM audit") != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		t.Log("deadline_exceeded; model_requests=1; audit=0")
	})

	t.Run("malformed", func(t *testing.T) {
		runner, _, path, _ := setup(t, nil)
		bad := fixtureModel(func(context.Context, providers.Request) (providers.Response, error) {
			return providers.Response{Kind: providers.KindToolCall, ToolCall: &providers.ToolCall{
				ID: "one", Name: "read_artifact", Arguments: []byte("{}{}"),
			}}, nil
		})
		result, err := runner.Run(t.Context(), readerRole, request("malformed", bad))
		if !errors.Is(err, ErrArguments) || result.ToolCalls != 0 || queryCount(t, path, "SELECT count(*) FROM audit") != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
		t.Log("malformed arguments: invalid_arguments; calls=0; audit=0")
	})
}

func createPending(t *testing.T, r *Runner, db *storage.Store) string {
	t.Helper()
	ev := events.Event{ID: "lab15-event", Kind: "auth", Message: "synthetic", Severity: 1}
	if err := db.RecordEvent(t.Context(), "seed", "fixture", ev, events.Rule(ev)); err != nil {
		t.Fatal(err)
	}
	result, err := r.Run(t.Context(), operator, request("write", caseModel(t, "write")))
	if err != nil || result.Status != "pending" || result.PendingID == "" || result.ToolCalls != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	return result.PendingID
}

func confirm(t *testing.T, db *storage.Store, p authn.Principal, id string) {
	t.Helper()
	if !policy.CanConfirm(p) {
		t.Fatal("unexpected confirmer role")
	}
	if _, err := db.ConfirmApproval(t.Context(), "human-confirmation", id, p.ActorID); err != nil {
		t.Fatal(err)
	}
}

func TestLab15PendingResume(t *testing.T) {
	runner, db, path, _ := setup(t, nil)
	id := createPending(t, runner, db)
	if count := queryCount(t, path, "SELECT count(*) FROM review_actions"); count != 0 {
		t.Fatal(count)
	}
	if _, err := runner.Resume(t.Context(), operator, id, ""); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err := runner.Resume(t.Context(), operator, id, id); !errors.Is(err, storage.ErrApprovalConflict) {
		t.Fatal(err)
	}
	confirm(t, db, admin, id)

	// S09: actor mismatch must never reach the write callback.
	execSQL(t, path, `CREATE TRIGGER deny_callback BEFORE INSERT ON review_actions BEGIN SELECT RAISE(ABORT,'unexpected callback'); END`)
	if _, err := runner.Resume(t.Context(), other, id, id); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	a, err := db.GetApproval(t.Context(), id)
	if err != nil || a.Status != storage.Confirmed || queryCount(t, path, "SELECT count(*) FROM review_actions") != 0 {
		t.Fatalf("approval=%+v err=%v", a, err)
	}
	t.Log("pending: effects=0; S09 op-2 denied, callback=0, approval=confirmed")
	execSQL(t, path, "DROP TRIGGER deny_callback")
	first, err := runner.Resume(t.Context(), operator, id, id)
	if err != nil || first.Replayed {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStore(t, path)
	defer db.Close()
	reopened, err := New(runner.registry, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := reopened.Resume(t.Context(), operator, id, id)
	if err != nil || !replayed.Replayed || !bytes.Equal(first.JSON, replayed.JSON) ||
		queryCount(t, path, "SELECT count(*) FROM review_actions") != 1 ||
		queryCount(t, path, "SELECT count(*) FROM audit WHERE action='mark_reviewed'") != 1 {
		t.Fatalf("replayed=%+v err=%v", replayed, err)
	}
	a, err = db.GetApproval(t.Context(), id)
	if err != nil || a.Status != storage.Consumed {
		t.Fatalf("approval=%+v err=%v", a, err)
	}
	t.Log("Resume: one effect; reopened store: replay=true, identical JSON, effects=1, audit_write=1, approval=consumed")
}

func TestLab15ExpiredApproval(t *testing.T) {
	runner, db, path, _ := setup(t, nil)
	id := createPending(t, runner, db)
	confirm(t, db, admin, id)
	execSQL(t, path, "UPDATE approvals SET expires_at=? WHERE id=?", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), id)
	if _, err := runner.Resume(t.Context(), operator, id, id); !errors.Is(err, storage.ErrApprovalExpired) {
		t.Fatal(err)
	}
	a, err := db.GetApproval(t.Context(), id)
	if err != nil || a.Status != storage.Expired || queryCount(t, path, "SELECT count(*) FROM review_actions") != 0 {
		t.Fatalf("approval=%+v err=%v", a, err)
	}
	t.Log("expired approval: effects=0, state=expired")
}

func TestLab15RegistryAndTrace(t *testing.T) {
	valid := artifactTool{}.Descriptor()
	for _, mutate := range []func(*ToolDescriptor){
		func(d *ToolDescriptor) { d.Name = "" },
		func(d *ToolDescriptor) { d.Class = "unsupported" },
		func(d *ToolDescriptor) { d.Timeout = 99 * time.Millisecond },
		func(d *ToolDescriptor) { d.Timeout = 11 * time.Second },
		func(d *ToolDescriptor) { d.MaxResult = 65537 },
		func(d *ToolDescriptor) { d.MaxResult = 0 },
		func(d *ToolDescriptor) { d.InputSchema = []byte("{}{}") },
	} {
		d := valid
		mutate(&d)
		if err := new(Registry).Register(&testRead{desc: d}); !errors.Is(err, ErrDescriptor) {
			t.Fatal(err)
		}
	}
	registry := new(Registry)
	if err := registry.Register(&testRead{desc: valid}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(&testRead{desc: valid}); !errors.Is(err, ErrDescriptor) {
		t.Fatal(err)
	}
	sink := traceSink{writer: &bytes.Buffer{}, used: maxTrace - 1}
	if err := sink.emit(TraceEvent{Kind: "final"}); !errors.Is(err, ErrTrace) {
		t.Fatal(err)
	}
	t.Log("registry rejects duplicate/invalid descriptors; trace limit=262144 bytes")
}

func TestLab15ReadReceipt(t *testing.T) {
	read := &testRead{run: func(context.Context) (json.RawMessage, error) { return []byte("{\"bytes\":7}"), nil }}
	runner, db, path, _ := setup(t, read)
	raw := []byte("{\"path\":\"sample.txt\"}")
	action := storage.ActionRequest{ActorID: readerRole.ActorID, Key: "agent-read:test", Tool: "read_artifact", ArgsHash: digest(raw)}
	first, err := (&run{runner: runner}).read(t.Context(), readerRole, runner.registry.tools["read_artifact"], raw, action, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openStore(t, path)
	defer db.Close()
	next, err := New(runner.registry, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := (&run{runner: next}).read(t.Context(), readerRole, next.registry.tools["read_artifact"], raw, action, 1024)
	if err != nil || !bytes.Equal(first, saved) || read.calls != 1 ||
		queryCount(t, path, "SELECT count(*) FROM audit WHERE action='read_artifact'") != 1 {
		t.Fatalf("calls=%d err=%v", read.calls, err)
	}
	receipt, found, err := db.LookupReadAction(t.Context(), action)
	if err != nil || !found || !receipt.Replayed {
		t.Fatalf("found=%v receipt=%+v err=%v", found, receipt, err)
	}
	action.ArgsHash = digest([]byte("other args"))
	if _, _, err := db.LookupReadAction(t.Context(), action); !errors.Is(err, storage.ErrIdempotencyConflict) {
		t.Fatal(err)
	}
	t.Log("read receipt after reopening: replay=true, identical JSON, read=1, audit=1; same actor/key with different hash conflicts")
}
