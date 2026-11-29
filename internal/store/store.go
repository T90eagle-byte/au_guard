package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mattn/go-sqlite3"
)

type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Фиксированная точность сохраняет порядок отметок при сравнении строк SQLite.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func databasePath(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty database path")
	}
	return filepath.Abs(path)
}

func prepareFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("database directory must be private")
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return errors.New("database must be a regular file with mode 0600")
	}
	return nil
}

func connect(ctx context.Context, path, mode, lock string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	u.RawQuery = url.Values{
		"mode": {mode}, "_foreign_keys": {"on"}, "_busy_timeout": {"5000"}, "_txlock": {lock},
	}.Encode()
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping SQLite: %w", err)
	}
	return db, nil
}

func Open(ctx context.Context, path string) (*Store, error) {
	absolute, err := databasePath(path)
	if err != nil {
		return nil, err
	}
	if err := prepareFile(absolute); err != nil {
		return nil, fmt.Errorf("prepare SQLite: %w", err)
	}
	db, err := connect(ctx, absolute, "rw", "immediate")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, now: time.Now}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate SQLite: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error                          { return s.db.Close() }
func (s *Store) PingContext(ctx context.Context) error { return s.db.PingContext(ctx) }

func sqliteConstraint(err error, code sqlite3.ErrNoExtended) bool {
	var driverErr sqlite3.Error
	return errors.As(err, &driverErr) && driverErr.ExtendedCode == code
}
