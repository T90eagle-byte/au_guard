package httpapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/policy"
	"example.org/auguard/internal/store"
	"example.org/auguard/internal/strictjson"
	"example.org/auguard/internal/tools"
)

type ArtifactReader interface {
	Read(context.Context, string) ([]byte, error)
}

type ArtifactHasher interface {
	Run(context.Context, string) (tools.HashResult, error)
}

type auditEntry struct {
	principal  authn.Principal
	approvalID string
}

type auditKey struct{}

type protectedEndpoint func(http.ResponseWriter, *http.Request, authn.Principal, *auditEntry)

func protected(tokens []authn.TokenRecord, logger *slog.Logger, tool policy.Tool, endpoint protectedEndpoint) http.Handler {
	secured := authn.Middleware(tokens, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := authn.FromContext(r.Context())
		if !ok {
			problem(w, 401, "unauthenticated")
			return
		}
		entry := r.Context().Value(auditKey{}).(*auditEntry)
		entry.principal = p
		endpoint(w, r, p, entry)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entry := &auditEntry{}
		sw := &statusWriter{ResponseWriter: w}
		secured.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), auditKey{}, entry)))
		id, _ := r.Context().Value(requestIDKey{}).(string)
		logger.Info("Аудит операции",
			"request_id", id, "actor_id", entry.principal.ActorID, "role", entry.principal.Role,
			"tool", tool, "operation", r.Pattern, "outcome", sw.status, "approval_id", entry.approvalID)
	})
}

func decodeInput(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, ok := readJSONBody(w, r)
	if !ok {
		return false
	}
	if err := strictjson.DecodeObject(raw, dst); err != nil {
		code := "bad_json"
		if errors.Is(err, errOneValue) {
			code = "one_value_required"
		}
		problem(w, 400, code)
		return false
	}
	return true
}

func (s *Server) artifactEndpoint(tool policy.Tool) protectedEndpoint {
	return func(w http.ResponseWriter, r *http.Request, p authn.Principal, _ *auditEntry) {
		if !policy.CanInvoke(p, tool) {
			problem(w, 403, "forbidden")
			return
		}
		var input struct {
			Path string `json:"path"`
		}
		if !decodeInput(w, r, &input) {
			return
		}

		var result any
		var err error
		switch tool {
		case policy.ReadArtifact:
			if s.Artifacts == nil {
				problem(w, 503, "tool_unavailable")
				return
			}
			var data []byte
			data, err = s.Artifacts.Read(r.Context(), input.Path)
			result = struct {
				Bytes []byte `json:"bytes"`
			}{Bytes: data}
		case policy.HashArtifact:
			if s.Hasher == nil {
				problem(w, 503, "tool_unavailable")
				return
			}
			result, err = s.Hasher.Run(r.Context(), input.Path)
		}
		switch {
		case err == nil:
			writeJSON(w, 200, result)
		case errors.Is(err, tools.ErrInvalidArtifactName), errors.Is(err, tools.ErrNotRegular):
			problem(w, 422, "invalid_artifact")
		case errors.Is(err, tools.ErrArtifactTooLarge):
			problem(w, 413, "artifact_too_large")
		case errors.Is(err, tools.ErrArtifactUnavailable):
			problem(w, 404, "artifact_unavailable")
		default:
			problem(w, 500, "tool_failed")
		}
	}
}

func approvalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errApprovalNotFound):
		problem(w, 404, errApprovalNotFound.Error())
	case errors.Is(err, errApprovalConflict):
		problem(w, 409, errApprovalConflict.Error())
	case errors.Is(err, store.ErrIdempotencyConflict):
		problem(w, 409, store.ErrIdempotencyConflict.Error())
	case errors.Is(err, store.ErrTargetNotFound):
		problem(w, 409, store.ErrTargetNotFound.Error())
	case errors.Is(err, errApprovalExpired):
		problem(w, 410, errApprovalExpired.Error())
	case errors.Is(err, errApprovalForbidden):
		problem(w, 403, errApprovalForbidden.Error())
	case errors.Is(err, errApprovalID):
		problem(w, 503, errApprovalID.Error())
	default:
		problem(w, 500, "processing_failed")
	}
}

