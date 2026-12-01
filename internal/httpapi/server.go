package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/events"
	"example.org/auguard/internal/observe"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/store"
	"example.org/auguard/internal/strictjson"
)

const maxBody = 1 << 20

type Ingestor interface {
	Ingest(context.Context, events.Event) (events.Decision, error)
}
type Readiness interface{ Ping(context.Context) error }

type Server struct {
	Store     *store.Store
	Tokens    []authn.TokenRecord
	Artifacts ArtifactReader
	Hasher    ArtifactHasher
	approvals approvalRepository
	Ingestor  Ingestor
	Readiness Readiness
	Logger    *slog.Logger
	// Нулевое значение отключает ограничение; CLI задаёт явные значения.
	RateLimit  int
	RateWindow time.Duration
}

var (
	errTooLarge = errors.New("превышен размер тела")
	errBadJSON  = strictjson.ErrInvalid
	errOneValue = strictjson.ErrTrailing
)

func decodeEvent(raw []byte, max int) (events.Event, error) {
	var ev events.Event
	if len(raw) > max {
		return ev, errTooLarge
	}
	if err := strictjson.DecodeObject(raw, &ev); err != nil {
		return events.Event{}, err
	}
	if err := ev.Validate(); err != nil {
		return events.Event{}, err
	}
	return ev, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func problem(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	register := func(path, method string, h http.HandlerFunc) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method {
				w.Header().Set("Allow", method)
				problem(w, 405, "method_not_allowed")
				return
			}
			h(w, r)
		})
	}
	register("/healthz", "GET", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	register("/readyz", "GET", s.ready)
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}
	protect := func(path string, tool policy.Tool, endpoint protectedEndpoint) {
		register(path, "POST", protected(s.Tokens, logger, tool, endpoint).ServeHTTP)
	}
	protect("/v1/events", policy.IngestEvent, func(w http.ResponseWriter, r *http.Request, p authn.Principal, _ *auditEntry) {
		if !policy.CanInvoke(p, policy.IngestEvent) {
			problem(w, 403, "forbidden")
			return
		}
		s.ingest(w, r, logger)
	})
	protect("/v1/tools/read_artifact", policy.ReadArtifact, s.artifactEndpoint(policy.ReadArtifact))
	protect("/v1/tools/hash_artifact", policy.HashArtifact, s.artifactEndpoint(policy.HashArtifact))
	var approvals approvalRepository
	if s.Store != nil {
		approvals = s.Store
	} else {
		approvals = s.approvals
	}
	if approvals != nil {
		protect("/v1/approvals", policy.MarkReviewed, createEndpoint(approvals))
		protect("/v1/approvals/{id}/confirm", policy.MarkReviewed, approvalAction(policy.CanConfirm, approvals.ConfirmApproval))
		protect("/v1/approvals/{id}/cancel", policy.MarkReviewed, approvalAction(policy.CanCancel, approvals.CancelApproval))
		protect("/v1/tools/mark_reviewed", policy.MarkReviewed, markEndpoint(approvals))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { problem(w, 404, "not_found") })
	var handler http.Handler = mux
	if s.RateLimit > 0 && s.RateWindow > 0 {
		handler = (&limiter{limit: s.RateLimit, window: s.RateWindow}).wrap(handler)
	}
	return withRequestID(handler, logger)
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
	defer cancel()
	if s.Readiness == nil {
		writeJSON(w, 503, map[string]string{"status": "not_ready"})
		return
	}
	result := make(chan error, 1)
	go func() { result <- s.Readiness.Ping(ctx) }()
	select {
	case err := <-result:
		if err == nil && ctx.Err() == nil {
			writeJSON(w, 200, map[string]string{"status": "ready"})
			return
		}
	case <-ctx.Done():
	}
	writeJSON(w, 503, map[string]string{"status": "not_ready"})
}

