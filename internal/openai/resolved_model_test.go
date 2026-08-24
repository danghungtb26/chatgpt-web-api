package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type resolvedModelBackend struct{}

func (resolvedModelBackend) Stream(_ context.Context, _ chatgpt.Request, emit func(chatgpt.Event) error) error {
	if err := emit(chatgpt.Event{ResolvedModel: "gpt-5-6-thinking"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: "ok"}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func TestChatCompletionReturnsResolvedModel(t *testing.T) {
	h := Handler{Backend: resolvedModelBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ChatCompletionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Model != "gpt-5-6-thinking" {
		t.Fatalf("model=%q", out.Model)
	}
	if got := w.Header().Get("X-GPTWeb-Resolved-Model"); got != "gpt-5-6-thinking" {
		t.Fatalf("header=%q", got)
	}
}

func TestStreamingChatCompletionUsesResolvedModel(t *testing.T) {
	h := Handler{Backend: resolvedModelBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"model":"gpt-5-6-thinking"`) {
		t.Fatalf("stream=%s", body)
	}
}
