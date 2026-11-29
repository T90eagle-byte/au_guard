package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrationDryRun(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "var", "state.db")
	plan, err := PlanMigrations(ctx, path)
	if err != nil || !plan.CatalogPending || len(plan.Steps) != 2 ||
		plan.Steps[0] != (MigrationStep{Version: 1, DDL: 3}) ||
		plan.Steps[1] != (MigrationStep{Version: 2, DDL: 5}) {
		t.Fatalf("empty plan: %+v, %v", plan, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry-run created a directory")
	}
	t.Log("absent database: pending versions 001, 002; DDL=9; no file or directory created")

	if err := prepareFile(path); err != nil {
		t.Fatal(err)
	}
	db, err := connect(ctx, path, "rw", "immediate")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	files, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(files[0].sql); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO schema_migrations VALUES(?,?)", 1, "test"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	verify := func(want []MigrationStep) {
		t.Helper()
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := PlanMigrations(ctx, path)
		if err != nil || plan.CatalogPending || len(plan.Steps) != len(want) {
			t.Fatalf("existing plan: %+v, %v", plan, err)
		}
		for i, step := range plan.Steps {
			if step != want[i] {
				t.Fatalf("step %d: %+v", i, step)
			}
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("dry-run modified SQLite file")
		}
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil || len(entries) != 1 || entries[0].Name() != "state.db" {
			t.Fatal("dry-run left files beside database")
		}
	}
	verify([]MigrationStep{{Version: 1, Applied: true}, {Version: 2, DDL: 5}})
	t.Log("version 001: pending 002; DDL=5; database unchanged byte for byte")
	s := openTest(t, path)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	verify([]MigrationStep{{Version: 1, Applied: true}, {Version: 2, Applied: true}})
	t.Log("versions 001, 002 applied: DDL=0; database unchanged byte for byte")
}
