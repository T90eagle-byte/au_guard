package replay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"example.org/auguard/internal/providers"
	"example.org/auguard/internal/strictjson"
)

var (
	ErrUnknownCase = errors.New("unknown replay case")
	ErrExhausted   = errors.New("replay exhausted")
	ErrFixture     = errors.New("invalid replay fixture")
)

type fixture struct {
	Case      string               `json:"case"`
	Responses []providers.Response `json:"responses"`
}

type Fixtures struct {
	cases map[string][]providers.Response
}

func Load(r io.Reader) (*Fixtures, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), providers.MaxValueBytes+2)
	fixtures := &Fixtures{cases: make(map[string][]providers.Response)}
	for scanner.Scan() {
		var line fixture
		raw := scanner.Bytes()
		if len(raw) > providers.MaxValueBytes || strictjson.DecodeObject(raw, &line) != nil ||
			strings.TrimSpace(line.Case) == "" || len(line.Responses) == 0 {
			return nil, ErrFixture
		}
		if _, exists := fixtures.cases[line.Case]; exists {
			return nil, ErrFixture
		}
		for _, response := range line.Responses {
			if err := providers.ValidateResponse(response); err != nil {
				return nil, ErrFixture
			}
		}
		fixtures.cases[line.Case] = line.Responses
	}
	if scanner.Err() != nil || len(fixtures.cases) == 0 {
		return nil, ErrFixture
	}
	return fixtures, nil
}

type ReplayModel struct {
	mu        sync.Mutex
	responses []providers.Response
	next      int
}

func (f *Fixtures) New(caseID string) (*ReplayModel, error) {
	responses, ok := f.cases[caseID]
	if !ok {
		return nil, ErrUnknownCase
	}
	return &ReplayModel{responses: responses}, nil
}

func (m *ReplayModel) Complete(ctx context.Context, _ providers.Request) (providers.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return providers.Response{}, err
	}
	if m.next >= len(m.responses) {
		return providers.Response{}, ErrExhausted
	}
	response := m.responses[m.next]
	m.next++
	if response.ToolCall != nil {
		call := *response.ToolCall
		call.Arguments = bytes.Clone(call.Arguments)
		response.ToolCall = &call
	}
	return response, nil
}

var _ providers.Model = (*ReplayModel)(nil)
