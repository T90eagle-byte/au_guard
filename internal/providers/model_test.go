package providers_test

import (
	"errors"
	"strings"
	"testing"

	"example.org/auguard/internal/providers"
)

func TestLab14ResponseContract(t *testing.T) {
	final := providers.Response{Kind: providers.KindFinal, Text: strings.Repeat("я", providers.MaxValueBytes/2)}
	call := providers.Response{Kind: providers.KindToolCall, ToolCall: &providers.ToolCall{
		ID: "call_1", Name: "read_artifact", Arguments: []byte("{}"),
	}}
	for _, valid := range []providers.Response{final, call, {Kind: providers.KindRefusal, Text: "refused"}} {
		if err := providers.ValidateResponse(valid); err != nil {
			t.Fatal(err)
		}
	}

	bad := []struct {
		kind string
		text string
		call *providers.ToolCall
		err  error
	}{
		{"unsupported", "", nil, providers.ErrInvalidResponse},
		{providers.KindFinal, final.Text + "x", nil, providers.ErrInvalidResponse},
		{providers.KindFinal, "", call.ToolCall, providers.ErrInvalidResponse},
		{providers.KindRefusal, "", call.ToolCall, providers.ErrInvalidResponse},
		{providers.KindToolCall, "", nil, providers.ErrInvalidResponse},
		{providers.KindToolCall, "", &providers.ToolCall{ID: "", Name: "read_artifact", Arguments: []byte("{}")}, providers.ErrInvalidResponse},
		{providers.KindToolCall, "", &providers.ToolCall{ID: "one", Name: "bad name", Arguments: []byte("{}")}, providers.ErrInvalidResponse},
		{providers.KindToolCall, "", &providers.ToolCall{ID: "one", Name: "tool", Arguments: []byte("{}{}")}, providers.ErrInvalidArguments},
		{providers.KindToolCall, "", &providers.ToolCall{ID: "one", Name: "tool", Arguments: []byte("{}" + strings.Repeat(" ", providers.MaxValueBytes))}, providers.ErrInvalidArguments},
	}
	for i, test := range bad {
		err := providers.ValidateResponse(providers.Response{Kind: test.kind, Text: test.text, ToolCall: test.call})
		if !errors.Is(err, test.err) {
			t.Fatalf("case %d: want %v, got %v", i, test.err, err)
		}
	}
	t.Log("64 KiB enforced in bytes; response kind, tool ID/name and exactly one arguments object verified")
}
