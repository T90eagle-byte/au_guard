package observe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
)

func NewJSONLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{}))
}

type runIDKey struct{}

func RunID(ctx context.Context) string {
	id, _ := ctx.Value(runIDKey{}).(string)
	return id
}

// StartRun создаёт идентификатор после авторизации и валидации события.
func StartRun(ctx context.Context, logger *slog.Logger, requestID string) (context.Context, *slog.Logger) {
	var random [16]byte
	rand.Read(random[:])
	id := hex.EncodeToString(random[:])
	logger = logger.With("request_id", requestID, "run_id", id)
	logger.Info("pipeline_start")
	return context.WithValue(ctx, runIDKey{}, id), logger
}
