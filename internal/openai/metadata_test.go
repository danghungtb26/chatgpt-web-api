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

type metadataBackend struct{}

func (metadataBackend) Stream(_ context.Context, _ chatgpt.Request, emit func(chatgpt.Event) error) error {
	percent := 71.5
	duration := 7.0
	if err := emit(chatgpt.Event{ConversationID: "conv-1", AssistantMessageID: "msg-1", ResolvedModel: "resolved-model"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Context: &chatgpt.ContextTransport{
		Mode: "file-input", Model: "gpt-5.6", InputBytes: 123456, DocumentBytes: 124000, Parts: 2,
	}}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{ToolUsed: "python"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Progress: &chatgpt.ReasoningProgress{
		Percent:             &percent,
		InitialText:         "Reasoning",
		FinishedText:        "Thought for 7s",
		FinishedDurationSec: &duration,
		ThinkingEffort:      "standard",
	}}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Limits: []chatgpt.FeatureLimit{{
		FeatureName: "image_gen",
		Remaining:   935,
		ResetAfter:  "2026-08-02T00:00:00Z",
	}}}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: "hello"}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func TestStreamingMetadataSetsHeadersWithoutEmptyChunk(t *testing.T) {
	h := Handler{Backend: metadataBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got := w.Header().Get("X-GPTWeb-Conversation-ID"); got != "conv-1" {
		t.Fatalf("conversation header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Assistant-Message-ID"); got != "msg-1" {
		t.Fatalf("message header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Resolved-Model"); got != "resolved-model" {
		t.Fatalf("model header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Context-Mode"); got != "file-input" {
		t.Fatalf("context mode header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Context-Model"); got != "gpt-5.6" {
		t.Fatalf("context model header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Tools-Used"); got != "python" {
		t.Fatalf("tools header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Context-Input-Bytes"); got != "123456" {
		t.Fatalf("context input bytes header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Context-Document-Bytes"); got != "124000" {
		t.Fatalf("context document bytes header=%q", got)
	}
	if got := w.Header().Get("X-GPTWeb-Context-Parts"); got != "2" {
		t.Fatalf("context parts header=%q", got)
	}
	body := w.Body.String()
	if strings.Count(body, `"content":""`) != 0 {
		t.Fatalf("metadata produced empty content chunk: %s", body)
	}
	if !strings.Contains(body, `"content":"hello"`) {
		t.Fatalf("missing text chunk: %s", body)
	}
}

func TestChatCompletionsIncludesGPTWebMetadata(t *testing.T) {
	h := Handler{Backend: metadataBackend{}}.Routes()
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
	assertGPTWebMetadata(t, out.GPTWeb)
}

func TestStreamingChatCompletionsIncludesGPTWebMetadata(t *testing.T) {
	h := Handler{Backend: metadataBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{`"gptweb"`, `"feature_name":"image_gen"`, `"percent":71.5`, `data: [DONE]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in stream: %s", want, body)
		}
	}
	if !strings.Contains(body, `"tools_used":["python"]`) {
		t.Fatalf("missing tools metadata: %s", body)
	}
}

func TestResponsesIncludesGPTWebMetadata(t *testing.T) {
	h := Handler{Backend: metadataBackend{}}.Routes()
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
	assertGPTWebMetadata(t, out.GPTWeb)
}

func TestStreamingResponsesIncludesGPTWebMetadataOnStandardEvents(t *testing.T) {
	h := Handler{Backend: metadataBackend{}}.Routes()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"auto","input":"hi","stream":true}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{
		"event: response.created",
		"event: response.output_text.delta",
		"event: response.completed",
		`"gptweb"`,
		`"feature_name":"image_gen"`,
		`"thinking_effort":"standard"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in stream: %s", want, body)
		}
	}
	if strings.Contains(body, "event: gptweb.") {
		t.Fatalf("metadata must stay on standard Responses events: %s", body)
	}
}

func TestMetadataStateCopiesPointerValues(t *testing.T) {
	percent := 10.0
	var state gptwebMetadataState
	state.Update(chatgpt.Event{Progress: &chatgpt.ReasoningProgress{Percent: &percent}})
	percent = 99
	snapshot := state.Snapshot()
	if snapshot == nil || snapshot.Progress == nil || snapshot.Progress.Percent == nil || *snapshot.Progress.Percent != 10 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
	*snapshot.Progress.Percent = 22
	second := state.Snapshot()
	if second == nil || second.Progress == nil || second.Progress.Percent == nil || *second.Progress.Percent != 10 {
		t.Fatalf("state was mutated through snapshot: %#v", second)
	}
}

func assertGPTWebMetadata(t *testing.T, metadata *GPTWebMetadata) {
	t.Helper()
	if metadata == nil || len(metadata.Limits) != 1 || metadata.Progress == nil {
		t.Fatalf("metadata=%#v", metadata)
	}
	if len(metadata.ToolsUsed) != 1 || metadata.ToolsUsed[0] != "python" {
		t.Fatalf("tools=%#v", metadata.ToolsUsed)
	}
	if metadata.Limits[0].FeatureName != "image_gen" || metadata.Limits[0].Remaining != 935 {
		t.Fatalf("limits=%#v", metadata.Limits)
	}
	if metadata.Progress.Percent == nil || *metadata.Progress.Percent != 71.5 {
		t.Fatalf("progress=%#v", metadata.Progress)
	}
	if metadata.Progress.FinishedDurationSec == nil || *metadata.Progress.FinishedDurationSec != 7 {
		t.Fatalf("progress=%#v", metadata.Progress)
	}
}
