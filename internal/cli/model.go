package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/providers/openaicompatible"
	"example.org/auguard/internal/providers/replay"
)

func runModel(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("model", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	provider := fs.String("provider", "replay", "replay or http")
	fixture := fs.String("fixture", "testdata/model-responses/lab14.jsonl", "replay fixture path")
	caseID := fs.String("case", "plain", "replay case ID")
	endpoint := fs.String("endpoint", "", "fixed HTTPS provider endpoint")
	allowedHost := fs.String("allowed-host", "", "approved lower-case HTTPS hostname")
	modelName := fs.String("model", "", "HTTP provider model")
	keyFile := fs.String("key-file", "", "0600 API key file")
	prompt := fs.String("prompt", "", "HTTP user message")
	supportsStructured := fs.Bool("supports-structured", false, "profile supports response_format")
	structured := fs.Bool("structured", false, "request structured final responses")
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		fmt.Fprintln(errOut, "argument_error: invalid model flags")
		return 2
	}

	var model providers.Model
	var request providers.Request
	switch *provider {
	case "replay":
		modelReplay, err := loadReplay(*fixture, *caseID)
		if err != nil {
			fmt.Fprintln(errOut, "replay_error:", err)
			return 3
		}
		model = modelReplay
	case "http":
		if strings.TrimSpace(*prompt) == "" {
			fmt.Fprintln(errOut, "argument_error: missing HTTP prompt")
			return 2
		}
		modelHTTP, err := openaicompatible.New(openaicompatible.Config{
			Endpoint: *endpoint, AllowedHosts: []string{*allowedHost}, Model: *modelName, KeyFile: *keyFile,
			Structured: *structured, SupportsStructured: *supportsStructured,
		})
		if err != nil {
			fmt.Fprintln(errOut, "provider_config_error:", err)
			return 2
		}
		model = modelHTTP
		request.Messages = []providers.Message{{Role: "user", Content: *prompt}}
	default:
		fmt.Fprintln(errOut, "argument_error: unknown model provider")
		return 2
	}

	response, err := model.Complete(ctx, request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return reportError(err, errOut)
		}
		fmt.Fprintln(errOut, "provider_error:", err)
		return 4
	}
	if json.NewEncoder(out).Encode(response) != nil {
		fmt.Fprintln(errOut, "infrastructure_error: write_model_response")
		return 4
	}
	return 0
}

func loadReplay(path, caseID string) (*replay.ReplayModel, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, replay.ErrFixture
	}
	defer file.Close()
	fixtures, err := replay.Load(file)
	if err != nil {
		return nil, err
	}
	return fixtures.New(caseID)
}
