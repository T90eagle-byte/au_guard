package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func cancelRoute(id string) string { return "/v1/approvals/" + id + "/cancel" }

func TestLab09CancelApproval(t *testing.T) {
	for _, initial := range []approvalStatus{pending, confirmed} {
		t.Run(string(initial), func(t *testing.T) {
			s, logs := labServer()
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			testReviewState(s).now = func() time.Time { return now }
			h := s.Handler()
			entry := createApproval(t, h)
			if initial == confirmed {
				expectStatus(t, labPost(h, confirmRoute(entry.ID), "{}", 3), 200)
			}
			response := labPost(h, cancelRoute(entry.ID), "{}", 3)
			expectStatus(t, response, 200)
			var result approval
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil ||
				result.ID != entry.ID || result.ActorID != entry.ActorID ||
				result.Status != canceled || result.CanceledBy != "administrator" ||
				result.Digest != entry.Digest || len(testReviewState(s).reviews) != 0 ||
				testReviewState(s).approvals[entry.ID].Status != canceled {
				t.Fatal("отмена вернула или сохранила некорректное состояние")
			}
			retry := labPost(h, cancelRoute(entry.ID), "{}", 3)
			confirm := labPost(h, confirmRoute(entry.ID), "{}", 3)
			mark := labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2)
			expectStatus(t, retry, 409)
			expectStatus(t, confirm, 409)
			expectStatus(t, mark, 409)
			now = entry.ExpiresAt.Add(time.Second)
			expectStatus(t, labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2), 409)
			if testReviewState(s).approvals[entry.ID].Status != canceled || len(testReviewState(s).reviews) != 0 {
				t.Fatal("отменённая заявка поменяла статус или добавила запись ReviewLog")
			}
			found := make(map[int]bool)
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				var record struct {
					Operation  string `json:"operation"`
					ActorID    string `json:"actor_id"`
					ApprovalID string `json:"approval_id"`
					Outcome    int    `json:"outcome"`
				}
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if record.Operation == "/v1/approvals/{id}/cancel" && record.ActorID == "administrator" && record.ApprovalID == entry.ID {
					found[record.Outcome] = true
				}
			}
			if !found[200] || !found[409] {
				t.Fatal("в аудите отсутствуют успешно выполненная и повторная отмена")
			}
			t.Logf("Отмена %s: HTTP 200 canceled; повтор, подтверждение и исполнение: HTTP 409; ReviewLog: %d",
				initial, len(testReviewState(s).reviews))
		})
	}
}

func TestLab09CancelDenials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   byte
		body   string
		status int
	}{
		{"unauthenticated", 0, "{}", 401},
		{"reader", 1, "{}", 403},
		{"operator", 2, "{}", 403},
		{"nonempty_body", 3, `{"canceled_by":"client"}`, 400},
		{"expired", 3, "{}", 410},
		{"consumed", 3, "{}", 409},
		{"unknown_id", 3, "{}", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := labServer()
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			testReviewState(s).now = func() time.Time { return now }
			h := s.Handler()
			entry := createApproval(t, h)
			id := entry.ID
			wantState := pending
			switch tc.name {
			case "expired":
				now = entry.ExpiresAt
				wantState = expired
			case "consumed":
				expectStatus(t, labPost(h, confirmRoute(id), "{}", 3), 200)
				expectStatus(t, labPost(h, reviewRoute, markInput(id, reviewArgs), 2), 200)
				wantState = consumed
			case "unknown_id":
				id = strings.Repeat("0", 32)
				if id == entry.ID {
					id = strings.Repeat("1", 32)
				}
			}
			previous := len(testReviewState(s).reviews)
			result := labPost(h, cancelRoute(id), tc.body, tc.role)
			expectStatus(t, result, tc.status)
			if testReviewState(s).approvals[entry.ID].Status != wantState || len(testReviewState(s).reviews) != previous {
				t.Fatal("отклонённая отмена изменила состояние или ReviewLog")
			}
			t.Logf("HTTP %d %s", result.Code, strings.TrimSpace(result.Body.String()))
		})
	}
}

func TestLab09CancelConcurrentMark(t *testing.T) {
	s, _ := labServer()
	h := s.Handler()
	entry := createApproval(t, h)
	expectStatus(t, labPost(h, confirmRoute(entry.ID), "{}", 3), 200)
	start := make(chan struct{})
	cancelResult := make(chan int, 1)
	markResult := make(chan int, 1)
	go func() {
		<-start
		cancelResult <- labPost(h, cancelRoute(entry.ID), "{}", 3).Code
	}()
	go func() {
		<-start
		markResult <- labPost(h, reviewRoute, markInput(entry.ID, reviewArgs), 2).Code
	}()
	close(start)
	cancelCode, markCode := <-cancelResult, <-markResult
	state, reviews := testReviewState(s).approvals[entry.ID].Status, len(testReviewState(s).reviews)
	switch {
	case cancelCode == 200 && markCode == 409 && state == canceled && reviews == 0:
	case cancelCode == 409 && markCode == 200 && state == consumed && reviews == 1:
	default:
		t.Fatalf("cancel=%d mark=%d status=%s ReviewLog=%d", cancelCode, markCode, state, reviews)
	}
	t.Logf("Отмена: HTTP %d; исполнение: HTTP %d; итог: %s; ReviewLog: %d", cancelCode, markCode, state, reviews)
}
