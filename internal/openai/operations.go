package openai

import (
	"bufio"
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

// OperationsConfig controls only the local gateway process.
type OperationsConfig struct {
	APIKey                     string
	AuthConfigured             bool
	RequirementsConfigured     bool
	BrowserTransportConfigured bool
	// BrowserTransportGatesReadiness reports whether /readyz must wait for the
	// relay. Only pure browser deployments set this.
	BrowserTransportGatesReadiness bool
	BrowserTransportReady          func(context.Context) bool
	StartedAt                      time.Time
}

// WrapOperations adds local readiness and metrics around Handler.Routes. The
// inner handler remains responsible for the OpenAI route contract, request IDs,
// request logs, and Responses validation.
func WrapOperations(next http.Handler, cfg OperationsConfig) http.Handler {
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now()
	}
	state := newOperationsState(cfg)

	operationsHandler := requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/readyz":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", strings.Join([]string{http.MethodGet, http.MethodHead}, ", "))
				writeParamError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "", "Method not allowed")
				return
			}
			state.ready(w, r.Context())
		case "/metrics":
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", strings.Join([]string{http.MethodGet, http.MethodHead}, ", "))
				writeParamError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "", "Method not allowed")
				return
			}
			if !localAPIKeyAuthorized(cfg.APIKey, r) {
				writeError(w, http.StatusUnauthorized, "authentication_error", "invalid API key")
				return
			}
			state.serveMetrics(w)
		}
	}))

	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" || r.URL.Path == "/metrics" {
			requestID := ensureLocalRequestID(w)
			r = r.WithContext(chatgpt.WithRequestID(r.Context(), requestID))
			operationsHandler.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})

	return state.metricsMiddleware(router)
}

func ensureLocalRequestID(w http.ResponseWriter) string {
	requestID := strings.TrimSpace(w.Header().Get("X-Request-ID"))
	if requestID == "" {
		requestID = newRequestID()
		w.Header().Set("X-Request-ID", requestID)
	}
	return requestID
}

type operationsState struct {
	cfg     OperationsConfig
	metrics operationMetrics
}

func newOperationsState(cfg OperationsConfig) *operationsState {
	return &operationsState{cfg: cfg}
}

func (s *operationsState) ready(w http.ResponseWriter, ctx context.Context) {
	// A configured browser transport only gates readiness when it is the
	// required serving path. In auto mode the direct transport serves turns and
	// the relay is a best-effort fallback, so its absence cannot mark the
	// service unready.
	browserReady := !s.cfg.BrowserTransportConfigured || !s.cfg.BrowserTransportGatesReadiness
	if s.cfg.BrowserTransportConfigured && s.cfg.BrowserTransportGatesReadiness && s.cfg.BrowserTransportReady != nil {
		browserReady = s.cfg.BrowserTransportReady(ctx)
	}
	status := http.StatusOK
	if !s.cfg.AuthConfigured || !browserReady {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{
		"ready": s.cfg.AuthConfigured && browserReady,
		"checks": map[string]any{
			"chatgpt_auth_configured":          s.cfg.AuthConfigured,
			"requirements_provider_configured": s.cfg.RequirementsConfigured,
			"browser_transport_configured":     s.cfg.BrowserTransportConfigured,
			"browser_transport_ready":          browserReady,
		},
	})
}

type operationMetrics struct {
	requestsTotal    atomic.Uint64
	requestsInFlight atomic.Int64
	durationNanos    atomic.Uint64
	firstByteNanos   atomic.Uint64
	firstByteCount   atomic.Uint64
	responseBytes    atomic.Uint64
	status2xx        atomic.Uint64
	status3xx        atomic.Uint64
	status4xx        atomic.Uint64
	status5xx        atomic.Uint64
}

