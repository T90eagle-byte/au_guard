package agent

import (
	"encoding/json"
	"errors"
	"io"
	"sync"
)

const maxTrace = 256 << 10

var ErrTrace = errors.New("trace_error")

type TraceEvent struct {
	RunID          string `json:"run_id"`
	Step           int    `json:"step"`
	ModelCase      string `json:"model_case"`
	Kind           string `json:"kind"`
	ToolName       string `json:"tool_name,omitempty"`
	ArgsSHA256     string `json:"args_sha256,omitempty"`
	PolicyDecision string `json:"policy_decision,omitempty"`
	EffectID       string `json:"effect_id,omitempty"`
	ResultBytes    int    `json:"result_bytes,omitempty"`
	DurationMS     int64  `json:"duration_ms"`
	ErrorCode      string `json:"error_code,omitempty"`
}

type traceSink struct {
	mu     sync.Mutex
	writer io.Writer
	used   int
}

func (t *traceSink) emit(e TraceEvent) error {
	data, err := json.Marshal(e)
	if err != nil {
		return ErrTrace
	}
	data = append(data, '\n')
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(data) > maxTrace-t.used {
		return ErrTrace
	}
	n, err := t.writer.Write(data)
	t.used += n
	if err != nil || n != len(data) {
		return ErrTrace
	}
	return nil
}
