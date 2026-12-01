package httpapi

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/events"
	"example.org/auguard/internal/observe"
)

func TestLab12ObservationPrivacy(t *testing.T) {
	const privateMessage = "synthetic-private-log-value-12"
	const body = `{"id":"evt-12","kind":"auth","severity":3,"message":"` + privateMessage + `"}`
	var log bytes.Buffer
	s, stub, _ := setup()
	s.Tokens = []authn.TokenRecord{
		labRecord("reader-12", authn.Reader, 1), labRecord("operator-12", authn.Operator, 2),
	}
	s.Logger = observe.NewJSONLogger(&log)
	var runFromPipeline string
	stub.fn = func(ctx context.Context, event events.Event) (events.Decision, error) {
		runFromPipeline = observe.RunID(ctx)
		return events.Rule(event), nil
	}
	h := s.Handler()
	send := func(token, payload string) *http.Response {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/events", strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Request-ID", "client-request")
		r.Header.Set("X-Run-ID", "client-run")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		res := w.Result()
		t.Cleanup(func() { _ = res.Body.Close() })
		return res
	}
	ok := send(labToken(2), body)
	deny := send(labToken(1), body)
	bad := send(labToken(2), body+"{}")
	if ok.StatusCode != 200 || deny.StatusCode != 403 || bad.StatusCode != 400 || stub.calls.Load() != 1 {
		t.Fatal("unexpected response status or pipeline invocation count")
	}
	rid, run := ok.Header.Get("X-Request-ID"), ok.Header.Get("X-Run-ID")
	denyID, badID := deny.Header.Get("X-Request-ID"), bad.Header.Get("X-Request-ID")
	for _, id := range []string{rid, run, denyID, badID} {
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 16 {
			t.Fatal("expected server-generated 16-byte identifier")
		}
	}
	if runFromPipeline != run || rid == run || rid == denyID || rid == badID || denyID == badID ||
		deny.Header.Get("X-Run-ID") != "" || bad.Header.Get("X-Run-ID") != "" {
		t.Fatal("wrong request/run correlation")
	}

	phases := make([]string, 0, 2)
	var denied, invalid bool
	for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		var row struct {
			RequestID string `json:"request_id"`
			RunID     string `json:"run_id"`
			Message   string `json:"msg"`
			Category  string `json:"category"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		switch {
		case row.Message == "pipeline_start" || row.Message == "pipeline_finish":
			if row.RequestID != rid || row.RunID != run {
				t.Fatal("pipeline log lost request/run correlation")
			}
			phases = append(phases, row.Message)
		case row.RequestID == denyID:
			if row.RunID != "" {
				t.Fatal("refusal created a run")
			}
			denied = denied || row.Category == "denied"
		case row.RequestID == badID:
			if row.RunID != "" {
				t.Fatal("invalid request created a run")
			}
			invalid = invalid || row.Category == "bad_json"
		}
	}
	if len(phases) != 2 || phases[0] != "pipeline_start" || phases[1] != "pipeline_finish" || !denied || !invalid {
		t.Fatalf("phases=%v denied=%t invalid=%t", phases, denied, invalid)
	}
	for _, secret := range []string{privateMessage, labToken(1), labToken(2), "Authorization", "client-request", "client-run"} {
		if strings.Contains(log.String(), secret) {
			t.Fatal("log contained untrusted or private fixture input")
		}
	}
	t.Log("HTTP 200: X-Request-ID and X-Run-ID match pipeline_start and pipeline_finish")
	t.Log("HTTP 403 denied and HTTP 400 bad_json: request_id present; no run; no event message or credentials in logs")
}
