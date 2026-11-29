package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
)

type MigrationStep struct {
	Version int
	Applied bool
	DDL     int
}

type MigrationPlan struct {
	CatalogPending bool
	Steps          []MigrationStep
}

// PlanMigrations читает журнал схемы через read-only соединение.
// Для отсутствующего файла план строится без создания каталога или БД.
func PlanMigrations(ctx context.Context, path string) (MigrationPlan, error) {
	absolute, err := databasePath(path)
	if err != nil {
		return MigrationPlan{}, err
	}
	files, err := migrations()
	if err != nil {
		return MigrationPlan{}, err
	}
	var applied int
	catalogPending := true
	info, err := os.Lstat(absolute)
	if err == nil {
		if !info.Mode().IsRegular() {
			return MigrationPlan{}, errors.New("database must be a regular file")
		}
		db, err := connect(ctx, absolute, "ro", "deferred")
		if err != nil {
			return MigrationPlan{}, err
		}
		defer db.Close()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return MigrationPlan{}, err
		}
		defer tx.Rollback()
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='schema_migrations')").Scan(&exists); err != nil {
			return MigrationPlan{}, err
		}
		catalogPending = exists == 0
		if !catalogPending {
			applied, err = appliedVersion(ctx, tx, len(files))
			if err != nil {
				return MigrationPlan{}, err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return MigrationPlan{}, err
	}

	plan := MigrationPlan{CatalogPending: catalogPending, Steps: make([]MigrationStep, 0, len(files))}
	for _, file := range files {
		step := MigrationStep{Version: file.version, Applied: file.version <= applied}
		if !step.Applied {
			// Миграции содержат простые CREATE без точек с запятой в литералах.
			for _, statement := range strings.Split(file.sql, ";") {
				if strings.TrimSpace(statement) != "" {
					step.DDL++
				}
			}
		}
		plan.Steps = append(plan.Steps, step)
	}
	return plan, nil
}
