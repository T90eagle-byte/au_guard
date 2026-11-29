package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

type migration struct {
	version int
	sql     string
}

func migrations() ([]migration, error) {
	files, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	result := make([]migration, 0, len(files))
	for _, file := range files {
		prefix, _, ok := strings.Cut(file.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil || version != len(result)+1 {
			return nil, fmt.Errorf("invalid migration sequence: %s", file.Name())
		}
		data, err := migrationFiles.ReadFile("migrations/" + file.Name())
		if err != nil {
			return nil, err
		}
		result = append(result, migration{version, string(data)})
	}
	return result, nil
}

func appliedVersion(ctx context.Context, tx *sql.Tx, known int) (int, error) {
	rows, err := tx.QueryContext(ctx, "SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	applied := 0
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return 0, err
		}
		if version != applied+1 || version > known {
			return 0, fmt.Errorf("unexpected migration version %d", version)
		}
		applied = version
	}
	return applied, rows.Err()
}

func (s *Store) migrate(ctx context.Context) error {
	files, err := migrations()
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)"); err != nil {
		return err
	}
	applied, err := appliedVersion(ctx, tx, len(files))
	if err != nil {
		return err
	}
	for _, m := range files[applied:] {
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version,applied_at) VALUES(?,?)",
			m.version, stamp(s.now())); err != nil {
			return err
		}
	}
	return tx.Commit()
}
