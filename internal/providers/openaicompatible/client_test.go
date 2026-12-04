package openaicompatible

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"example.org/auguard/internal/providers"
)

const sampleText = `{"id":"chat-test","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"Найдены два события.","refusal":null}}]}`

var sampleTool = providers.ToolSpec{
	Name: "read_artifact", Description: "Read one bounded artifact",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`),
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func loopbackTransport(t *testing.T, server *httptest.Server) http.RoundTripper {
	t.Helper()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return fakeTransport(func(req *http.Request) (*http.Response, error) {
		local := req.Clone(req.Context())
		local.URL.Scheme = target.Scheme
		local.URL.Host = target.Host
		return transport.RoundTrip(local)
	})
}

func testProfile(t *testing.T) Config {
	t.Helper()
	t.Setenv("AU_GUARD_API_KEY", "fixture-key")
	return Config{Endpoint: "https://provider.test/v1/chat/completions",
		AllowedHosts: []string{"provider.test"}, Model: "configured-model", Tools: []providers.ToolSpec{sampleTool}}
}

func testRequest() providers.Request {
	return providers.Request{Messages: []providers.Message{{Role: "user", Content: "Прочитай отчёт"}},
		Tools: []providers.ToolSpec{sampleTool}}
}

func startClient(t *testing.T, config Config, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := newClient(config, loopbackTransport(t, server))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestLab14WireTranslation(t *testing.T) {
	config := testProfile(t)
	config.SupportsStructured = true
	config.Structured = true

	var received atomic.Int32
	client := startClient(t, config, func(w http.ResponseWriter, r *http.Request) {
		step := received.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.URL.RawQuery != "" ||
			r.Header.Get("Authorization") != "Bearer fixture-key" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected request metadata")
		}

		// Decode the independent provider shape, rather than the sender's Go structs.
		var body struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
			Tools    []struct {
				Type     string         `json:"type"`
				Function map[string]any `json:"function"`
			} `json:"tools"`
			Format struct {
				Type   string `json:"type"`
				Schema struct {
					Name   string         `json:"name"`
					Strict bool           `json:"strict"`
					Schema map[string]any `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(body.Messages) == 0 || body.Model != config.Model || len(body.Tools) != 1 ||
			body.Messages[0]["role"] != "user" || body.Messages[0]["content"] != "Прочитай отчёт" ||
			body.Format.Type != "json_schema" || body.Format.Schema.Name != "au_guard_response" ||
			!body.Format.Schema.Strict || body.Format.Schema.Schema["additionalProperties"] != false {
			t.Error("invalid model, messages, tools or structured format")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fn := body.Tools[0].Function
		schema, ok := fn["parameters"].(map[string]any)
		if body.Tools[0].Type != "function" || fn["name"] != sampleTool.Name ||
			fn["description"] != sampleTool.Description || !ok ||
			schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Error("tool definition does not contain a schema object")
		}
		if step == 1 {
			io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"call-1","type":"function","function":{"name":"read_artifact","arguments":"{\"path\":\"day1.txt\"}"}}]}}]}`)
			return
		}
		if len(body.Messages) != 3 || body.Messages[1]["role"] != "assistant" ||
			body.Messages[2]["role"] != "tool" || body.Messages[2]["tool_call_id"] != "call-1" ||
			body.Messages[2]["content"] != "fixture result" {
			t.Error("tool result did not preserve the call ID")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls, ok := body.Messages[1]["tool_calls"].([]any)
		if !ok || len(calls) != 1 {
			t.Error("assistant tool call missing")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call, ok := calls[0].(map[string]any)
		function, isFunction := call["function"].(map[string]any)
		if !ok || !isFunction || call["id"] != "call-1" || call["type"] != "function" ||
			function["name"] != sampleTool.Name || function["arguments"] != `{"path":"day1.txt"}` {
			t.Error("assistant tool call changed")
		}
		io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"kind\":\"final\",\"text\":\"Найдены два события.\"}","refusal":null}}]}`)
	})

	request := testRequest()
	result, err := client.Complete(context.Background(), request)
	if err != nil || result.Kind != providers.KindToolCall || result.ToolCall == nil ||
		result.ToolCall.ID != "call-1" || result.ToolCall.Name != sampleTool.Name ||
		string(result.ToolCall.Arguments) != `{"path":"day1.txt"}` {
		t.Fatalf("tool proposal=%+v err=%v", result, err)
	}
	request.Messages = append(request.Messages,
		providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{*result.ToolCall}},
		providers.Message{Role: "tool", ToolCallID: result.ToolCall.ID, Content: "fixture result"})
	result, err = client.Complete(context.Background(), request)
	if err != nil || result.Kind != providers.KindFinal || result.Text != "Найдены два события." || received.Load() != 2 {
		t.Fatalf("final=%+v requests=%d err=%v", result, received.Load(), err)
	}
	request.Messages[2].ToolCallID = "another-call"
	if _, err := client.Complete(context.Background(), request); !errors.Is(err, ErrInvalidRequest) || received.Load() != 2 {
		t.Fatalf("mismatched history reached transport: requests=%d err=%v", received.Load(), err)
	}
	t.Log("HTTPS wire: schema object, strict response_format, proposal ID & raw arguments, matching tool result, structured final; two calls")
}

