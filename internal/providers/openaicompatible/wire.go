package openaicompatible

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/strictjson"
	"github.com/google/jsonschema-go/jsonschema"
)

var (
	ErrInvalidRequest  = errors.New("invalid model request")
	ErrInvalidResponse = errors.New("invalid provider response")
)

const finalSchema = `{"type":"object","properties":{"kind":{"type":"string","enum":["final"]},"text":{"type":"string"}},"required":["kind","text"],"additionalProperties":false}`

type wireRequest struct {
	Model          string        `json:"model"`
	Messages       []wireMessage `json:"messages"`
	Tools          []wireTool    `json:"tools,omitempty"`
	ResponseFormat *wireFormat   `json:"response_format,omitempty"`
}

type wireFormat struct {
	Type       string     `json:"type"`
	JSONSchema wireSchema `json:"json_schema"`
}

type wireSchema struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}

type wireTool struct {
	Type     string         `json:"type"`
	Function wireDefinition `json:"function"`
}

type wireDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type wireMessage struct {
	Role       string     `json:"role,omitempty"`
	Content    *string    `json:"content,omitempty"`
	Refusal    *string    `json:"refusal,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []wireCall `json:"tool_calls,omitempty"`
}

type wireCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireResponse struct {
	ID                string       `json:"id"`
	Object            string       `json:"object"`
	Created           int64        `json:"created"`
	Model             string       `json:"model"`
	SystemFingerprint string       `json:"system_fingerprint"`
	ServiceTier       string       `json:"service_tier"`
	Usage             *wireUsage   `json:"usage"`
	Choices           []wireChoice `json:"choices"`
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type wireChoice struct {
	Index        int         `json:"index"`
	FinishReason string      `json:"finish_reason"`
	Message      wireMessage `json:"message"`
	Logprobs     *struct{}   `json:"logprobs"`
}

func (c *Client) encodeRequest(request providers.Request) ([]byte, map[string]bool, error) {
	messages := request.Messages
	if len(messages) == 0 && request.Prompt != "" {
		messages = []providers.Message{{Role: "user", Content: request.Prompt}}
	}
	if len(messages) == 0 || (request.Prompt != "" && len(request.Messages) != 0) {
		return nil, nil, ErrInvalidRequest
	}
	outgoing := wireRequest{Model: c.model, Messages: make([]wireMessage, 0, len(messages))}
	var pending string
	for _, message := range messages {
		wire, err := encodeMessage(message, pending)
		if err != nil {
			return nil, nil, err
		}
		pending = ""
		if len(wire.ToolCalls) == 1 {
			pending = wire.ToolCalls[0].ID
		}
		outgoing.Messages = append(outgoing.Messages, wire)
	}
	if pending != "" {
		return nil, nil, ErrInvalidRequest
	}

	offered := make(map[string]bool, len(request.Tools))
	for _, spec := range request.Tools {
		if offered[spec.Name] || !c.schemas.Matches(spec) {
			return nil, nil, ErrInvalidRequest
		}
		offered[spec.Name] = true
		outgoing.Tools = append(outgoing.Tools, wireTool{Type: "function", Function: wireDefinition{
			Name: spec.Name, Description: spec.Description, Parameters: spec.InputSchema,
		}})
	}

	if c.structuredFinal != nil {
		outgoing.ResponseFormat = &wireFormat{Type: "json_schema", JSONSchema: wireSchema{
			Name: "au_guard_response", Strict: true, Schema: json.RawMessage(finalSchema),
		}}
	}
	body, err := json.Marshal(outgoing)
	if err != nil || len(body) > maxBodyBytes {
		return nil, nil, ErrInvalidRequest
	}
	return body, offered, nil
}

func encodeMessage(message providers.Message, pending string) (wireMessage, error) {
	if len(message.Content) > providers.MaxValueBytes || !utf8.ValidString(message.Content) {
		return wireMessage{}, ErrInvalidRequest
	}
	wire := wireMessage{Role: message.Role, Content: &message.Content}
	if pending != "" {
		if message.Role != "tool" || message.ToolCallID != pending || len(message.ToolCalls) != 0 {
			return wireMessage{}, ErrInvalidRequest
		}
		wire.ToolCallID = message.ToolCallID
		return wire, nil
	}
	if message.ToolCallID != "" || len(message.ToolCalls) > 1 {
		return wireMessage{}, ErrInvalidRequest
	}
	switch message.Role {
	case "system", "user":
		if len(message.ToolCalls) != 0 {
			return wireMessage{}, ErrInvalidRequest
		}
	case "assistant":
		if len(message.ToolCalls) == 1 {
			call := message.ToolCalls[0]
			response := providers.Response{Kind: providers.KindToolCall, ToolCall: &call}
			if providers.ValidateResponse(response) != nil {
				return wireMessage{}, ErrInvalidRequest
			}
			wire.ToolCalls = []wireCall{{Type: "function", ID: call.ID, Function: wireFunction{
				Name: call.Name, Arguments: string(call.Arguments),
			}}}
		}
	default:
		return wireMessage{}, ErrInvalidRequest
	}
	return wire, nil
}

func (c *Client) decodeResponse(body []byte, offered map[string]bool) (providers.Response, error) {
	var wire wireResponse
	if strictjson.DecodeObject(body, &wire) != nil || len(wire.Choices) != 1 {
		return providers.Response{}, ErrInvalidResponse
	}
	choice := wire.Choices[0]
	message := choice.Message
	if choice.Index != 0 || choice.Logprobs != nil || message.ToolCallID != "" ||
		(message.Role != "" && message.Role != "assistant") || len(message.ToolCalls) > 1 {
		return providers.Response{}, ErrInvalidResponse
	}
	content, refusal := "", ""
	if message.Content != nil {
		content = *message.Content
	}
	if message.Refusal != nil {
		refusal = *message.Refusal
	}

	var response providers.Response
	switch choice.FinishReason {
	case "stop":
		switch {
		case len(message.ToolCalls) != 0:
			return providers.Response{}, ErrInvalidResponse
		case strings.TrimSpace(refusal) != "" && content == "":
			response = providers.Response{Kind: providers.KindRefusal, Text: refusal}
		case refusal == "" && strings.TrimSpace(content) != "":
			if c.structuredFinal != nil {
				var err error
				response, err = decodeFinal(c.structuredFinal, content)
				if err != nil {
					return providers.Response{}, err
				}
			} else {
				response = providers.Response{Kind: providers.KindFinal, Text: content}
			}
		default:
			return providers.Response{}, ErrInvalidResponse
		}
	case "tool_calls":
		if len(message.ToolCalls) != 1 || refusal != "" || content != "" {
			return providers.Response{}, ErrInvalidResponse
		}
		call := message.ToolCalls[0]
		if call.Type != "function" {
			return providers.Response{}, ErrInvalidResponse
		}
		response = providers.Response{Kind: providers.KindToolCall, ToolCall: &providers.ToolCall{
			ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments),
		}}
		// Unadvertised names remain proposals for the later runtime to authorize.
		if offered[call.Function.Name] && c.schemas.ValidateArguments(*response.ToolCall) != nil {
			return providers.Response{}, ErrInvalidResponse
		}
	default:
		return providers.Response{}, ErrInvalidResponse
	}
	if providers.ValidateResponse(response) != nil {
		return providers.Response{}, ErrInvalidResponse
	}
	return response, nil
}

func decodeFinal(schema *jsonschema.Resolved, content string) (providers.Response, error) {
	raw := []byte(content)
	if providers.ValidateObject(schema, raw) != nil {
		return providers.Response{}, ErrInvalidResponse
	}
	var final struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	}
	if strictjson.DecodeObject(raw, &final) != nil || strings.TrimSpace(final.Text) == "" {
		return providers.Response{}, ErrInvalidResponse
	}
	return providers.Response{Kind: final.Kind, Text: final.Text}, nil
}
