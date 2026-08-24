package openai

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestLogIsCredentialSafe(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	h := Handler{Backend: fakeBackend{}, APIKey: "super-secret-api-key"}.Routes()
	req := httptest.NewRequest(
		http.MethodPost,
		"/v1/chat/completions?token=query-secret",
		strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"body-secret"}]}`),
	)
	req.Header.Set("Authorization", "Bearer super-secret-api-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	logged := logs.String()
	for _, secret := range []string{"super-secret-api-key", "query-secret", "body-secret", "Authorization"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("log leaked %q: %s", secret, logged)
		}
	}
	for _, expected := range []string{`"msg":"http_request"`, `"method":"POST"`, `"path":"/v1/chat/completions"`, `"status":200`, `"request_id":"req_`} {
		if !strings.Contains(logged, expected) {
			t.Fatalf("log missing %q: %s", expected, logged)
		}
	}
}