func TestLab14HTTPFailures(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		want     error
		attempts int32
	}{
		{"outer_unknown", 200, `{"extra":"BODY-MARKER","choices":[]}`, ErrInvalidResponse, 1},
		{"nested_unknown", 200, `{"choices":[{"finish_reason":"stop","message":{"content":"text","extra":"BODY-MARKER"}}]}`, ErrInvalidResponse, 1},
		{"second_json_value", 200, sampleText + `{"private":"BODY-MARKER"}`, ErrInvalidResponse, 1},
		{"oversized_body", 200, sampleText + strings.Repeat(" ", maxBodyBytes), ErrBodyLimit, 1},
		{"empty_choices", 200, `{"choices":[]}`, ErrInvalidResponse, 1},
		{"two_choices", 200, `{"choices":[{},{}]}`, ErrInvalidResponse, 1},
		{"two_calls", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{},{}]}}]}`, ErrInvalidResponse, 1},
		{"wrong_call_type", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"one","type":"custom","function":{"name":"read_artifact","arguments":"{}"}}]}}]}`, ErrInvalidResponse, 1},
		{"mixed_refusal_and_tool", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"refusal":"denied","tool_calls":[{}]}}]}`, ErrInvalidResponse, 1},
		{"invalid_arguments", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"one","type":"function","function":{"name":"read_artifact","arguments":"{"}}]}}]}`, ErrInvalidResponse, 1},
		{"schema_missing_required", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"one","type":"function","function":{"name":"read_artifact","arguments":"{}"}}]}}]}`, ErrInvalidResponse, 1},
		{"schema_extra_argument", 200, `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"id":"one","type":"function","function":{"name":"read_artifact","arguments":"{\"path\":\"a\",\"extra\":true}"}}]}}]}`, ErrInvalidResponse, 1},
		{"unauthorized", 401, "BODY-MARKER fixture-key", nil, 1},
		{"bad_request_no_fallback", 400, "BODY-MARKER fixture-key", nil, 1},
		{"rate_limited", 429, "BODY-MARKER fixture-key", nil, 2},
		{"service_unavailable", 503, "BODY-MARKER fixture-key", nil, 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var attempts atomic.Int32
			config := testProfile(t)
			if test.status == 400 {
				config.SupportsStructured, config.Structured = true, true
			}
			client := startClient(t, config, func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				if test.status == 400 {
					var request map[string]any
					if json.NewDecoder(r.Body).Decode(&request) != nil || request["response_format"] == nil {
						t.Error("400 test expected explicit structured request")
					}
				}
				w.WriteHeader(test.status)
				io.WriteString(w, test.body)
			})
			_, err := client.Complete(context.Background(), testRequest())
			if err == nil || attempts.Load() != test.attempts ||
				strings.Contains(err.Error(), "BODY-MARKER") || strings.Contains(err.Error(), "fixture-key") {
				t.Fatalf("requests=%d, error=%v", attempts.Load(), err)
			}
			if test.want != nil {
				if !errors.Is(err, test.want) {
					t.Fatalf("want %v, got %v", test.want, err)
				}
			} else {
				var status *HTTPStatusError
				if !errors.As(err, &status) || status.Status != test.status {
					t.Fatalf("want HTTP status %d, got %v", test.status, err)
				}
			}
			t.Logf("%s: requests=%d, error=%v", test.name, attempts.Load(), err)
		})
	}
}

func TestLab14HTTPTimeoutAndRetry(t *testing.T) {
	t.Run("hung_handler", func(t *testing.T) {
		var attempts atomic.Int32
		client := startClient(t, testProfile(t), func(_ http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
				t.Error("handler did not observe cancellation")
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		_, err := client.Complete(ctx, testRequest())
		if !errors.Is(err, context.DeadlineExceeded) || attempts.Load() != 1 || client.http.Timeout != 5*time.Second {
			t.Fatalf("requests=%d timeout=%v error=%v", attempts.Load(), client.http.Timeout, err)
		}
		t.Log("hung handler: requests=1; context.DeadlineExceeded; production timeout=5s")
	})
	t.Run("deadline_in_backoff", func(t *testing.T) {
		var attempts int
		transport := fakeTransport(func(_ *http.Request) (*http.Response, error) {
			attempts++
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		client, err := newClient(testProfile(t), transport)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), retryDelay/2)
		defer cancel()
		_, err = client.Complete(ctx, testRequest())
		if !errors.Is(err, context.DeadlineExceeded) || attempts != 1 {
			t.Fatalf("requests=%d err=%v", attempts, err)
		}
		t.Log("deadline in backoff: requests=1; context.DeadlineExceeded")
	})
	t.Run("temporary_transport", func(t *testing.T) {
		var attempts int
		transport := fakeTransport(func(_ *http.Request) (*http.Response, error) {
			attempts++
			if attempts == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sampleText))}, nil
		})
		client, err := newClient(testProfile(t), transport)
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.Complete(context.Background(), testRequest())
		if err != nil || attempts != 2 || result.Kind != providers.KindFinal {
			t.Fatalf("requests=%d result=%+v err=%v", attempts, result, err)
		}
		t.Log("temporary transport failure: one retry, requests=2; final accepted")
	})
	t.Run("permanent_transport", func(t *testing.T) {
		var attempts int
		transport := fakeTransport(func(_ *http.Request) (*http.Response, error) {
			attempts++
			return nil, errors.New("private upstream error")
		})
		client, err := newClient(testProfile(t), transport)
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Complete(context.Background(), testRequest())
		if !errors.Is(err, ErrTransport) || attempts != 1 || strings.Contains(err.Error(), "private") {
			t.Fatalf("requests=%d err=%v", attempts, err)
		}
	})
}

func TestLab14HTTPSPolicy(t *testing.T) {
	config := testProfile(t)
	for _, address := range []string{
		"http://provider.test/v1/chat/completions", "https://other.test/v1/chat/completions",
		"https://user:fixture-key@provider.test/", "https://provider.test/?key=fixture-key",
		"https://provider.test:8443/v1/chat/completions", "https://provider.test/#fixture-key",
	} {
		modified := config
		modified.Endpoint = address
		if _, err := New(modified); !errors.Is(err, ErrConfig) {
			t.Fatalf("endpoint should have been rejected: %v", err)
		}
	}
	modified := config
	modified.Structured = true
	if _, err := New(modified); !errors.Is(err, ErrConfig) {
		t.Fatalf("expected unsupported structured profile error, got %v", err)
	}

	var attempts atomic.Int32
	client := startClient(t, config, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Redirect(w, r, "/should-not-be-requested", http.StatusFound)
	})
	_, err := client.Complete(context.Background(), testRequest())
	var status *HTTPStatusError
	if !errors.As(err, &status) || status.Status != 302 || attempts.Load() != 1 {
		t.Fatalf("redirect: requests=%d err=%v", attempts.Load(), err)
	}

	keyFile := filepath.Join(t.TempDir(), "fixture.token")
	t.Setenv("AU_GUARD_API_KEY", "")
	if err := os.WriteFile(keyFile, []byte("fixture-key\n"), 0644); err != nil {
		t.Fatal(err)
	}
	config.KeyFile = keyFile
	if _, err := New(config); !errors.Is(err, ErrCredentials) {
		t.Fatalf("loose key-file permissions: %v", err)
	}
	if err := os.Chmod(keyFile, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(config); err != nil {
		t.Fatal(err)
	}
	t.Log("HTTP, unapproved host, URL credentials, unsupported structured profile and loose key-file permissions rejected; redirect stayed at one request")
}

func TestLab14ToolSchemas(t *testing.T) {
	registry, err := providers.RegisterToolSchemas([]providers.ToolSpec{sampleTool})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{}`, `{"path":5}`, `{"path":"a","extra":false}`, `[]`, `{"path":"a"}{}`} {
		err := registry.ValidateArguments(providers.ToolCall{ID: "one", Name: sampleTool.Name, Arguments: []byte(args)})
		if !errors.Is(err, providers.ErrInvalidArguments) {
			t.Fatalf("accepted invalid arguments for %s: %v", args, err)
		}
	}
	call := providers.ToolCall{ID: "one", Name: sampleTool.Name, Arguments: []byte(`{"path":"valid.txt"}`)}
	if err := registry.ValidateArguments(call); err != nil {
		t.Fatal(err)
	}
	call.Name = "unregistered"
	if err := registry.ValidateArguments(call); !errors.Is(err, providers.ErrUnknownTool) {
		t.Fatalf("unknown tool: %v", err)
	}
	for _, raw := range []string{
		`{"type":"object","properties":{"path":{"$ref":"https://schema.test/tool"}},"required":["path"],"additionalProperties":false}`,
		`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":true}`,
	} {
		spec := sampleTool
		spec.InputSchema = []byte(raw)
		if _, err := providers.RegisterToolSchemas([]providers.ToolSpec{spec}); !errors.Is(err, providers.ErrInvalidSchema) {
			t.Fatal(fmt.Errorf("invalid schema passed registration: %v", err))
		}
	}
	t.Log("registered schema validated required, type and extra fields; remote references rejected before I/O")
}
