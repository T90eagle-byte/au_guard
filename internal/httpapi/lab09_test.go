package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/tools"
)

const (
	approvalInput = `{"tool":"mark_reviewed","arguments":{"event_id":"evt-007","resolution_code":"investigated"}}`
	reviewArgs    = `{"event_id":"evt-007","resolution_code":"investigated"}`
	reviewRoute   = "/v1/tools/mark_reviewed"
)

func labToken(number byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{number}, 32))
}

func labRecord(actor string, role authn.Role, number byte) authn.TokenRecord {
	return authn.TokenRecord{ActorID: actor, Role: role, SHA256: sha256.Sum256([]byte(labToken(number)))}
}

func labServer() (*Server, *bytes.Buffer) {
	s, _, logs := setup()
	s.Tokens = []authn.TokenRecord{
		labRecord("reader", authn.Reader, 1),
		labRecord("operator", authn.Operator, 2),
		labRecord("administrator", authn.Administrator, 3),
		labRecord("other-operator", authn.Operator, 4),
		// Проверяем запрет self-confirm даже при ошибочной подаче одной actor ID
		// с двумя разными ролями в middleware в обход проверок загрузчика.
		labRecord("operator", authn.Administrator, 5),
	}
	s.approvals = newReviewState()
	return s, logs
}

func labPost(h http.Handler, path, body string, credential byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if credential != 0 {
		r.Header.Set("Authorization", "Bearer "+labToken(credential))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", w.Code, status, w.Body.String())
	}
}

func createApproval(t *testing.T, h http.Handler) approval {
	t.Helper()
	response := labPost(h, "/v1/approvals", approvalInput, 2)
	expectStatus(t, response, 201)
	var entry approval
	if err := json.Unmarshal(response.Body.Bytes(), &entry); err != nil ||
		!validApprovalID(entry.ID) || entry.Status != pending || entry.ActorID != "operator" ||
		entry.Tool != policy.MarkReviewed || len(entry.Digest) != 64 {
		t.Fatalf("некорректный ответ: %s", response.Body.String())
	}
	return entry
}

func confirmRoute(id string) string { return "/v1/approvals/" + id + "/confirm" }
func markInput(id, arguments string) string {
	return fmt.Sprintf(`{"approval_id":%q,"arguments":%s}`, id, arguments)
}

func TestLab09ApprovalCycleAndAudit(t *testing.T) {
	s, logs := labServer()
	h := s.Handler()
	entry := createApproval(t, h)
	t.Logf("create: HTTP 201 status=%s actor=%s tool=%s", entry.Status, entry.ActorID, entry.Tool)
	expectStatus(t, labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2), 409)
	if len(testReviewState(s).reviews) != 0 {
		t.Fatal("pending уже создал эффект")
	}
	confirm := labPost(h, confirmRoute(entry.ID), "{}", 3)
	expectStatus(t, confirm, 200)
	var updated approval
	if err := json.Unmarshal(confirm.Body.Bytes(), &updated); err != nil ||
		updated.Status != confirmed || updated.ConfirmerID != "administrator" || updated.Digest != entry.Digest ||
		len(testReviewState(s).reviews) != 0 {
		t.Fatal("некорректное подтверждение или преждевременный эффект")
	}
	t.Logf("confirm: HTTP 200 status=%s confirmer=%s", updated.Status, updated.ConfirmerID)
	// Передаём те же поля в другом порядке и с другим форматированием.
	result := labPost(h, reviewRoute, markInput(entry.ID, `{ "resolution_code": "investigated", "event_id":"evt-007" }`), 2)
	expectStatus(t, result, 200)
	var review tools.ReviewEntry
	if err := json.Unmarshal(result.Body.Bytes(), &review); err != nil ||
		review != (tools.ReviewEntry{EventID: "evt-007", ActorID: "operator", ResolutionCode: "investigated", ApprovalID: entry.ID}) ||
		len(testReviewState(s).reviews) != 1 || testReviewState(s).reviews[0] != review || testReviewState(s).approvals[entry.ID].Status != consumed {
		t.Fatal("эффект или переход состояния некорректны")
	}
	t.Logf("execute: HTTP 200 actor=%s event=%s review_log=%d", review.ActorID, review.EventID, len(testReviewState(s).reviews))
	repeat := labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2)
	expectStatus(t, repeat, 409)
	for _, field := range []string{"request_id", "actor_id", "role", "tool", "outcome", "approval_id"} {
		if !strings.Contains(logs.String(), fmt.Sprintf("%q:", field)) {
			t.Errorf("нет поля аудита %s", field)
		}
	}
	for _, outcome := range []int{200, 409} {
		if !strings.Contains(logs.String(), fmt.Sprintf(`"outcome":%d,"approval_id":"%s"`, outcome, entry.ID)) {
			t.Errorf("нет записи аудита для HTTP %d", outcome)
		}
	}
	for _, sensitive := range []string{labToken(2), labToken(3), "investigated", "evt-007", entry.Digest, "Authorization"} {
		if strings.Contains(logs.String(), sensitive) {
			t.Error("чувствительные данные попали в журнал")
		}
	}
}

