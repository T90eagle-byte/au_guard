package cli

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"example.org/auguard/internal/httpapi"
	"example.org/auguard/internal/observe"
)

func TestLab12DebugIsolation(t *testing.T) {
	api := (&httpapi.Server{Logger: observe.NewJSONLogger(io.Discard)}).Handler()
	debug := debugHandler()
	for _, tc := range []struct {
		name    string
		handler http.Handler
		path    string
		status  int
	}{
		{"api", api, "/debug/pprof/", 404},
		{"default_mux", http.DefaultServeMux, "/debug/pprof/", 404},
		{"private_mux", debug, "/debug/pprof/", 200},
		{"heap", debug, "/debug/pprof/heap", 200},
		{"cpu_duration_limit", debug, "/debug/pprof/profile?seconds=6", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tc.handler.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("HTTP %d, want %d", w.Code, tc.status)
			}
			if tc.name == "heap" && !bytes.HasPrefix(w.Body.Bytes(), []byte{0x1f, 0x8b}) {
				t.Fatal("heap endpoint did not return a gzip pprof")
			}
			t.Logf("%s: HTTP %d", tc.name, w.Code)
		})
	}
}

func TestLab12DebugFlagRejectsNonLocal(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:6060", ":6060", "127.0.0.1:6061", "[::1]:6060"} {
		var out, errOut bytes.Buffer
		code := runServe(context.Background(), []string{"--tokens-file", "/unused/test.json", "--debug-addr", addr}, &out, &errOut)
		if code != 2 || out.Len() != 0 {
			t.Fatalf("unexpected result for %q: %d", addr, code)
		}
	}
	t.Log("external, wildcard, other port and IPv6 debug addresses rejected before listening")
}

func TestLab12DualShutdown(t *testing.T) {
	var listeners []net.Listener
	for range 2 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		listeners = append(listeners, l)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })}
	debug := &http.Server{Handler: debugHandler()}
	done := make(chan int, 1)
	go func() {
		done <- serveHTTP(ctx, api, listeners[0], io.Discard, time.Second, httpService{debug, listeners[1]})
	}()
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	for i, path := range []string{"/", "/debug/pprof/"} {
		res, err := client.Get("http://" + listeners[i].Addr().String() + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("shutdown exit code=%d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("two-server shutdown exceeded its shared timeout")
	}
	for _, l := range listeners {
		conn, err := net.DialTimeout("tcp", l.Addr().String(), time.Second)
		if err == nil {
			_ = conn.Close()
			t.Fatal("listener survived shutdown")
		}
	}
	t.Log("both loopback listeners closed after one bounded shutdown")
}
