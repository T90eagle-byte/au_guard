package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"example.org/auguard/internal/store"
)

func TestLab10HTTPRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "var", "state.db")
	open := func() (*store.Store, http.Handler) {
		t.Helper()
		db, err := store.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		s, _ := labServer()
		s.Store, s.Readiness = db, readyFunc(db.PingContext)
		return db, s.Handler()
	}
	db, h := open()
	expectStatus(t, request(h, "GET", "/readyz", "", ""), 200)
	event := `{"id":"evt-007","kind":"auth","severity":3,"message":"O'Reilly; SELECT 1"}`
	expectStatus(t, labPost(h, "/v1/events", event, 2), 200)
	expectStatus(t, labPost(h, "/v1/events", event, 2), 409)
	a := createApproval(t, h)
	expectStatus(t, labPost(h, confirmRoute(a.ID), "{}", 3), 200)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, h = open()
	decisions, err := db.ListDecisions(ctx)
	if err != nil || len(decisions) != 1 || decisions[0].Action != "observe" {
		t.Fatalf("durable decisions: %v, %v", decisions, err)
	}
	mark := func(h http.Handler, arguments string, keys ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", reviewRoute, strings.NewReader(markInput(a.ID, arguments)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+labToken(2))
		for _, key := range keys {
			r.Header.Add("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expectStatus(t, mark(h, reviewArgs, "key-1", "key-2"), 400)
	first := mark(h, reviewArgs, "key-1")
	expectStatus(t, first, 200)
	if first.Header().Get("Idempotency-Replayed") != "" {
		t.Fatal("first execution marked as replay")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, h = open()
	repeated := mark(h, reviewArgs, "key-1")
	expectStatus(t, repeated, 200)
	if repeated.Header().Get("Idempotency-Replayed") != "true" || !bytes.Equal(first.Body.Bytes(), repeated.Body.Bytes()) {
		t.Fatal("replayed response changed")
	}
	expectStatus(t, mark(h, strings.Replace(reviewArgs, "investigated", "follow_up", 1), "key-1"), 409)
	expectStatus(t, mark(h, reviewArgs), 409)
	t.Log("HTTP restart: readiness 200, duplicate 409, confirmed approval restored, replay 200 (exact bytes), conflict 409")
}
