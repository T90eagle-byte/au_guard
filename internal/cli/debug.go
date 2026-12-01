package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"runtime/pprof"
	"strconv"
	"time"
)

const allowedDebugAddr = "127.0.0.1:6060"

// Используем генераторы runtime/pprof, чтобы импорт не зарегистрировал маршруты
// на http.DefaultServeMux. Все маршруты живут только на отдельном mux.
func debugHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		for _, p := range pprof.Profiles() {
			fmt.Fprintln(w, p.Name())
		}
		fmt.Fprintln(w, "profile")
	})
	mux.HandleFunc("GET /debug/pprof/{profile}", func(w http.ResponseWriter, r *http.Request) {
		p := pprof.Lookup(r.PathValue("profile"))
		if p == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_ = p.WriteTo(w, 0)
	})
	mux.HandleFunc("GET /debug/pprof/profile", cpuProfile)
	return mux
}

func cpuProfile(w http.ResponseWriter, r *http.Request) {
	seconds := 2
	if value := r.URL.Query().Get("seconds"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > 5 {
			http.Error(w, "seconds out of range (1-5)", http.StatusBadRequest)
			return
		}
		seconds = n
	}
	var data bytes.Buffer
	if err := pprof.StartCPUProfile(&data); err != nil {
		http.Error(w, "CPU profile unavailable", http.StatusServiceUnavailable)
		return
	}
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
	case <-timer.C:
	}
	pprof.StopCPUProfile()
	if r.Context().Err() != nil {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(data.Bytes())
}
