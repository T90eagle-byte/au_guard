package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"example.org/auguard/internal/store"
)

func runMigrate(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("db", "var/state.db", "файл состояния SQLite")
	dryRun := fs.Bool("dry-run", false, "показать план без изменения файла")
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(out)
		fs.Usage()
		return 0
	}
	if err != nil || !*dryRun || *path == "" || fs.NArg() != 0 {
		fmt.Fprintln(errOut, "Укажите migrate --dry-run --db ПУТЬ")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	plan, err := store.PlanMigrations(ctx, *path)
	if err != nil {
		fmt.Fprintln(errOut, "Не удалось прочитать план миграций SQLite")
		return 4
	}
	ddl, pending := 0, 0
	if plan.CatalogPending {
		fmt.Fprintln(out, "schema_migrations: создать")
		ddl++
	}
	for _, step := range plan.Steps {
		if step.Applied {
			fmt.Fprintf(out, "Версия %03d: применена\n", step.Version)
			continue
		}
		fmt.Fprintf(out, "Версия %03d: ожидает применения, DDL: %d\n", step.Version, step.DDL)
		ddl += step.DDL
		pending++
	}
	fmt.Fprintf(out, "Ожидают миграций: %d. Изменений схемы: %d. Запись отключена.\n", pending, ddl)
	return 0
}
