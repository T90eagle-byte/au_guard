package authn

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
)

type Role string

const (
	Reader        Role = "reader"
	Operator      Role = "operator"
	Administrator Role = "administrator"
)

type Principal struct {
	ActorID string
	Role    Role
}

type TokenRecord struct {
	ActorID string
	Role    Role
	SHA256  [sha256.Size]byte
}

type principalKey struct{}

func validRole(role Role) bool {
	return role == Reader || role == Operator || role == Administrator
}

func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok && p.ActorID != "" && validRole(p.Role)
}

func validToken(token string) bool {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil && len(decoded) == 32
}

func Middleware(records []TokenRecord, next http.Handler) http.Handler {
	records = append([]TokenRecord(nil), records...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var principal Principal
		matches := 0
		if values := r.Header.Values("Authorization"); len(values) == 1 {
			scheme, token, found := strings.Cut(values[0], " ")
			if found && strings.EqualFold(scheme, "Bearer") && validToken(token) {
				digest := sha256.Sum256([]byte(token))
				for _, record := range records {
					if subtle.ConstantTimeCompare(digest[:], record.SHA256[:]) == 1 {
						matches++
						principal = Principal{ActorID: record.ActorID, Role: record.Role}
					}
				}
			}
		}
		if matches != 1 || principal.ActorID == "" || !validRole(principal.Role) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("{\"error\":\"unauthenticated\"}\n"))
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
	})
}
