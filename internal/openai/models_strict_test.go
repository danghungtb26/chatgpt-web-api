package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type strictCatalogBackend struct {
	err error
}

func (b strictCatalogBackend) Stream(_ context.Context, _ chatgpt.Request, emit func(chatgpt.Event) error) error {
	return emit(chatgpt.Event{Done: true})
}

func (b strictCatalogBackend) Models(context.Context) ([]chatgpt.Model, error) {
	return nil, b.err
}

func TestModelsReturnsRealUpstreamErrorWithoutFallback(t *testing.T) {
	for _, path := range []string{"/v1/models", "/v1/models?strict=1"} {
		t.Run(path, func(t *testing.T) {
			h := Handler{Backend: strictCatalogBackend{err: chatgpt.ErrAuthRequired}}.Routes()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if got := w.Header().Get("X-GPTWeb-Models-Source"); got != "" {
				t.Fatalf("unexpected source=%q", got)
			}
		})
	}
}
