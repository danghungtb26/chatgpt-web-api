package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

func TestReadinessUsesLocalConfigurationOnly(t *testing.T) {
	innerCalls := 0
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		innerCalls++
		w.WriteHeader(http.StatusNoContent)
	})

	for _, tc := range []struct {
		name   string
		ready  bool
		status int
	}{
		{name: "configured", ready: true, status: http.StatusOK},
		{name: "missing auth", ready: false, status: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := WrapOperations(inner, OperationsConfig{AuthConfigured: tc.ready})
			req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if !strings.HasPrefix(w.Header().Get("X-Request-ID"), "req_") {
				t.Fatalf("request id=%q", w.Header().Get("X-Request-ID"))
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if got, _ := body["ready"].(bool); got != tc.ready {
				t.Fatalf("ready=%v body=%#v", got, body)
			}
		})
	}
	if innerCalls != 0 {
		t.Fatalf("readiness called upstream handler %d times", innerCalls)
	}
}

func TestReadinessFailsWhenConfiguredBrowserTransportIsDown(t *testing.T) {
	var observedRequestID string
	h := WrapOperations(http.NotFoundHandler(), OperationsConfig{
		AuthConfigured:                 true,
		BrowserTransportConfigured:     true,
		BrowserTransportGatesReadiness: true,
		BrowserTransportReady: func(ctx context.Context) bool {
			observedRequestID = chatgpt.RequestIDFromContext(ctx)
			return false
		},
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if observedRequestID == "" || observedRequestID != w.Header().Get("X-Request-ID") {
		t.Fatalf("readiness request id=%q response id=%q", observedRequestID, w.Header().Get("X-Request-ID"))
	}
	var body struct {
		Ready  bool            `json:"ready"`
		Checks map[string]bool `json:"checks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Ready || body.Checks["browser_transport_ready"] {
		t.Fatalf("body=%#v", body)
	}
}

// In auto mode the relay is a fallback only: a configured but down relay must
// not mark the gateway unready while the direct transport serves traffic.
func TestReadinessIgnoresFallbackRelayInAutoMode(t *testing.T) {
	h := WrapOperations(http.NotFoundHandler(), OperationsConfig{
		AuthConfigured:                 true,
		BrowserTransportConfigured:     true,
		BrowserTransportGatesReadiness: false,
		BrowserTransportReady: func(context.Context) bool {
			return false
		},
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body struct {
		Ready  bool            `json:"ready"`
		Checks map[string]bool `json:"checks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Ready || !body.Checks["browser_transport_ready"] {
		t.Fatalf("body=%#v", body)
	}
}

func TestMetricsRequireConfiguredAPIKeyAndExposeSafeCounters(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := WrapOperations(inner, OperationsConfig{APIKey: "secret", AuthConfigured: true, StartedAt: time.Now().Add(-time.Minute)})

	unauthorized := httptest.NewRecorder()
	h.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", unauthorized.Code, unauthorized.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); !strings.Contains(got, "text/plain") {
		t.Fatalf("content-type=%q", got)
	}
	body := w.Body.String()
	for _, metric := range []string{
		"gptweb2api_process_uptime_seconds",
		"gptweb2api_http_requests_total",
		"gptweb2api_http_requests_in_flight",
	} {
		if !strings.Contains(body, metric) {
			t.Fatalf("missing %s in metrics", metric)
		}
	}
	for _, forbidden := range []string{"secret", "Authorization", "Cookie", "account_id"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("metrics leaked %q", forbidden)
		}
	}
}

func TestOperationsNeverGenerateLocalRateLimitErrors(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	h := WrapOperations(inner, OperationsConfig{AuthConfigured: true})
	for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/v1/images/generations"} {
		for i := 0; i < 3; i++ {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
			if w.Code != http.StatusNoContent {
				t.Fatalf("path=%s request=%d status=%d body=%s", path, i, w.Code, w.Body.String())
			}
			if got := w.Header().Get("Retry-After"); got != "" {
				t.Fatalf("path=%s request=%d retry-after=%q", path, i, got)
			}
			if strings.Contains(w.Body.String(), "local_concurrency_limit_exceeded") || strings.Contains(w.Body.String(), "local_rate_limit_exceeded") {
				t.Fatalf("path=%s request=%d body=%s", path, i, w.Body.String())
			}
		}
	}
}

func TestOperationsWrapperPreservesStreamingFlusher(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Error("wrapped writer does not implement http.Flusher")
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	h := WrapOperations(inner, OperationsConfig{AuthConfigured: true})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
}
