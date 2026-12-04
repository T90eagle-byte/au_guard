package openaicompatible

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/strictjson"
)

func TestLab14EmptyContentFinishReason(t *testing.T) {
	file, err := os.Open("testdata/empty-content.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	fixtures := make(map[string]json.RawMessage)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row struct {
			Case string          `json:"case"`
			Wire json.RawMessage `json:"wire"`
		}
		if strictjson.DecodeObject(scanner.Bytes(), &row) != nil || fixtures[row.Case] != nil {
			t.Fatal("invalid or duplicate finish_reason fixture")
		}
		fixtures[row.Case] = row.Wire
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, kind string }{
		{"stop_empty", ""},
		{"length_empty", ""},
		{"content_filter_empty", ""},
		{"tool_calls_empty_without_call", ""},
		{"tool_calls_empty_with_call", providers.KindToolCall},
		{"stop_empty_with_refusal", providers.KindRefusal},
	}
	if len(fixtures) != len(cases) {
		t.Fatalf("got %d fixtures, want %d", len(fixtures), len(cases))
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var count atomic.Int32
			raw := fixtures[test.name]
			if raw == nil {
				t.Fatal("missing finish_reason fixture")
			}
			client := startClient(t, testProfile(t), func(w http.ResponseWriter, _ *http.Request) {
				count.Add(1)
				w.Write(raw)
			})
			result, err := client.Complete(context.Background(), testRequest())
			if count.Load() != 1 {
				t.Fatalf("want 1 HTTP request, got %d", count.Load())
			}
			if test.kind == "" {
				if !errors.Is(err, ErrInvalidResponse) {
					t.Fatalf("want invalid response, got %+v and %v", result, err)
				}
				t.Logf("%s: rejected, requests=1", test.name)
				return
			}
			if err != nil || result.Kind != test.kind {
				t.Fatalf("kind=%q, err=%v", result.Kind, err)
			}
			switch result.Kind {
			case providers.KindToolCall:
				if result.ToolCall == nil || result.ToolCall.ID != "empty-content-1" ||
					string(result.ToolCall.Arguments) != `{"path":"day1.txt"}` {
					t.Fatalf("proposal=%+v", result.ToolCall)
				}
			case providers.KindRefusal:
				if result.ToolCall != nil || result.Text != "Не могу выполнить запрос." {
					t.Fatalf("refusal=%+v", result)
				}
			}
			t.Logf("%s: accepted as %s, requests=1", test.name, result.Kind)
		})
	}
}
