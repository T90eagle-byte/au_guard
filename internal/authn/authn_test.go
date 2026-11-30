package authn

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBearerMiddleware(t *testing.T) {
	token := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	other := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	calls := 0
	h := Middleware([]TokenRecord{{"reader-1", Reader, sha256.Sum256([]byte(token))}},
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if p, ok := FromContext(r.Context()); !ok || p != (Principal{"reader-1", Reader}) {
				t.Fatal("некорректный principal")
			}
			w.WriteHeader(204)
		}))
	for _, tc := range []struct {
		name   string
		values []string
		status int
	}{
		{"absent", nil, 401},
		{"incorrect_scheme", []string{"Basic " + token}, 401},
		{"incorrect_value", []string{"Bearer short"}, 401},
		{"unknown", []string{"Bearer " + other}, 401},
		{"repeated", []string{"Bearer " + token, "Bearer " + token}, 401},
		{"combined", []string{"Bearer " + token + ", Bearer " + token}, 401},
		{"valid", []string{"bearer " + token}, 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := calls
			r := httptest.NewRequest("POST", "/", strings.NewReader(`{"role":"administrator"}`))
			for _, value := range tc.values {
				r.Header.Add("Authorization", value)
			}
			r.Header.Set("X-Role", "administrator")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("HTTP %d, want %d", w.Code, tc.status)
			}
			if tc.status == 401 && (calls != previous || strings.TrimSpace(w.Body.String()) != "{\"error\":\"unauthenticated\"}") {
				t.Fatal("неожиданный ответ или вызов обработчика")
			}
			if tc.status == 204 && calls != previous+1 {
				t.Fatal("валидный запрос не дошёл до обработчика")
			}
			t.Logf("HTTP %d; downstream calls=%d", w.Code, calls-previous)
		})
	}
}

func TestTokenInit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "credentials")
	path, entries, err := InitTokens(dir)
	if err != nil {
		t.Fatal(err)
	}
	mode := func(path string, want os.FileMode) {
		t.Helper()
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm() != want {
			t.Fatalf("некорректный режим файла: %s, ошибка %v", filepath.Base(path), err)
		}
	}
	mode(dir, 0700)
	mode(path, 0600)
	cfg, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		mode(entry.Path, 0600)
		data, err := os.ReadFile(entry.Path)
		if err != nil || bytes.Contains(cfg, bytes.TrimSpace(data)) {
			t.Fatal("токен недоступен или попал в конфигурацию")
		}
	}
	first, err := LoadTokens(path, "")
	if err != nil || len(first) != 3 {
		t.Fatalf("конфигурация не загрузилась: %v", err)
	}
	if _, _, err := InitTokens(dir); err == nil {
		t.Fatal("повторная инициализация прошла")
	}
	second, err := LoadTokens(path, "")
	if err != nil || len(second) != len(first) {
		t.Fatal("повторная инициализация нарушила конфигурацию")
	}
	for i, token := range first {
		if second[i] != token {
			t.Fatal("повторная инициализация изменила секрет")
		}
	}
	if _, err := LoadTokens(path, dir); err == nil {
		t.Fatal("конфигурация доступна из корня артефактов")
	}
}

func TestTokenConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, path string, entries []TokenFile) string
	}{
		{"relative_config", func(t *testing.T, path string, entries []TokenFile) string { return filepath.Base(path) }},
		{"config_mode", func(t *testing.T, path string, entries []TokenFile) string {
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"token_mode", func(t *testing.T, path string, entries []TokenFile) string {
			if err := os.Chmod(entries[0].Path, 0644); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"duplicate_actor", func(t *testing.T, path string, entries []TokenFile) string {
			entries[1].ActorID = entries[0].ActorID
			return writeConfig(t, path, entries)
		}},
		{"duplicate_token", func(t *testing.T, path string, entries []TokenFile) string {
			entries[1].Path = entries[0].Path
			return writeConfig(t, path, entries)
		}},
		{"unknown_role", func(t *testing.T, path string, entries []TokenFile) string {
			entries[0].Role = "owner"
			return writeConfig(t, path, entries)
		}},
		{"relative_token", func(t *testing.T, path string, entries []TokenFile) string {
			entries[0].Path = "reader.token"
			return writeConfig(t, path, entries)
		}},
		{"unknown_field", func(t *testing.T, path string, entries []TokenFile) string {
			data, err := json.Marshal(struct {
				tokenConfig
				Unexpected string
			}{tokenConfig{Tokens: entries}, "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"inside_checkout", func(t *testing.T, path string, entries []TokenFile) string {
			if err := os.Mkdir(filepath.Join(filepath.Dir(path), ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"token_symlink_into_checkout", func(t *testing.T, path string, entries []TokenFile) string {
			checkout := t.TempDir()
			if err := os.Mkdir(filepath.Join(checkout, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(checkout, "fixture")
			token := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
			if err := os.WriteFile(dest, []byte(token), 0600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(filepath.Dir(path), "link")
			if err := os.Symlink(dest, link); err != nil {
				t.Fatal(err)
			}
			entries[0].Path = link
			return writeConfig(t, path, entries)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, entries, err := InitTokens(filepath.Join(t.TempDir(), "credentials"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := LoadTokens(tc.change(t, path, entries), ""); err == nil {
				t.Fatal("небезопасная конфигурация принята")
			}
		})
	}
}

func writeConfig(t *testing.T, path string, entries []TokenFile) string {
	t.Helper()
	data, err := json.Marshal(tokenConfig{Tokens: entries})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
