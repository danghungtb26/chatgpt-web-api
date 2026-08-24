package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type fakeBackend struct{}

type errorBackend struct {
	err error
}

type imageBackend struct{ fakeBackend }

func (imageBackend) GenerateImage(_ context.Context, in chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	if in.Model != "auto" || in.Prompt != "draw a circle" || in.N != 1 {
		return chatgpt.ImageGenerationResult{}, fmt.Errorf("unexpected input: %+v", in)
	}
	return chatgpt.ImageGenerationResult{Created: 123, Images: []chatgpt.GeneratedImage{{MIMEType: "image/png", DataBase64: "iVBORw0KGgo="}}}, nil
}

func (b errorBackend) Stream(_ context.Context, _ chatgpt.Request, _ func(chatgpt.Event) error) error {
	return b.err
}

func (fakeBackend) Stream(_ context.Context, _ chatgpt.Request, emit func(chatgpt.Event) error) error {
	if err := emit(chatgpt.Event{Text: "hello"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: " world"}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func TestNonStreamingCompletion(t *testing.T) {
	h := Handler{Backend: fakeBackend{}, APIKey: "k"}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer k")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ChatCompletionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if got := out.Choices[0].Message.Content; got != "hello world" {
		t.Fatalf("got %q", got)
	}
}

func TestLegacyCompletion(t *testing.T) {
	h := Handler{Backend: fakeBackend{}, APIKey: "k"}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"auto","prompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer k")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out CompletionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "text_completion" || len(out.Choices) != 1 || out.Choices[0].Text != "hello world" || out.Choices[0].FinishReason == nil || *out.Choices[0].FinishReason != "stop" {
		t.Fatalf("output=%#v", out)
	}
}

func TestLegacyCompletionStreaming(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"auto","prompt":"hi","stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"text":"hello"`) || !strings.Contains(w.Body.String(), "data: [DONE]") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestLegacyCompletionRejectsUnsupportedMaxTokens(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/completions", strings.NewReader(`{"model":"auto","prompt":"hi","max_tokens":10}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "max_tokens") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestImageGenerationReturnsBase64(t *testing.T) {
	h := Handler{Backend: imageBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"prompt":"draw a circle","response_format":"b64_json"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ImageGenerationResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Created != 123 || len(out.Data) != 1 || out.Data[0].Base64JSON != "iVBORw0KGgo=" {
		t.Fatalf("output=%+v", out)
	}
}

func TestImageGenerationRejectsUnsupportedShape(t *testing.T) {
	h := Handler{Backend: imageBackend{}}.Routes()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"prompt":"draw a circle","size":"1024x1024"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "size") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestImageEditAcceptsMultipartImage(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("prompt", "draw a circle"); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("response_format", "b64_json"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("image", "source.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: imageBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "iVBORw0KGgo=") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestChatCompletionAcceptsBase64ImageInput(t *testing.T) {
	backend := &captureResponsesBackend{}
	h := Handler{Backend: backend}.Routes()
	body := `{"model":"auto","messages":[{"role":"user","content":[{"type":"text","text":"what is shown?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if len(backend.request.Attachments) != 1 || backend.request.Attachments[0].MIMEType != "image/png" || backend.request.Turns[0].Text != "what is shown?" {
		t.Fatalf("request=%#v", backend.request)
	}
}

func TestChatCompletionRejectsPrivateRemoteImageURL(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	body := `{"model":"auto","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://127.0.0.1/image.png"}}]}]}`
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "non-public address") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestStreamingCompletion(t *testing.T) {
	h := Handler{Backend: fakeBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	body := w.Body.String()
	if !strings.Contains(body, `"content":"hello"`) || !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("unexpected SSE: %s", body)
	}
}

func TestRateLimitMapsStatusAndRetryAfter(t *testing.T) {
	err := &chatgpt.UpstreamError{
		Cause:      chatgpt.ErrRateLimited,
		StatusCode: http.StatusTooManyRequests,
		Message:    "rate limit reached",
		RetryAfter: "9",
	}
	h := Handler{Backend: errorBackend{err: err}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "9" {
		t.Fatalf("retry-after=%q", got)
	}
}

func TestBrowserRelayBackpressurePreservesStatusAndRetryAfter(t *testing.T) {
	err := &chatgpt.BrowserRelayError{
		StatusCode: http.StatusServiceUnavailable,
		Code:       "relay_queue_full",
		Message:    "Browser relay queue is full.",
		RetryAfter: "2",
	}
	h := Handler{Backend: errorBackend{err: err}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}]}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("retry-after=%q", got)
	}
}

func TestStreamingErrorBeforeFirstEventCanReturnHTTPError(t *testing.T) {
	err := &chatgpt.UpstreamError{
		Cause:      chatgpt.ErrCloudflareChallenge,
		StatusCode: http.StatusForbidden,
		Message:    "Cloudflare returned a challenge page",
		CFRay:      "ray-test",
	}
	h := Handler{Backend: errorBackend{err: err}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); !strings.Contains(got, "application/json") {
		t.Fatalf("content-type=%q", got)
	}
	var out ErrorResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Error.Type != "upstream_cloudflare_challenge" {
		t.Fatalf("type=%q", out.Error.Type)
	}
}

type catalogBackend struct {
	fakeBackend
	models []chatgpt.Model
	err    error
}

func (b catalogBackend) Models(context.Context) ([]chatgpt.Model, error) {
	return b.models, b.err
}

func TestModelsUsesDynamicCatalog(t *testing.T) {
	h := Handler{Backend: catalogBackend{models: []chatgpt.Model{{ID: "gpt-5-6-pro", Name: "GPT-5.6 Pro"}}}}.Routes()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-GPTWeb-Models-Source"); got != "upstream" {
		t.Fatalf("source=%q", got)
	}
	var out ModelList
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 2 || out.Data[0].ID != "auto" || out.Data[1].ID != "gpt-5-6-pro" {
		t.Fatalf("models=%#v", out.Data)
	}
}
