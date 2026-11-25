package authn

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type TokenFile struct {
	ActorID string `json:"actor_id"`
	Role    Role   `json:"role"`
	Path    string `json:"token_file"`
}

type tokenConfig struct {
	Tokens []TokenFile `json:"tokens"`
}

var errUnsafePath = errors.New("требуется абсолютный путь вне Git checkout и корня артефактов")

func outsideCheckout(path string) error {
	if !filepath.IsAbs(path) {
		return errUnsafePath
	}
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return errUnsafePath
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return err
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

func readPrivateFile(path, artifactRoot string, limit int64) ([]byte, error) {
	if err := outsideCheckout(path); err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if err := outsideCheckout(resolved); err != nil {
		return nil, err
	}
	if artifactRoot != "" {
		if rel, err := filepath.Rel(artifactRoot, resolved); err != nil || filepath.IsLocal(rel) {
			return nil, errUnsafePath
		}
	}
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return nil, errors.New("требуется обычный файл с режимом 0600")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("превышен размер файла")
	}
	return data, nil
}

func LoadTokens(path, artifactRoot string) ([]TokenRecord, error) {
	data, err := readPrivateFile(path, artifactRoot, 1<<16)
	if err != nil {
		return nil, fmt.Errorf("не удалось прочитать конфигурацию токенов: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg tokenConfig
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF || len(cfg.Tokens) == 0 {
		return nil, errors.New("некорректная конфигурация токенов")
	}

	records := make([]TokenRecord, 0, len(cfg.Tokens))
	actors := make(map[string]bool)
	digests := make(map[[sha256.Size]byte]bool)
	for i, entry := range cfg.Tokens {
		if strings.TrimSpace(entry.ActorID) != entry.ActorID || entry.ActorID == "" ||
			len(entry.ActorID) > 128 || actors[entry.ActorID] || !validRole(entry.Role) {
			return nil, fmt.Errorf("некорректный actor или роль в записи %d", i+1)
		}
		data, err := readPrivateFile(entry.Path, artifactRoot, 128)
		if err != nil {
			return nil, fmt.Errorf("не удалось безопасно прочитать файл токена в записи %d", i+1)
		}
		token := strings.TrimSuffix(string(data), "\n")
		if !validToken(token) {
			return nil, fmt.Errorf("некорректный формат токена в записи %d", i+1)
		}
		digest := sha256.Sum256([]byte(token))
		if digests[digest] {
			return nil, fmt.Errorf("повторный токен в записи %d", i+1)
		}
		actors[entry.ActorID] = true
		digests[digest] = true
		records = append(records, TokenRecord{ActorID: entry.ActorID, Role: entry.Role, SHA256: digest})
	}
	return records, nil
}

func InitTokens(dir string) (configPath string, entries []TokenFile, err error) {
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", nil, err
	}
	if err := outsideCheckout(dir); err != nil {
		return "", nil, err
	}
	// Разрешаем существующих предков до создания нового каталога.
	ancestor := dir
	for {
		if _, err := os.Lstat(ancestor); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return "", nil, err
			}
			break
		}
		ancestor = filepath.Dir(ancestor)
	}
	resolved, err := filepath.EvalSymlinks(ancestor)
	if err != nil {
		return "", nil, err
	}
	suffix, err := filepath.Rel(ancestor, dir)
	if err != nil {
		return "", nil, err
	}
	dir = filepath.Join(resolved, suffix)
	if err := outsideCheckout(dir); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", nil, errors.New("каталог токенов должен иметь режим 0700")
	}

	files := []TokenFile{
		{"student-reader", Reader, filepath.Join(dir, "reader.token")},
		{"student-operator", Operator, filepath.Join(dir, "operator.token")},
		{"course-admin", Administrator, filepath.Join(dir, "admin.token")},
	}
	path := filepath.Join(dir, "tokens.json")
	created := make([]string, 0, len(files)+1)
	defer func() {
		if err != nil {
			for _, file := range created {
				_ = os.Remove(file)
			}
		}
	}()
	write := func(name string, data []byte) error {
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		created = append(created, name)
		_, writeErr := f.Write(data)
		if writeErr == nil {
			writeErr = f.Sync()
		}
		return errors.Join(writeErr, f.Close())
	}
	for _, file := range files {
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", nil, err
		}
		token := base64.RawURLEncoding.EncodeToString(raw[:]) + "\n"
		if err := write(file.Path, []byte(token)); err != nil {
			return "", nil, err
		}
	}
	data, err := json.MarshalIndent(tokenConfig{Tokens: files}, "", "  ")
	if err != nil {
		return "", nil, err
	}
	if err := write(path, append(data, '\n')); err != nil {
		return "", nil, err
	}
	return path, files, nil
}
