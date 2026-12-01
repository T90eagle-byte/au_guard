package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"example.org/auguard/internal/authn"
	"example.org/auguard/internal/events"
	"example.org/auguard/internal/httpapi"
	"example.org/auguard/internal/observe"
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
	debugAddr := fs.String("debug-addr", "", "отдельный pprof на 127.0.0.1:6060")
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
	if *debugAddr != "" && (*debugAddr != allowedDebugAddr || *addr == *debugAddr) {
		fmt.Fprintln(errOut, "Диагностика принимает только отдельный адрес 127.0.0.1:6060")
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
		Store: db, Ingestor: core, Readiness: core, Logger: observe.NewJSONLogger(errOut),
		RateLimit: *limit, RateWindow: *window, Tokens: records, Artifacts: reader, Hasher: hasher,
	}
	srv := &http.Server{Addr: *addr, Handler: api.Handler(), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(errOut, "Не удалось открыть адрес сервера")
		return 4
	}
	defer listener.Close()
	var additional []httpService
	if *debugAddr != "" {
		debugListener, err := net.Listen("tcp", *debugAddr)
		if err != nil {
			fmt.Fprintln(errOut, "Не удалось открыть диагностический адрес")
			return 4
		}
		defer debugListener.Close()
		debug := &http.Server{
			Handler: debugHandler(), ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second,
			WriteTimeout: 8 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8 << 10,
			BaseContext: func(net.Listener) context.Context { return ctx },
		}
		additional = append(additional, httpService{debug, debugListener})
		fmt.Fprintf(out, "Диагностика слушает %s\n", debugListener.Addr())
	}
	fmt.Fprintf(out, "Сервер слушает %s\n", listener.Addr())
	return serveHTTP(ctx, srv, listener, errOut, 5*time.Second, additional...)
}

func insideArtifactRoot(root, state string) bool {
	relative, err := filepath.Rel(root, state)
	return err != nil || filepath.IsLocal(relative)
}

type httpService struct {
	server   *http.Server
	listener net.Listener
}

func serveHTTP(ctx context.Context, srv *http.Server, listener net.Listener, errOut io.Writer, timeout time.Duration, additional ...httpService) int {
	services := append([]httpService{{srv, listener}}, additional...)
	done := make(chan error, len(services))
	for _, service := range services {
		go func() { done <- service.server.Serve(service.listener) }()
	}
	pending := len(services)
	var serveFailed bool
	select {
	case err := <-done:
		pending--
		serveFailed = err != nil && !errors.Is(err, http.ErrServerClosed)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	stopped := make(chan error, len(services))
	for _, service := range services {
		go func() {
			err := service.server.Shutdown(shutdownCtx)
			if err != nil {
				_ = service.server.Close()
			}
			stopped <- err
		}()
	}
	var shutdownFailed bool
	for range services {
		shutdownFailed = (<-stopped != nil) || shutdownFailed
	}
	for range pending {
		err := <-done
		serveFailed = (err != nil && !errors.Is(err, http.ErrServerClosed)) || serveFailed
	}
	if shutdownFailed {
		fmt.Fprintln(errOut, "Истекло время остановки сервера")
		return 4
	}
	if serveFailed {
		fmt.Fprintln(errOut, "Ошибка HTTP-сервера")
		return 4
	}
	fmt.Fprintln(errOut, "Сервер остановлен")
	return 0
}