func (s *Server) ingest(w http.ResponseWriter, r *http.Request, logger *slog.Logger) {
	raw, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	ev, err := decodeEvent(raw, maxBody)
	if err != nil {
		switch {
		case errors.Is(err, errTooLarge):
			problem(w, 413, "body_too_large")
		case errors.Is(err, events.ErrInvalidEvent):
			problem(w, 422, "invalid_event")
		case errors.Is(err, errOneValue):
			problem(w, 400, "one_value_required")
		default:
			problem(w, 400, "bad_json")
		}
		return
	}
	if s.Ingestor == nil {
		problem(w, 500, "processing_failed")
		return
	}
	ctx, runLog := observe.StartRun(r.Context(), logger, requestID(r))
	w.Header().Set("X-Run-ID", observe.RunID(ctx))
	decision, err := s.Ingestor.Ingest(ctx, ev)
	if err != nil || ctx.Err() != nil {
		runLog.Warn("pipeline_failure", "category", pipelineCategory(ctx, err, "internal"))
		problem(w, 500, "processing_failed")
		return
	}
	if s.Store != nil {
		p, ok := authn.FromContext(r.Context())
		if !ok {
			problem(w, 401, "unauthenticated")
			return
		}
		if err := s.Store.RecordEvent(ctx, requestID(r), p.ActorID, ev, decision); err != nil {
			if errors.Is(err, store.ErrDuplicateEvent) {
				runLog.Warn("pipeline_failure", "category", "denied")
				problem(w, 409, "duplicate_event")
			} else {
				runLog.Warn("pipeline_failure", "category", pipelineCategory(ctx, err, "db_unavailable"))
				problem(w, 500, "storage_error")
			}
			return
		}
	}
	runLog.Info("pipeline_finish")
	writeJSON(w, 200, decision)
}

func pipelineCategory(ctx context.Context, err error, fallback string) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return fallback
}

func readJSONBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(media, "application/json") {
		problem(w, 415, "unsupported_media_type")
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			problem(w, 413, "body_too_large")
		} else {
			problem(w, 400, "bad_json")
		}
		return nil, false
	}
	return raw, true
}

type requestIDKey struct{}
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
		w.ResponseWriter.WriteHeader(status)
	}
}
func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(200)
	}
	return w.ResponseWriter.Write(p)
}

func withRequestID(next http.Handler, logger *slog.Logger) http.Handler {
	return withRequestIDSource(next, logger, rand.Read)
}

func withRequestIDSource(next http.Handler, logger *slog.Logger, random func([]byte) (int, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var idBytes [16]byte
		if n, err := random(idBytes[:]); err != nil || n != len(idBytes) {
			problem(w, 503, "request_id_unavailable")
			logger.Error("Не удалось создать идентификатор запроса", "request_id", "", "route", "unknown", "status", 503, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		id := hex.EncodeToString(idBytes[:])
		w.Header().Set("X-Request-ID", id)
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		r = r.WithContext(context.WithValue(ctx, requestIDKey{}, id))
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = 200
		}
		route := "unknown"
		switch r.Pattern {
		case "/healthz", "/readyz", "/v1/events", "/v1/tools/read_artifact", "/v1/tools/hash_artifact", "/v1/tools/mark_reviewed", "/v1/approvals", "/v1/approvals/{id}/confirm", "/v1/approvals/{id}/cancel":
			route = r.Pattern
		}
		requestLog := logger.With("request_id", id, "route", route, "status", sw.status, "duration_ms", time.Since(start).Milliseconds())
		if category := requestCategory(route, sw.status); category != "" {
			requestLog = requestLog.With("category", category)
		}
		requestLog.Info("HTTP-запрос")
	})
}

func requestCategory(route string, status int) string {
	switch {
	case status == 400 || status == 413 || status == 415 || status == 422:
		return "bad_json"
	case status >= 400 && status < 500:
		return "denied"
	case route == "/readyz" && status == 503:
		return "db_unavailable"
	case status >= 500:
		return "internal"
	default:
		return ""
	}
}

// Ограничение общее для процесса и не хранит адреса клиентов.
type limiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	start  time.Time
	count  int
}

func (l *limiter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		now := time.Now()
		if l.start.IsZero() || now.Sub(l.start) >= l.window {
			l.start = now
			l.count = 0
		}
		allowed := l.count < l.limit
		if allowed {
			l.count++
		}
		l.mu.Unlock()
		if !allowed {
			problem(w, 429, "rate_limited")
			return
		}
		next.ServeHTTP(w, r)
	})
}
