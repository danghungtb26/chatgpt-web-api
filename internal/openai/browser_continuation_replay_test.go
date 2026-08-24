package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type browserReplayCaptureBackend struct {
	request chatgpt.Request
}

func (b *browserReplayCaptureBackend) Stream(_ context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	b.request = in
	return emit(chatgpt.Event{Done: true})
}

type browserReplayCapabilityBackend struct {
	browserReplayCaptureBackend
	modelCalls int
	imageCalls int
}

func (b *browserReplayCapabilityBackend) Models(context.Context) ([]chatgpt.Model, error) {
	b.modelCalls++
	return []chatgpt.Model{{ID: "model-test"}}, nil
}

func (b *browserReplayCapabilityBackend) GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	b.imageCalls++
	return chatgpt.ImageGenerationResult{
		Created: 123,
		Images: []chatgpt.GeneratedImage{{
			MIMEType:   "image/png",
			DataBase64: "aW1hZ2U=",
		}},
	}, nil
}

func TestBrowserContinuationReplayPreservesOptionalBackendCapabilities(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	underlying := &browserReplayCapabilityBackend{}
	wrapped := WithBrowserContinuationReplay(underlying, store)

	catalog, ok := wrapped.(interface {
		Models(context.Context) ([]chatgpt.Model, error)
	})
	if !ok {
		t.Fatal("wrapped browser backend lost its model catalog capability")
	}
	models, err := catalog.Models(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "model-test" || underlying.modelCalls != 1 {
		t.Fatalf("models=%#v calls=%d err=%v", models, underlying.modelCalls, err)
	}

	generator, ok := wrapped.(interface {
		GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
	})
	if !ok {
		t.Fatal("wrapped browser backend lost its image generation capability")
	}
	result, err := generator.GenerateImage(context.Background(), chatgpt.ImageGenerationRequest{Prompt: "test"})
	if err != nil || len(result.Images) != 1 || result.Images[0].DataBase64 != "aW1hZ2U=" || underlying.imageCalls != 1 {
		t.Fatalf("result=%#v calls=%d err=%v", result, underlying.imageCalls, err)
	}
}

func TestBrowserContinuationReplayRestoresModelsEndpoint(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	wrapped := WithBrowserContinuationReplay(&browserReplayCapabilityBackend{}, store)
	handler := Handler{Backend: wrapped}.Routes()
	request := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestBrowserContinuationReplayDoesNotInventOptionalCapabilities(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	wrapped := WithBrowserContinuationReplay(&browserReplayCaptureBackend{}, store)
	if _, ok := wrapped.(interface {
		Models(context.Context) ([]chatgpt.Model, error)
	}); ok {
		t.Fatal("stream-only backend unexpectedly exposes a model catalog")
	}
	if _, ok := wrapped.(interface {
		GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
	}); ok {
		t.Fatal("stream-only backend unexpectedly exposes image generation")
	}
}

func TestBrowserContinuationReplayReconstructsStoredTextChain(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	first := ResponsesResponse{
		ID:     "resp_first",
		Object: "response",
		Status: "completed",
		Output: []ResponsesOutputItem{completedOutputItem("msg_first", "READY")},
	}
	firstInput := []ResponsesInputItem{{
		ID:     "input_first",
		Type:   "message",
		Role:   "user",
		Status: "completed",
		Content: []ResponsesInputContent{{
			Type: "input_text",
			Text: "Remember token memory-123.",
		}},
	}}
	if err := store.PutResponse("resp_first", "conv_first", "browser-parent-first", first, firstInput); err != nil {
		t.Fatal(err)
	}

	capture := &browserReplayCaptureBackend{}
	backend := WithBrowserContinuationReplay(capture, store)
	request := chatgpt.Request{
		Model:           "auto",
		ConversationID:  "conv_first",
		ParentMessageID: "browser-parent-first",
		Turns:           []chatgpt.Turn{{Role: "user", Text: "Return the token."}},
	}
	if err := backend.Stream(context.Background(), request, func(chatgpt.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if capture.request.ConversationID != "" || capture.request.ParentMessageID != "" {
		t.Fatalf("fragile Web continuation IDs were not cleared: %#v", capture.request)
	}
	if len(capture.request.Turns) != 3 {
		t.Fatalf("turns=%#v", capture.request.Turns)
	}
	want := []chatgpt.Turn{
		{Role: "user", Text: "Remember token memory-123."},
		{Role: "assistant", Text: "READY"},
		{Role: "user", Text: "Return the token."},
	}
	for index := range want {
		if capture.request.Turns[index] != want[index] {
			t.Fatalf("turn %d=%#v want=%#v", index, capture.request.Turns[index], want[index])
		}
	}
}

func TestBrowserContinuationReplayReconstructsMultipleResponses(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	first := ResponsesResponse{ID: "resp_first", Output: []ResponsesOutputItem{completedOutputItem("msg_first", "alpha")}}
	if err := store.PutResponse("resp_first", "conv_first", "browser-parent-first", first, []ResponsesInputItem{{Role: "user", Content: []ResponsesInputContent{{Type: "input_text", Text: "say alpha"}}}}); err != nil {
		t.Fatal(err)
	}
	second := ResponsesResponse{ID: "resp_second", PreviousResponseID: "resp_first", Output: []ResponsesOutputItem{completedOutputItem("msg_second", "beta")}}
	if err := store.PutResponse("resp_second", "conv_second", "browser-parent-second", second, []ResponsesInputItem{{Role: "user", Content: []ResponsesInputContent{{Type: "input_text", Text: "say beta"}}}}); err != nil {
		t.Fatal(err)
	}

	capture := &browserReplayCaptureBackend{}
	backend := WithBrowserContinuationReplay(capture, store)
	if err := backend.Stream(context.Background(), chatgpt.Request{
		ConversationID:  "conv_second",
		ParentMessageID: "browser-parent-second",
		Turns:           []chatgpt.Turn{{Role: "user", Text: "what came before?"}},
	}, func(chatgpt.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(capture.request.Turns) != 5 {
		t.Fatalf("turns=%#v", capture.request.Turns)
	}
	if capture.request.Turns[0].Text != "say alpha" || capture.request.Turns[1].Text != "alpha" || capture.request.Turns[2].Text != "say beta" || capture.request.Turns[3].Text != "beta" {
		t.Fatalf("chain order=%#v", capture.request.Turns)
	}
}

func TestBrowserContinuationReplayFallsBackWhenResponseWasNotStored(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put("resp_unstored", "conv_unstored", "parent_unstored"); err != nil {
		t.Fatal(err)
	}
	capture := &browserReplayCaptureBackend{}
	backend := WithBrowserContinuationReplay(capture, store)
	request := chatgpt.Request{
		ConversationID:  "conv_unstored",
		ParentMessageID: "parent_unstored",
		Turns:           []chatgpt.Turn{{Role: "user", Text: "next"}},
	}
	if err := backend.Stream(context.Background(), request, func(chatgpt.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if capture.request.ConversationID != request.ConversationID || capture.request.ParentMessageID != request.ParentMessageID {
		t.Fatalf("fallback request=%#v", capture.request)
	}
}
