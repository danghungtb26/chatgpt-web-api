package openai

import (
	"bufio"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type responseMetricsWriter struct {
	http.ResponseWriter
	status     int
	bytes      int
	controller *http.ResponseController
}

func (w *responseMetricsWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseMetricsWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}

func (w *responseMetricsWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.controller == nil {
		w.controller = http.NewResponseController(w.ResponseWriter)
	}
	_ = w.controller.Flush()
}

func (w *responseMetricsWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *responseMetricsWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response writer does not support hijacking")
	}
	return hijacker.Hijack()
}

// livenessPaths are scrape endpoints polled every few seconds; logging their
// successful responses is pure noise and per-scrape serialization cost.
func isLivenessPath(path string) bool {
	switch path {
	case "/healthz", "/readyz", "/metrics":
		return true
	}
	return false
}

func requestLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		metrics := &responseMetricsWriter{ResponseWriter: w}
		next.ServeHTTP(metrics, r)
		status := metrics.status
		if status == 0 {
			status = http.StatusOK
		}
		if status < 400 && isLivenessPath(r.URL.Path) {
			return
		}
		slog.InfoContext(
			r.Context(),
			"http_request",
			"request_id", chatgpt.RequestIDFromContext(r.Context()),
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"duration_ms", time.Since(started).Milliseconds(),
			"response_bytes", metrics.bytes,
		)
	})
}