func TestLab09DenialsAndBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		body   string
		role   byte
		status int
	}{
		{"missing_bearer", "/v1/events", valid, 0, 401},
		{"reader_ingest", "/v1/events", valid, 1, 403},
		{"reader_hash", "/v1/tools/hash_artifact", `{"path":"alpha.txt"}`, 1, 403},
		{"body_role", "/v1/events", strings.Replace(valid, "}", `,"role":"administrator"}`, 1), 2, 400},
		{"executable_field", "/v1/tools/hash_artifact", `{"path":"alpha.txt","executable":"fixture"}`, 2, 400},
		{"unsupported_tool", "/v1/approvals", strings.Replace(approvalInput, "mark_reviewed", "hash_artifact", 1), 2, 422},
		{"supplied_confirmer", "/v1/approvals", strings.Replace(approvalInput, "{", `{"confirmer_id":"administrator",`, 1), 2, 400},
		{"supplied_digest", "/v1/approvals", strings.Replace(approvalInput, `"event_id":`, `"hash":"fixture","event_id":`, 1), 2, 400},
		{"second_object", "/v1/approvals", approvalInput + "{}", 2, 400},
		{"invalid_id", "/v1/approvals", strings.Replace(approvalInput, "evt-007", "bad id", 1), 2, 422},
		{"invalid_resolution", "/v1/approvals", strings.Replace(approvalInput, "investigated", "other", 1), 2, 422},
		{"direct_mark", reviewRoute, `{"arguments":` + reviewArgs + "}", 2, 403},
		{"wrong_approval_id", reviewRoute, markInput(strings.Repeat("f", 32), reviewArgs), 2, 404},
		{"another_actor", reviewRoute, markInput("APPROVAL_ID", reviewArgs), 4, 403},
		{"wrong_resolution", reviewRoute, markInput("APPROVAL_ID", strings.Replace(reviewArgs, "investigated", "follow_up", 1)), 2, 403},
		{"wrong_event", reviewRoute, markInput("APPROVAL_ID", strings.Replace(reviewArgs, "evt-007", "evt-008", 1)), 2, 403},
		{"administrator_mark", reviewRoute, markInput("APPROVAL_ID", reviewArgs), 3, 403},
		{"self_confirm", "/v1/approvals/APPROVAL_ID/confirm", "{}", 5, 403},
		{"operator_confirm", "/v1/approvals/APPROVAL_ID/confirm", "{}", 2, 403},
		{"confirm_body", "/v1/approvals/APPROVAL_ID/confirm", `{"actor_id":"operator"}`, 3, 400},
		{"repeat_confirm", "/v1/approvals/APPROVAL_ID/confirm", "{}", 3, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := labServer()
			h := s.Handler()
			entry := createApproval(t, h)
			if tc.path == reviewRoute || tc.name == "repeat_confirm" {
				expectStatus(t, labPost(h, confirmRoute(entry.ID), "{}", 3), 200)
			}
			result := labPost(h, strings.ReplaceAll(tc.path, "APPROVAL_ID", entry.ID), strings.ReplaceAll(tc.body, "APPROVAL_ID", entry.ID), tc.role)
			expectStatus(t, result, tc.status)
			if len(testReviewState(s).reviews) != 0 {
				t.Fatal("запрос с отказом изменил журнал review")
			}
			t.Logf("HTTP %d %s", result.Code, strings.TrimSpace(result.Body.String()))
		})
	}
	t.Run("wrong_tool_binding", func(t *testing.T) {
		s, _ := labServer()
		h := s.Handler()
		entry := createApproval(t, h)
		expectStatus(t, labPost(h, confirmRoute(entry.ID), "{}", 3), 200)
		altered := testReviewState(s).approvals[entry.ID]
		altered.Tool = policy.HashArtifact
		testReviewState(s).approvals[entry.ID] = altered
		expectStatus(t, labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2), 403)
		if len(testReviewState(s).reviews) != 0 {
			t.Fatal("чужой tool получил эффект")
		}
	})
}