func createEndpoint(s approvalRepository) protectedEndpoint {
	return func(w http.ResponseWriter, r *http.Request, p authn.Principal, audit *auditEntry) {
		if !policy.CanRequestApproval(p, policy.MarkReviewed) {
			problem(w, 403, "forbidden")
			return
		}
		var input struct {
			Tool      policy.Tool     `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if !decodeInput(w, r, &input) {
			return
		}
		if input.Tool != policy.MarkReviewed {
			problem(w, 422, "invalid_tool")
			return
		}
		args, ok := readReviewArgs(w, input.Arguments)
		if !ok {
			return
		}
		entry, err := s.CreateApproval(r.Context(), requestID(r), p.ActorID, input.Tool, args, approvalTTL)
		if err != nil {
			approvalError(w, err)
			return
		}
		audit.approvalID = entry.ID
		writeJSON(w, 201, entry)
	}
}

func readReviewArgs(w http.ResponseWriter, raw []byte) (tools.MarkReviewedArgs, bool) {
	args, err := tools.DecodeMarkReviewedArgs(raw)
	if err == nil {
		return args, true
	}
	if errors.Is(err, tools.ErrInvalidReviewArgs) {
		problem(w, 422, "invalid_arguments")
	} else {
		problem(w, 400, "bad_json")
	}
	return tools.MarkReviewedArgs{}, false
}

func validApprovalID(id string) bool {
	if len(id) != 32 {
		return false
	}
	decoded, err := hex.DecodeString(id)
	return err == nil && hex.EncodeToString(decoded) == id
}

func approvalAction(
	allowed func(authn.Principal) bool,
	action func(context.Context, string, string, string) (approval, error),
) protectedEndpoint {
	return func(w http.ResponseWriter, r *http.Request, p authn.Principal, audit *auditEntry) {
		id := r.PathValue("id")
		if validApprovalID(id) {
			audit.approvalID = id
		}
		if !allowed(p) {
			problem(w, 403, "forbidden")
			return
		}
		if audit.approvalID == "" {
			problem(w, 404, "approval_not_found")
			return
		}
		if !decodeInput(w, r, &struct{}{}) {
			return
		}
		entry, err := action(r.Context(), requestID(r), id, p.ActorID)
		if err != nil {
			approvalError(w, err)
			return
		}
		writeJSON(w, 200, entry)
	}
}

func markEndpoint(s approvalRepository) protectedEndpoint {
	return func(w http.ResponseWriter, r *http.Request, p authn.Principal, audit *auditEntry) {
		if !policy.CanRequestApproval(p, policy.MarkReviewed) {
			problem(w, 403, "forbidden")
			return
		}
		var input struct {
			ID        string          `json:"approval_id"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if !decodeInput(w, r, &input) {
			return
		}
		if !validApprovalID(input.ID) {
			problem(w, 403, "forbidden")
			return
		}
		audit.approvalID = input.ID
		args, ok := readReviewArgs(w, input.Arguments)
		if !ok {
			return
		}
		key, ok := idempotencyKey(r)
		if !ok {
			problem(w, 400, "invalid_idempotency_key")
			return
		}
		entry, err := s.ConsumeApproval(r.Context(), requestID(r), p.ActorID, input.ID, key, args)
		if err != nil {
			approvalError(w, err)
			return
		}
		if entry.Replayed {
			w.Header().Set("Idempotency-Replayed", "true")
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(200)
		_, _ = w.Write(entry.JSON)
	}
}

func idempotencyKey(r *http.Request) (string, bool) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		return "", false
	}
	for _, c := range values[0] {
		if c < 0x21 || c > 0x7e || c == ',' {
			return "", false
		}
	}
	return values[0], true
}

func requestID(r *http.Request) string {
	id, _ := r.Context().Value(requestIDKey{}).(string)
	return id
}