func (s *operationsState) metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		s.metrics.requestsTotal.Add(1)
		s.metrics.requestsInFlight.Add(1)
		defer s.metrics.requestsInFlight.Add(-1)

		recorder := &operationResponseWriter{ResponseWriter: w, started: started, metrics: &s.metrics}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		s.metrics.durationNanos.Add(uint64(time.Since(started)))
		s.metrics.responseBytes.Add(uint64(recorder.bytes))
		switch status / 100 {
		case 2:
			s.metrics.status2xx.Add(1)
		case 3:
			s.metrics.status3xx.Add(1)
		case 4:
			s.metrics.status4xx.Add(1)
		case 5:
			s.metrics.status5xx.Add(1)
		}
	})
}

type operationResponseWriter struct {
	http.ResponseWriter
	status     int
	bytes      int
	started    time.Time
	metrics    *operationMetrics
	controller *http.ResponseController
}

func (w *operationResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	if w.metrics != nil {
		w.metrics.firstByteNanos.Add(uint64(time.Since(w.started)))
		w.metrics.firstByteCount.Add(1)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *operationResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}

func (w *operationResponseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.controller == nil {
		w.controller = http.NewResponseController(w.ResponseWriter)
	}
	_ = w.controller.Flush()
}

func (w *operationResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *operationResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response writer does not support hijacking")
	}
	return hijacker.Hijack()
}

func (s *operationsState) serveMetrics(w http.ResponseWriter) {
	now := time.Now()
	started := s.cfg.StartedAt
	if started.IsZero() || started.After(now) {
		started = now
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_process_start_time_seconds Unix time when the gateway process started.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_process_start_time_seconds gauge\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_process_start_time_seconds %d\n", started.Unix())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_process_uptime_seconds Gateway process uptime.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_process_uptime_seconds gauge\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_process_uptime_seconds %.3f\n", now.Sub(started).Seconds())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_go_goroutines Current Go goroutine count.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_go_goroutines gauge\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_go_goroutines %d\n", runtime.NumGoroutine())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_requests_total HTTP requests observed by the gateway.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_requests_total counter\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_requests_total %d\n", s.metrics.requestsTotal.Load())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_requests_in_flight Current HTTP requests in flight.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_requests_in_flight gauge\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_requests_in_flight %d\n", s.metrics.requestsInFlight.Load())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_request_duration_seconds Total request processing time.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_request_duration_seconds counter\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_request_duration_seconds %.6f\n", float64(s.metrics.durationNanos.Load())/float64(time.Second))
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_time_to_first_byte_seconds Total time to first response byte.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_time_to_first_byte_seconds counter\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_time_to_first_byte_seconds %.6f\n", float64(s.metrics.firstByteNanos.Load())/float64(time.Second))
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_time_to_first_byte_observations_total Requests with a response header.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_time_to_first_byte_observations_total counter\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_time_to_first_byte_observations_total %d\n", s.metrics.firstByteCount.Load())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_response_bytes_total Response bytes written.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_response_bytes_total counter\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_response_bytes_total %d\n", s.metrics.responseBytes.Load())
	_, _ = fmt.Fprintf(w, "# HELP gptweb2api_http_responses_total Responses grouped by status class.\n")
	_, _ = fmt.Fprintf(w, "# TYPE gptweb2api_http_responses_total counter\n")
	_, _ = fmt.Fprintf(w, "gptweb2api_http_responses_total{class=\"2xx\"} %d\n", s.metrics.status2xx.Load())
	_, _ = fmt.Fprintf(w, "gptweb2api_http_responses_total{class=\"3xx\"} %d\n", s.metrics.status3xx.Load())
	_, _ = fmt.Fprintf(w, "gptweb2api_http_responses_total{class=\"4xx\"} %d\n", s.metrics.status4xx.Load())
	_, _ = fmt.Fprintf(w, "gptweb2api_http_responses_total{class=\"5xx\"} %d\n", s.metrics.status5xx.Load())
}

func localAPIKeyAuthorized(apiKey string, r *http.Request) bool {
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return true
	}
	got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	return subtle.ConstantTimeCompare([]byte(got), []byte(apiKey)) == 1
}
