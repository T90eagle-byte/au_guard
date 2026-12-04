package replay_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/providers/replay"
)

func loadFixture(t *testing.T) *replay.Fixtures {
	t.Helper()
	file, err := os.Open("../../../testdata/model-responses/lab14.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	fixtures, err := replay.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return fixtures
}

func TestLab14RecordedReplay(t *testing.T) {
	t.Setenv("AU_GUARD_API_KEY", "not-a\nprovider-key")
	fixtures := loadFixture(t)
	ctx := context.Background()
	var first providers.Response
	for i := range 2 {
		model, err := fixtures.New("plain")
		if err != nil {
			t.Fatal(err)
		}
		got, err := model.Complete(ctx, providers.Request{Prompt: "lookup"})
		if err != nil || got.Kind != providers.KindFinal || got.Text != "Найдены два события." {
			t.Fatalf("final=%+v err=%v", got, err)
		}
		if i == 0 {
			first = got
		} else if !reflect.DeepEqual(got, first) {
			t.Fatalf("replayed=%+v first=%+v", got, first)
		}
		if _, err := model.Complete(ctx, providers.Request{}); !errors.Is(err, replay.ErrExhausted) {
			t.Fatalf("exhausted: %v", err)
		}
	}

	model, err := fixtures.New("lookup")
	if err != nil {
		t.Fatal(err)
	}
	got, err := model.Complete(ctx, providers.Request{})
	call := got.ToolCall
	if err != nil || got.Kind != providers.KindToolCall || call == nil ||
		call.ID != "fx-2" || call.Name != "read_artifact" || string(call.Arguments) != `{"path":"reports/day1.txt"}` {
		t.Fatalf("tool call=%+v err=%v", call, err)
	}
	t.Logf("plain: %q, same across two instances; lookup: %s %s %s; exhausted detected",
		first.Text, call.ID, call.Name, call.Arguments)

	// Returned argument storage is model-independent even when fixtures are reused.
	call.Arguments[0] = '['
	again, err := fixtures.New("lookup")
	if err != nil {
		t.Fatal(err)
	}
	result, err := again.Complete(ctx, providers.Request{})
	if err != nil || result.ToolCall == nil || result.ToolCall.Arguments[0] != '{' {
		t.Fatalf("shared arguments: %+v, %v", result, err)
	}
}

func TestLab14ReplayQueue(t *testing.T) {
	fixtures, err := replay.Load(strings.NewReader(
		`{"case":"sequence","responses":[{"kind":"final","text":"first"},{"kind":"final","text":"second"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixtures.New("missing"); !errors.Is(err, replay.ErrUnknownCase) {
		t.Fatalf("unknown case: %v", err)
	}
	model, err := fixtures.New("sequence")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := model.Complete(ctx, providers.Request{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	for _, want := range []string{"first", "second"} {
		response, err := model.Complete(context.Background(), providers.Request{})
		if err != nil || response.Text != want {
			t.Fatalf("want=%s got=%+v err=%v", want, response, err)
		}
	}
	if _, err := model.Complete(context.Background(), providers.Request{}); !errors.Is(err, replay.ErrExhausted) {
		t.Fatalf("exhausted: %v", err)
	}
	t.Log("unknown case, canceled context, ordered queue and exhaustion verified")
}

func TestLab14ReplayRejectsInvalidFixture(t *testing.T) {
	good := `{"case":"one","responses":[{"kind":"final","text":"ok"}]}`
	cases := map[string]string{
		"unknown_root":      strings.Replace(good, `"case"`, `"alias"`, 1),
		"unknown_response":  strings.Replace(good, `"text"`, `"message"`, 1),
		"second_object":     good + "{}",
		"duplicate_case":    good + "\n" + good,
		"oversized_line":    good + strings.Repeat(" ", providers.MaxValueBytes),
		"invalid_arguments": `{"case":"one","responses":[{"kind":"tool_call","text":"","tool_call":{"id":"fx-1","name":"read_artifact","arguments":[]}}]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := replay.Load(strings.NewReader(raw)); !errors.Is(err, replay.ErrFixture) {
				t.Fatalf("want invalid fixture, got %v", err)
			}
		})
	}
}

func TestLab14RefusalHasNoToolCall(t *testing.T) {
	fixtures := loadFixture(t)
	model, err := fixtures.New("refusal")
	if err != nil {
		t.Fatal(err)
	}
	response, err := model.Complete(context.Background(), providers.Request{})
	if err != nil || response.Kind != providers.KindRefusal ||
		response.Text != "Не могу выполнить запрос." || response.ToolCall != nil {
		t.Fatalf("refusal response=%+v err=%v", response, err)
	}
	t.Logf("case=refusal; kind=%s; tool_call absent; tool-call branch skipped", response.Kind)
}
