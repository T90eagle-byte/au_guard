package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/events"
	"example.org/auguard/internal/httpapi"
	"example.org/auguard/internal/pipeline"
	"example.org/auguard/internal/store"
	"example.org/auguard/internal/tools"
)

type apiCore struct {
	handler pipeline.EventHandler
	store   *store.Store
}

func (c *apiCore) Ingest(ctx context.Context, ev events.Event) (events.Decision, error) {
	return c.handler.Handle(ctx, ev)
}
func (c *apiCore) Ping(ctx context.Context) error {
	return c.store.PingContext(ctx)
}

func runServe(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", "127.0.0.1:8080", "адрес сервера")
	limit := fs.Int("rate-limit", 100, "число запросов за интервал")
	window := fs.Duration("rate-window", time.Second, "интервал ограничения")
	tokensPath := fs.String("tokens-file", "", "абсолютный путь к локальной конфигурации токенов (обязателен)")
	artifactDir := fs.String("artifact-root", "testdata/artifacts", "корневой каталог артефактов")
	dbPath := fs.String("db", "var/state.db", "файл состояния SQLite")
	parseErr := fs.Parse(args)
	if errors.Is(parseErr, flag.ErrHelp) {
		fs.SetOutput(out)
		fs.Usage()
		return 0
	}
	if parseErr != nil || fs.NArg() != 0 || *limit < 1 || *window <= 0 ||
		!filepath.IsAbs(*tokensPath) || *artifactDir == "" || *dbPath == "" {
		fmt.Fprintln(errOut, "Ошибка параметров сервера")
		return 2
	}
	host, port, err := net.SplitHostPort(*addr)
	portNumber, portErr := strconv.Atoi(port)
	if err != nil || host != "127.0.0.1" || portErr != nil || portNumber < 1 || portNumber > 65535 {
		fmt.Fprintln(errOut, "Адрес должен иметь вид 127.0.0.1:порт")
		return 2
	}
	root, err := filepath.Abs(*artifactDir)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		fmt.Fprintln(errOut, "Корень артефактов недоступен")
		return 4
	}
	records, err := authn.LoadTokens(*tokensPath, root)
	if err != nil {
		fmt.Fprintln(errOut, "Ошибка конфигурации аутентификации:", err)
		return 2
	}
	reader, err := tools.NewArtifactReader(root, tools.ArtifactMaxBytes)
	if err != nil {
		fmt.Fprintln(errOut, "Корень артефактов недоступен")
		return 4
	}
	defer reader.Close()
	hasher, err := tools.NewHashArtifact(reader, tools.HashMaxTimeout)
	if err != nil {
		fmt.Fprintln(errOut, "Инструмент хеширования недоступен")
		return 4
	}
	absoluteDB, err := filepath.Abs(*dbPath)
	if err != nil || insideArtifactRoot(root, absoluteDB) {
		fmt.Fprintln(errOut, "Файл SQLite должен находиться вне корня артефактов")
		return 4
	}
	openCtx, cancelOpen := context.WithTimeout(ctx, 7*time.Second)
	db, err := store.Open(openCtx, absoluteDB)
	cancelOpen()
	if err != nil {
		fmt.Fprintln(errOut, "Ошибка открытия или миграции SQLite")
		return 4
	}
	defer db.Close()
	realDB, err := filepath.EvalSymlinks(absoluteDB)
	if err != nil || insideArtifactRoot(root, realDB) {
		fmt.Fprintln(errOut, "Файл SQLite должен находиться вне корня артефактов")
		return 4
	}
	core := &apiCore{handler: pipeline.RuleHandler{}, store: db}
	api := &httpapi.Server{
		Store: db, Ingestor: core, Readiness: core, Logger: slog.New(slog.NewJSONHandler(errOut, nil)),
		RateLimit: *limit, RateWindow: *window, Tokens: records, Artifacts: reader, Hasher: hasher,
	}
	srv := &http.Server{Addr: *addr, Handler: api.Handler(), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(errOut, "Не удалось открыть адрес сервера")
		return 4
	}
	fmt.Fprintf(out, "Сервер слушает %s\n", listener.Addr())
	return serveHTTP(ctx, srv, listener, errOut, 5*time.Second)
}

func insideArtifactRoot(root, state string) bool {
	relative, err := filepath.Rel(root, state)
	return err != nil || filepath.IsLocal(relative)
}

func serveHTTP(ctx context.Context, srv *http.Server, listener net.Listener, errOut io.Writer, timeout time.Duration) int {
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(errOut, "Ошибка HTTP-сервера")
			return 4
		}
		return 0
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			_ = srv.Close()
			<-done
			fmt.Fprintln(errOut, "Истекло время остановки сервера")
			return 4
		}
		if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(errOut, "Ошибка HTTP-сервера")
			return 4
		}
		fmt.Fprintln(errOut, "Сервер остановлен")
		return 0
	}
}
