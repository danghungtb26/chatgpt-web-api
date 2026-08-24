package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type captureContinuationBackend struct {
	got chatgpt.Request
}

func (b *captureContinuationBackend) Stream(_ context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	b.got = in
	return emit(chatgpt.Event{Done: true})
}

func TestContinuationHeadersPopulateBackendRequest(t *testing.T) {
	backend := &captureContinuationBackend{}
	h := Handler{Backend: backend}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.6-thinking","messages":[{"role":"user","content":"next"}]}`))
	req.Header.Set("X-GPTWeb-Conversation-ID", "conv-1")
	req.Header.Set("X-GPTWeb-Assistant-Message-ID", "msg-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if backend.got.ConversationID != "conv-1" || backend.got.ParentMessageID != "msg-1" {
		t.Fatalf("backend request=%#v", backend.got)
	}
}

func TestChatCompletionDefaultsToFreshConversation(t *testing.T) {
	backend := &captureContinuationBackend{}
	h := Handler{Backend: backend}.Routes()
	for _, prompt := range []string{"first", "second"} {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"`+prompt+`"}]}`))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if backend.got.ConversationID != "" || backend.got.ParentMessageID != "" {
			t.Fatalf("fresh request unexpectedly continued: %#v", backend.got)
		}
	}
}

func TestContinuationRequiresBothIdentifiers(t *testing.T) {
	backend := &captureContinuationBackend{}
	h := Handler{Backend: backend}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"next"}]}`))
	req.Header.Set("X-GPTWeb-Conversation-ID", "conv-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}
