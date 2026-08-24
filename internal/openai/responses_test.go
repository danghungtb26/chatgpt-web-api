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

type captureResponsesBackend struct {
	request chatgpt.Request
}

func (b *captureResponsesBackend) Stream(_ context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	b.request = in
	if err := emit(chatgpt.Event{ConversationID: "conv-1", AssistantMessageID: "msg-upstream", ResolvedModel: "gpt-5-6-thinking"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: "hello"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: " world"}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func TestResponsesNonStreamingStringInput(t *testing.T) {
	backend := &captureResponsesBackend{}
	h := Handler{Backend: backend}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out ResponsesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Object != "response" || out.Status != "completed" {
		t.Fatalf("response=%#v", out)
	}
	if out.Model != "gpt-5-6-thinking" {
		t.Fatalf("model=%q", out.Model)
	}
	if len(out.Output) != 1 || len(out.Output[0].Content) != 1 || out.Output[0].Content[0].Text != "hello world" {
		t.Fatalf("output=%#v", out.Output)
	}
	if len(backend.request.Turns) != 1 || backend.request.Turns[0].Role != "user" || backend.request.Turns[0].Text != "hi" {
		t.Fatalf("backend request=%#v", backend.request)
	}
	if got := w.Header().Get("X-GPTWeb-Conversation-ID"); got != "conv-1" {
		t.Fatalf("conversation header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Resolved-Model"); got != "gpt-5-6-thinking" {
		t.Fatalf("resolved model header=%q", got)
	}
}

func TestResponsesInstructionsAndMessageInput(t *testing.T) {
	backend := &captureResponsesBackend{}
	h := Handler{Backend: backend}.Routes()
	body := `{"model":"auto","instructions":"be concise","input":[{"role":"user","content":[{"type":"input_text","text":"question"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if len(backend.request.Turns) != 2 {
		t.Fatalf("turns=%#v", backend.request.Turns)
	}
	if backend.request.Turns[0].Role != "system" || backend.request.Turns[0].Text != "be concise" {
		t.Fatalf("system turn=%#v", backend.request.Turns[0])
	}
	if backend.request.Turns[1].Role != "user" || backend.request.Turns[1].Text != "question" {
		t.Fatalf("user turn=%#v", backend.request.Turns[1])
	}
}

func TestResponsesAcceptsBase64ImageInput(t *testing.T) {
	backend := &captureResponsesBackend{}
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: backend, ResponseContinuations: store}.Routes()
	body := `{"model":"auto","input":[{"role":"user","content":[{"type":"input_text","text":"read it"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="}]}]}`
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if len(backend.request.Attachments) != 1 || backend.request.Turns[0].Text != "read it" {
		t.Fatalf("request=%#v", backend.request)
	}
}

func TestResponsesStreamingUsesResponsesEvents(t *testing.T) {
	h := Handler{Backend: &captureResponsesBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{
		"event: response.created",
		"event: response.in_progress",
		"event: response.output_item.added",
		"event: response.content_part.added",
		"event: response.output_text.delta",
		`"delta":"hello"`,
		"event: response.output_text.done",
		"event: response.content_part.done",
		"event: response.output_item.done",
		"event: response.completed",
		`"model":"gpt-5-6-thinking"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in stream: %s", want, body)
		}
	}
	if strings.Contains(body, "data: [DONE]") {
		t.Fatalf("Responses stream should terminate with response.completed, got: %s", body)
	}
}

func TestResponsesPreviousResponseIDContinuesStoredWebConversation(t *testing.T) {
	backend := &captureResponsesBackend{}
	h := Handler{Backend: backend}.Routes()

	firstReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"first"}`))
	firstW := httptest.NewRecorder()
	h.ServeHTTP(firstW, firstReq)
	if firstW.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", firstW.Code, firstW.Body.String())
	}
	var first ResponsesResponse
	if err := json.Unmarshal(firstW.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.ID == "" {
		t.Fatal("missing first response id")
	}

	secondBody := `{"model":"auto","input":"second","previous_response_id":"` + first.ID + `"}`
	secondReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(secondBody))
	secondW := httptest.NewRecorder()
	h.ServeHTTP(secondW, secondReq)
	if secondW.Code != http.StatusOK {
		t.Fatalf("second status=%d body=%s", secondW.Code, secondW.Body.String())
	}
	if backend.request.ConversationID != "conv-1" || backend.request.ParentMessageID != "msg-upstream" {
		t.Fatalf("continuation=%#v", backend.request)
	}
	var second ResponsesResponse
	if err := json.Unmarshal(secondW.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if second.PreviousResponseID != first.ID {
		t.Fatalf("previous_response_id=%q want=%q", second.PreviousResponseID, first.ID)
	}
}

func TestResponsesRejectsUnknownPreviousResponseID(t *testing.T) {
	h := Handler{Backend: &captureResponsesBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","previous_response_id":"resp_missing"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "unknown or expired previous_response_id") {
		t.Fatalf("body=%s", w.Body.String())
	}
}

func TestResponsesRejectsPreviousResponseIDWithExplicitContinuation(t *testing.T) {
	responseContinuations.Put("resp_known", "conv-known", "msg-known")
	h := Handler{Backend: &captureResponsesBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","previous_response_id":"resp_known"}`))
	req.Header.Set("X-GPTWeb-Conversation-ID", "conv-explicit")
	req.Header.Set("X-GPTWeb-Assistant-Message-ID", "msg-explicit")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "cannot be combined") {
		t.Fatalf("body=%s", w.Body.String())
	}
}

func TestResponsesRejectsUnsupportedFeatures(t *testing.T) {
	for name, body := range map[string]string{
		"tools":                      `{"model":"auto","input":"hi","tools":[{"type":"web_search"}]}`,
		"conversation":               `{"model":"auto","input":"hi","conversation":"conv_123"}`,
		"background":                 `{"model":"auto","input":"hi","background":true}`,
		"instructions with previous": `{"model":"auto","input":"hi","instructions":"new rules","previous_response_id":"resp_any"}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := Handler{Backend: &captureResponsesBackend{}}.Routes()
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestResponsesExplicitWebContinuationHeaders(t *testing.T) {
	backend := &captureResponsesBackend{}
	h := Handler{Backend: backend}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"next"}`))
	req.Header.Set("X-GPTWeb-Conversation-ID", "conv-old")
	req.Header.Set("X-GPTWeb-Assistant-Message-ID", "msg-old")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if backend.request.ConversationID != "conv-old" || backend.request.ParentMessageID != "msg-old" {
		t.Fatalf("continuation=%#v", backend.request)
	}
}
