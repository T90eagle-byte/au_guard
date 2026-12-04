package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"unicode/utf8"
)

const (
	KindFinal     = "final"
	KindToolCall  = "tool_call"
	KindRefusal   = "refusal"
	MaxValueBytes = 64 << 10
)

var (
	ErrInvalidResponse  = errors.New("invalid model response")
	ErrInvalidArguments = errors.New("invalid tool arguments")
	toolName            = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
	toolCallID          = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type Request struct {
	Messages []Message  `json:"messages"`
	Tools    []ToolSpec `json:"tools,omitempty"`

	// Prompt is retained for the static model from lab 2.
	Prompt string `json:"-"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type Response struct {
	Kind     string    `json:"kind"`
	Text     string    `json:"text"`
	ToolCall *ToolCall `json:"tool_call,omitempty"`
}

type Model interface {
	Complete(context.Context, Request) (Response, error)
}

func ValidateResponse(response Response) error {
	if len(response.Text) > MaxValueBytes || !utf8.ValidString(response.Text) {
		return ErrInvalidResponse
	}
	switch response.Kind {
	case KindFinal, KindRefusal:
		if response.ToolCall != nil {
			return ErrInvalidResponse
		}
	case KindToolCall:
		if response.ToolCall == nil || !toolCallID.MatchString(response.ToolCall.ID) ||
			!toolName.MatchString(response.ToolCall.Name) {
			return ErrInvalidResponse
		}
		raw := response.ToolCall.Arguments
		object := bytes.TrimLeft(raw, " \t\r\n")
		if len(raw) > MaxValueBytes || len(object) == 0 || object[0] != '{' ||
			!utf8.Valid(raw) || !json.Valid(raw) {
			return ErrInvalidArguments
		}
	default:
		return ErrInvalidResponse
	}
	return nil
}
