package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"example.org/auguard/internal/agent"
	"example.org/auguard/internal/authn"
	storage "example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

func runAgent(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fixture := fs.String("fixture", "testdata/model-responses/lab15.jsonl", "local replay fixture")
	caseID := fs.String("case", "final", "fixture case")
	tracePath := fs.String("trace", "", "new JSONL trace file")
	root := fs.String("artifact-root", "testdata/lab15-artifacts", "trusted local directory")
	limits := agent.DefaultLimits()
	fs.IntVar(&limits.Steps, "max-steps", limits.Steps, "step limit, 1..6")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *tracePath == "" || limits.Steps < 1 || limits.Steps > 6 {
		fmt.Fprintln(errOut, "argument_error: agent flags")
		return 2
	}
	model, err := loadReplay(*fixture, *caseID)
	if err != nil {
		fmt.Fprintln(errOut, "replay_error:", err)
		return 3
	}
	trace, err := os.OpenFile(*tracePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: trace")
		return 4
	}
	defer trace.Close()
	reader, err := tools.NewArtifactReader(*root, tools.ArtifactMaxBytes)
	if err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: artifact_root")
		return 4
	}
	defer reader.Close()
	registry, err := agent.LocalRegistry(reader)
	if err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: registry")
		return 4
	}
	dir, err := os.MkdirTemp("", "au-guard-agent-")
	if err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: temporary_store")
		return 4
	}
	defer os.RemoveAll(dir)
	store, err := storage.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: store")
		return 4
	}
	defer store.Close()
	runner, err := agent.New(registry, store, trace)
	if err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: agent")
		return 4
	}
	p := authn.Principal{ActorID: "local-replay", Role: authn.Reader}
	result, runErr := runner.Run(ctx, p, agent.Request{
		Task: "Проверь локальный учебный артефакт.", ModelCase: *caseID, Model: model, Limits: limits,
	})
	if err := json.NewEncoder(out).Encode(result); err != nil {
		fmt.Fprintln(errOut, "infrastructure_error: write_agent_result")
		return 4
	}
	if runErr != nil {
		return 4
	}
	return 0
}
