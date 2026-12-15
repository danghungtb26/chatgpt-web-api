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
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type expandedCaptureBackend struct {
	request chatgpt.Request
}

func (b *expandedCaptureBackend) Stream(_ context.Context, request chatgpt.Request, emit func(chatgpt.Event) error) error {
	b.request = request
	if err := emit(chatgpt.Event{Text: "expanded answer", ConversationID: "conversation-upstream", AssistantMessageID: "assistant-upstream"}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

type variationBackend struct{ fakeBackend }

func (variationBackend) GenerateImage(_ context.Context, request chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	if len(request.Attachments) != 1 || request.N != 1 || !strings.Contains(request.Prompt, "variation") {
		return chatgpt.ImageGenerationResult{}, fmt.Errorf("unexpected variation request: %+v", request)
	}
	return chatgpt.ImageGenerationResult{Created: 99, Images: []chatgpt.GeneratedImage{{MIMEType: "image/png", DataBase64: "iVBORw0KGgo="}}}, nil
}

func TestVisionAnalyzeMultipart(t *testing.T) {
	backend := &expandedCaptureBackend{}
	h := Handler{Backend: backend}.Routes()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("prompt", "what is shown?"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("image", "discord.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82})
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/vision/analyze", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "expanded answer") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if len(backend.request.Attachments) != 1 || backend.request.Turns[0].Text != "what is shown?" {
		t.Fatalf("backend request=%#v", backend.request)
	}
}

func TestImageVariationMultipart(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("image", "source.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte{137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82})
	_ = writer.Close()
	request := httptest.NewRequest(http.MethodPost, "/v1/images/variations", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	recorder := httptest.NewRecorder()
	Handler{Backend: variationBackend{}}.Routes().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "iVBORw0KGgo=") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestStoredChatCompletionLifecycle(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Backend: fakeBackend{}, Local: store}.Routes()
	create := httptest.NewRecorder()
	h.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"hi"}],"store":true,"metadata":{"bot":"discord"}}`)))
	if create.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", create.Code, create.Body.String())
	}
	var completion ChatCompletionResponse
	if err := json.Unmarshal(create.Body.Bytes(), &completion); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/v1/chat/completions", "/v1/chat/completions/" + completion.ID, "/v1/chat/completions/" + completion.ID + "/messages"} {
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, recorder.Code, recorder.Body.String())
		}
	}
	update := httptest.NewRecorder()
	h.ServeHTTP(update, httptest.NewRequest(http.MethodPost, "/v1/chat/completions/"+completion.ID, strings.NewReader(`{"metadata":{"archived":"true"}}`)))
	if update.Code != http.StatusOK || !strings.Contains(update.Body.String(), "archived") {
		t.Fatalf("update status=%d body=%s", update.Code, update.Body.String())
	}
	deleted := httptest.NewRecorder()
	h.ServeHTTP(deleted, httptest.NewRequest(http.MethodDelete, "/v1/chat/completions/"+completion.ID, nil))
	if deleted.Code != http.StatusOK || !strings.Contains(deleted.Body.String(), `"deleted":true`) {
		t.Fatalf("delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

func TestConversationItemsAndResponsesIntegration(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &expandedCaptureBackend{}
	h := Handler{Backend: backend, Local: store}.Routes()
	created := httptest.NewRecorder()
	h.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/v1/conversations", strings.NewReader(`{"metadata":{"channel":"1"},"items":[{"type":"message","role":"system","content":"be concise"}]}`)))
	if created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	var conversation Conversation
	if err := json.Unmarshal(created.Body.Bytes(), &conversation); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	body := fmt.Sprintf(`{"model":"auto","conversation":"%s","input":"question"}`, conversation.ID)
	h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)))
	if response.Code != http.StatusOK {
		t.Fatalf("response status=%d body=%s", response.Code, response.Body.String())
	}
	if len(backend.request.Turns) != 2 || backend.request.Turns[0].Role != "system" || backend.request.Turns[1].Text != "question" {
		t.Fatalf("turns=%#v", backend.request.Turns)
	}
	items := httptest.NewRecorder()
	h.ServeHTTP(items, httptest.NewRequest(http.MethodGet, "/v1/conversations/"+conversation.ID+"/items?order=asc", nil))
	if items.Code != http.StatusOK || !strings.Contains(items.Body.String(), "expanded answer") {
		t.Fatalf("items status=%d body=%s", items.Code, items.Body.String())
	}
}

func TestChatHubConversationUsesPersistentWebHistory(t *testing.T) {
	store, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &expandedCaptureBackend{}
	h := Handler{Backend: backend, Local: store}.Routes()
	created := httptest.NewRecorder()
	h.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/v1/conversations", strings.NewReader(`{"metadata":{"chathub_binding":"test","chathub_scope":"g-p-project"}}`)))
	var conversation Conversation
	if created.Code != http.StatusOK {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	if err := json.Unmarshal(created.Body.Bytes(), &conversation); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		response := httptest.NewRecorder()
		body := fmt.Sprintf(`{"model":"auto","conversation":%q,"input":"question"}`, conversation.ID)
		h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)))
		if response.Code != http.StatusOK {
			t.Fatalf("response: %d %s", response.Code, response.Body.String())
		}
		if backend.request.HistoryDisabled == nil || *backend.request.HistoryDisabled {
			t.Fatal("ChatHub history should be enabled")
		}
		if backend.request.ProjectID != "g-p-project" {
			t.Fatalf("missing project: %#v", backend.request)
		}
		if i == 1 && (backend.request.ConversationID != "conversation-upstream" || backend.request.ParentMessageID != "assistant-upstream") {
			t.Fatalf("missing Web continuation: %#v", backend.request)
		}
	}
}

func TestUploadLifecycleStreamsIntoFile(t *testing.T) {
	root := t.TempDir()
	store, _ := NewLocalStore(root + "/api")
	files, _ := NewFileStore(root + "/files")
	h := Handler{Backend: fakeBackend{}, Local: store, Files: files}.Routes()
	created := httptest.NewRecorder()
	h.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/v1/uploads", strings.NewReader(`{"bytes":6,"filename":"hello.txt","mime_type":"text/plain","purpose":"user_data"}`)))
	if created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	var upload Upload
	_ = json.Unmarshal(created.Body.Bytes(), &upload)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("data", "part.bin")
	_, _ = part.Write([]byte("hello!"))
	_ = writer.Close()
	partRequest := httptest.NewRequest(http.MethodPost, "/v1/uploads/"+upload.ID+"/parts", &body)
	partRequest.Header.Set("Content-Type", writer.FormDataContentType())
	partRecorder := httptest.NewRecorder()
	h.ServeHTTP(partRecorder, partRequest)
	if partRecorder.Code != http.StatusOK {
		t.Fatalf("part status=%d body=%s", partRecorder.Code, partRecorder.Body.String())
	}
	var uploadedPart uploadPartRecord
	_ = json.Unmarshal(partRecorder.Body.Bytes(), &uploadedPart)
	complete := httptest.NewRecorder()
	h.ServeHTTP(complete, httptest.NewRequest(http.MethodPost, "/v1/uploads/"+upload.ID+"/complete", strings.NewReader(fmt.Sprintf(`{"part_ids":[%q]}`, uploadedPart.ID))))
	if complete.Code != http.StatusOK {
		t.Fatalf("complete status=%d body=%s", complete.Code, complete.Body.String())
	}
	var completed Upload
	_ = json.Unmarshal(complete.Body.Bytes(), &completed)
	if completed.File == nil {
		t.Fatalf("completed upload=%#v", completed)
	}
	_, content, ok, err := files.Content(completed.File.ID)
	if err != nil || !ok || string(content) != "hello!" {
		t.Fatalf("content=%q ok=%v err=%v", content, ok, err)
	}
}

func TestBatchExecutesJSONLSequentially(t *testing.T) {
	root := t.TempDir()
	store, _ := NewLocalStore(root + "/api")
	files, _ := NewFileStore(root + "/files")
	line := `{"custom_id":"one","method":"POST","url":"/v1/completions","body":{"model":"auto","prompt":"hello"}}` + "\n"
	input, err := files.Put("batch.jsonl", "batch", "application/jsonl", []byte(line))
	if err != nil {
		t.Fatal(err)
	}
	handler := Handler{Backend: fakeBackend{}, Local: store, Files: files}
	created := httptest.NewRecorder()
	handler.Routes().ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/v1/batches", strings.NewReader(fmt.Sprintf(`{"input_file_id":%q,"endpoint":"/v1/completions","completion_window":"24h"}`, input.ID))))
	if created.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", created.Code, created.Body.String())
	}
	var batch Batch
	_ = json.Unmarshal(created.Body.Bytes(), &batch)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var current Batch
		if ok, _ := store.Read(batchesNamespace, batch.ID, &current); ok && current.Status == "completed" {
			if current.OutputFileID == nil || current.RequestCounts.Completed != 1 {
				t.Fatalf("completed batch=%#v", current)
			}
			return
		} else if current.Status == "failed" {
			t.Fatalf("failed batch=%#v", current)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("batch did not complete")
}
