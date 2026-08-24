package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

func TestFileStorePersistsContentAndDeletes(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.Put("notes.txt", "user_data", "text/plain", []byte("FILE_OK"))
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	object, content, ok, err := reopened.Content(created.ID)
	if err != nil || !ok || object.Filename != "notes.txt" || string(content) != "FILE_OK" {
		t.Fatalf("object=%+v content=%q ok=%v err=%v", object, content, ok, err)
	}
	if files, err := reopened.List(); err != nil || len(files) != 1 {
		t.Fatalf("files=%+v err=%v", files, err)
	}
	if deleted, err := reopened.Delete(created.ID); err != nil || !deleted {
		t.Fatalf("deleted=%v err=%v", deleted, err)
	}
	if _, _, ok, err := reopened.Content(created.ID); err != nil || ok {
		t.Fatalf("deleted content ok=%v err=%v", ok, err)
	}
}

func TestFilesHTTPCRUDAndResponsesInputFile(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &fileCaptureBackend{}
	h := Handler{Backend: backend, Files: store}.Routes()

	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	if err := writer.WriteField("purpose", "user_data"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, "The file token is FILE_INPUT_OK.")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/files", &upload)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("X-GPTWeb-Storage") != "local" {
		t.Fatalf("upload status=%d body=%s", w.Code, w.Body.String())
	}
	var created FileObject
	decodeJSONTest(t, w.Body.Bytes(), &created)

	for _, path := range []string{"/v1/files", "/v1/files/" + created.ID, "/v1/files/" + created.ID + "/content"} {
		result := httptest.NewRecorder()
		h.ServeHTTP(result, httptest.NewRequest(http.MethodGet, path, nil))
		if result.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, result.Code, result.Body.String())
		}
	}

	responseBody := `{"model":"auto","input":[{"type":"input_file","file_id":"` + created.ID + `"},{"role":"user","content":[{"type":"input_text","text":"read the file"}]}],"store":false}`
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(responseBody)))
	if response.Code != http.StatusOK {
		t.Fatalf("response status=%d body=%s", response.Code, response.Body.String())
	}
	if len(backend.request.Attachments) != 1 || backend.request.Attachments[0].FileID != created.ID || backend.request.Attachments[0].MIMEType != "text/plain" {
		t.Fatalf("attachments=%+v", backend.request.Attachments)
	}

	deleted := httptest.NewRecorder()
	h.ServeHTTP(deleted, httptest.NewRequest(http.MethodDelete, "/v1/files/"+created.ID, nil))
	if deleted.Code != http.StatusOK || !strings.Contains(deleted.Body.String(), `"deleted":true`) {
		t.Fatalf("delete status=%d body=%s", deleted.Code, deleted.Body.String())
	}
}

type fileCaptureBackend struct{ request chatgpt.Request }

func (b *fileCaptureBackend) Stream(_ context.Context, request chatgpt.Request, emit func(chatgpt.Event) error) error {
	b.request = request
	if err := emit(chatgpt.Event{Text: "fixture response", ConversationID: "conv-file", AssistantMessageID: "msg-file"}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func decodeJSONTest(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatal(err)
	}
}