func TestLab09TTL(t *testing.T) {
	for _, state := range []approvalStatus{pending, confirmed} {
		t.Run(string(state), func(t *testing.T) {
			s, _ := labServer()
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			testReviewState(s).now = func() time.Time { return now }
			h := s.Handler()
			entry := createApproval(t, h)
			if entry.ExpiresAt.Sub(now) != 2*time.Minute {
				t.Fatal("неверный TTL")
			}
			path, body, role := confirmRoute(entry.ID), "{}", byte(3)
			if state == confirmed {
				expectStatus(t, labPost(h, path, body, role), 200)
				path, body, role = reviewRoute, markInput(entry.ID, reviewArgs), 2
			}
			now = entry.ExpiresAt
			expectStatus(t, labPost(h, path, body, role), 410)
			if testReviewState(s).approvals[entry.ID].Status != expired || len(testReviewState(s).reviews) != 0 {
				t.Fatal("истёкшая заявка осталась активной")
			}
			now = now.Add(-time.Second)
			expectStatus(t, labPost(h, path, body, role), 410)
			t.Log("HTTP 410 на границе TTL и после перевода заявки в expired")
		})
	}
}

func TestLab09ConcurrentMark(t *testing.T) {
	s, _ := labServer()
	h := s.Handler()
	entry := createApproval(t, h)
	expectStatus(t, labPost(h, confirmRoute(entry.ID), "{}", 3), 200)
	start := make(chan struct{})
	outcomes := make(chan int, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for range 2 {
		go func() {
			ready.Done()
			<-start
			outcomes <- labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2).Code
		}()
	}
	ready.Wait()
	close(start)
	counts := make(map[int]int)
	for range 2 {
		counts[<-outcomes]++
	}
	if counts[200] != 1 || counts[409] != 1 || len(testReviewState(s).reviews) != 1 ||
		testReviewState(s).approvals[entry.ID].Status != consumed {
		t.Fatalf("HTTP: %v, review_log: %d", counts, len(testReviewState(s).reviews))
	}
	t.Log("Один HTTP 200, один HTTP 409, одна запись ReviewLog")
}

type labReader func(context.Context, string) ([]byte, error)

func (f labReader) Read(ctx context.Context, path string) ([]byte, error) { return f(ctx, path) }

func TestLab09ArtifactPrincipal(t *testing.T) {
	s, _ := labServer()
	called := false
	s.Artifacts = labReader(func(ctx context.Context, path string) ([]byte, error) {
		called = true
		p, ok := authn.FromContext(ctx)
		if !ok || p.ActorID != "reader" || p.Role != authn.Reader || path != "alpha.txt" {
			t.Fatal("ошибка передачи доверенного Principal или пути")
		}
		return []byte("alpha"), nil
	})
	h := s.Handler()
	expectStatus(t, labPost(h, "/v1/tools/read_artifact", `{"path":"alpha.txt"}`, 0), 401)
	if called {
		t.Fatal("инструмент вызван без principal")
	}
	response := labPost(h, "/v1/tools/read_artifact", `{"path":"alpha.txt"}`, 1)
	expectStatus(t, response, 200)
	if !called || !strings.Contains(response.Body.String(), `"YWxwaGE="`) {
		t.Fatal("инструмент чтения не вернул байты")
	}
}
