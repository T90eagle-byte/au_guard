package httpapi

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/events"
)

type ingestStub struct {
	calls          int
	gotEvent       events.Event
	returnDecision events.Decision
	returnErr      error
}

func (s *ingestStub) Ingest(_ context.Context, event events.Event) (events.Decision, error) {
	s.calls++
	s.gotEvent = event
	return s.returnDecision, s.returnErr
}

func observeIngest(t *testing.T, stub *ingestStub, method, body, contentType string, credential byte, status int, code string) {
	t.Helper()
	var logs bytes.Buffer
	s := &Server{
		Ingestor: stub, Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		Tokens: []authn.TokenRecord{labRecord("operator-11", authn.Operator, 2), labRecord("reader-11", authn.Reader, 1)},
	}
	req := httptest.NewRequest(method, "/v1/events", strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Request-ID", "client-test-id")
	if credential != 0 {
		req.Header.Set("Authorization", "Bearer "+labToken(credential))
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != status || res.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("status=%d content-type=%q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	id := res.Header.Get("X-Request-ID")
	raw, err := hex.DecodeString(id)
	if err != nil || len(raw) != 16 || id == req.Header.Get("X-Request-ID") {
		t.Fatal("response did not contain a server-generated request ID")
	}

	if code == "" {
		var got events.Decision
		if err := json.NewDecoder(res.Body).Decode(&got); err != nil || got != stub.returnDecision ||
			stub.gotEvent.ID != got.EventID || stub.calls != 1 {
			t.Fatalf("decision=%+v calls=%d err=%v", got, stub.calls, err)
		}
	} else {
		var body struct{ Error string }
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil || body.Error != code {
			t.Fatalf("wrong error response: %q, %v", body.Error, err)
		}
	}
	foundHTTP, foundAudit := false, false
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry struct {
			RequestID string `json:"request_id"`
			Status    int    `json:"status"`
			Outcome   int    `json:"outcome"`
			ActorID   string `json:"actor_id"`
			Role      string `json:"role"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.RequestID == id && entry.Status == status {
			foundHTTP = true
		}
		if entry.RequestID == id && entry.Outcome == status {
			foundAudit = true
			if status == 403 && (entry.ActorID != "reader-11" || entry.Role != "reader") {
				t.Fatal("denial did not record the trusted Principal")
			}
		}
	}
	if !foundHTTP || (method == http.MethodPost && !foundAudit) {
		t.Fatal("response ID does not match server logs")
	}
	for _, secret := range []string{"fixture-message-11", "fixture-processing-error", labToken(1), labToken(2), "Authorization"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("HTTP logs contain private fixture input")
		}
	}
	t.Logf("HTTP %d; Ingestor.calls=%d; request_id matches JSON log; message and Authorization absent", status, stub.calls)
}

const ingestEvent11 = `{"id":"evt-11","kind":"auth","severity":3,"message":"fixture-message-11"}`

func TestIngestHandlerContract(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		stub := &ingestStub{returnDecision: events.Decision{EventID: "evt-11", Action: "observe", Reason: "low_severity"}}
		observeIngest(t, stub, "POST", ingestEvent11, "application/json", 2, 200, "")
		if stub.gotEvent != (events.Event{ID: "evt-11", Kind: "auth", Severity: 3, Message: "fixture-message-11"}) {
			t.Fatalf("wrong event: %+v", stub.gotEvent)
		}
	})
	t.Run("downstream_failure", func(t *testing.T) {
		stub := &ingestStub{returnErr: errors.New("fixture-processing-error")}
		observeIngest(t, stub, "POST", ingestEvent11, "application/json", 2, 500, "processing_failed")
		if stub.calls != 1 {
			t.Fatal("valid event did not reach failing Ingestor once")
		}
	})
	roleBody := strings.Replace(ingestEvent11, "}", `,"role":"administrator"}`, 1)
	for _, tc := range []struct {
		name, method, body, contentType string
		token                           byte
		status                          int
		code                            string
	}{
		{"unknown_field", "POST", roleBody, "application/json", 2, 400, "bad_json"},
		{"content_type", "POST", ingestEvent11, "text/plain", 2, 415, "unsupported_media_type"},
		{"severity", "POST", strings.Replace(ingestEvent11, `"severity":3`, `"severity":11`, 1), "application/json", 2, 422, "invalid_event"},
		{"body_limit", "POST", strings.Repeat("x", maxBody+1), "application/json", 2, 413, "body_too_large"},
		{"reader_cannot_write", "POST", roleBody, "application/json", 1, 403, "forbidden"},
		{"wrong_method", "GET", ingestEvent11, "application/json", 2, 405, "method_not_allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &ingestStub{}
			observeIngest(t, stub, tc.method, tc.body, tc.contentType, tc.token, tc.status, tc.code)
			if stub.calls != 0 || stub.gotEvent != (events.Event{}) {
				t.Fatal("rejected event reached Ingestor")
			}
		})
	}
}

func TestRejectsSecondJSONValue(t *testing.T) {
	stub := &ingestStub{}
	observeIngest(t, stub, "POST", ingestEvent11+"{}", "application/json", 2, 400, "one_value_required")
	if stub.calls != 0 {
		t.Fatal("second JSON value was not rejected before Ingestor")
	}
}
