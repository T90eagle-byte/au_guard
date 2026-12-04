package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"example.org/auguard/internal/cli"
	"example.org/auguard/internal/providers"
)

func TestLab14CLIProviderSelection(t *testing.T) {
	t.Setenv("AU_GUARD_API_KEY", "")
	var out, stderr bytes.Buffer
	code := cli.Run(context.Background(), []string{
		"model", "--fixture", "../../testdata/model-responses/lab14.jsonl",
	}, nil, &out, &stderr)
	var response providers.Response
	if code != 0 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &response) != nil ||
		response.Kind != providers.KindFinal || response.Text != "Найдены два события." {
		t.Fatalf("replay exit=%d, stdout=%q, stderr=%q", code, out.String(), stderr.String())
	}

	out.Reset()
	code = cli.Run(context.Background(), []string{
		"model", "--provider", "http", "--endpoint", "https://provider.test/v1/chat/completions",
		"--allowed-host", "provider.test", "--model", "test-model", "--prompt", "test",
	}, nil, &out, &stderr)
	if code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "invalid provider credentials") {
		t.Fatalf("http exit=%d, stdout=%q, stderr=%q", code, out.String(), stderr.String())
	}
	t.Log("default replay works without a key; explicit HTTPS profile without credentials rejected before I/O")
}

func TestLab14CLIRefusal(t *testing.T) {
	t.Setenv("AU_GUARD_API_KEY", "")
	var out, stderr bytes.Buffer
	code := cli.Run(context.Background(), []string{
		"model", "--fixture", "../../testdata/model-responses/lab14.jsonl", "--case", "refusal",
	}, nil, &out, &stderr)
	var response providers.Response
	if code != 0 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &response) != nil ||
		response.Kind != providers.KindRefusal || response.ToolCall != nil ||
		strings.Contains(out.String(), "tool_call") {
		t.Fatalf("refusal exit=%d, stdout=%q, stderr=%q", code, out.String(), stderr.String())
	}
	t.Logf("CLI: exit=%d, %s", code, strings.TrimSpace(out.String()))
}
