package chatgpt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type capturedWebAttachment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	MIMEType string `json:"mime_type"`
}

func TestStreamUploadsGatewayLocalFileIDAndUsesWebAttachmentMetadata(t *testing.T) {
	document := []byte("local gateway document bytes")
	var allocateCalls atomic.Int32
	var uploadCalls atomic.Int32
	var finalizeCalls atomic.Int32
	var pollCalls atomic.Int32
	metadata := make(chan capturedWebAttachment, 1)

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/backend-api/files":
			allocateCalls.Add(1)
			var request struct {
				FileName string `json:"file_name"`
				FileSize int64  `json:"file_size"`
				UseCase  string `json:"use_case"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode allocation request: %v", err)
			}
			if request.FileName != "context.txt" || request.FileSize != int64(len(document)) || request.UseCase != "multimodal" {
				t.Errorf("allocation request = %#v", request)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"file_id":"web-file-1","upload_url":`+mustTestJSONString(t, server.URL+"/blob")+`}`)

		case r.Method == http.MethodPut && r.URL.Path == "/blob":
			uploadCalls.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read uploaded bytes: %v", err)
			}
			if string(body) != string(document) {
				t.Errorf("uploaded bytes = %q", body)
			}
			if got := r.Header.Get("x-ms-blob-type"); got != "BlockBlob" {
				t.Errorf("x-ms-blob-type = %q", got)
			}
			w.WriteHeader(http.StatusCreated)

		case r.Method == http.MethodPost && r.URL.Path == "/backend-api/files/web-file-1/uploaded":
			finalizeCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"success"}`)

		case r.Method == http.MethodGet && r.URL.Path == "/backend-api/files/web-file-1":
			pollCalls.Add(1)
			http.Error(w, "success must not poll", http.StatusInternalServerError)

		case r.Method == http.MethodPost && r.URL.Path == "/backend-api/f/conversation":
			var payload struct {
				Messages []struct {
					Metadata struct {
						Attachments []capturedWebAttachment `json:"attachments"`
					} `json:"metadata"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Errorf("decode conversation payload: %v", err)
			}
			if len(payload.Messages) == 0 || len(payload.Messages[len(payload.Messages)-1].Metadata.Attachments) != 1 {
				t.Errorf("conversation attachment metadata = %#v", payload.Messages)
			} else {
				metadata <- payload.Messages[len(payload.Messages)-1].Metadata.Attachments[0]
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"message\":{\"id\":\"assistant-1\",\"author\":{\"role\":\"assistant\"},\"recipient\":\"all\",\"content\":{\"content_type\":\"text\",\"parts\":[\"ok\"]},\"metadata\":{\"model_slug\":\"auto\"}},\"conversation_id\":\"conversation-1\"}\n\ndata: [DONE]\n\n")

		default:
			http.Error(w, "unexpected route", http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL, AccessToken: "test-token", Timeout: 2 * time.Second})
	var answer strings.Builder
	err := client.Stream(context.Background(), Request{
		Model: "auto",
		Turns: []Turn{{Role: "user", Text: "read the file"}},
		Attachments: []Attachment{{
			Name:       "context.txt",
			MIMEType:   "text/plain",
			DataBase64: base64.StdEncoding.EncodeToString(document),
			FileID:     "file_gateway_local_123",
			SizeBytes:  int64(len(document)),
		}},
	}, func(event Event) error {
		answer.WriteString(event.Text)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if answer.String() != "ok" {
		t.Fatalf("answer = %q", answer.String())
	}

	got := <-metadata
	if got.ID != "web-file-1" || got.ID == "file_gateway_local_123" {
		t.Errorf("attachment id = %q", got.ID)
	}
	if got.Name != "context.txt" || got.MIMEType != "text/plain" || got.Size != int64(len(document)) {
		t.Errorf("attachment metadata = %#v", got)
	}
	if allocateCalls.Load() != 1 || uploadCalls.Load() != 1 || finalizeCalls.Load() != 1 {
		t.Errorf("upload calls allocate=%d put=%d finalize=%d", allocateCalls.Load(), uploadCalls.Load(), finalizeCalls.Load())
	}
	if pollCalls.Load() != 0 {
		t.Errorf("success finalize polled %d times", pollCalls.Load())
	}
}

func TestPrepareDocumentAttachmentsAcceptsSizedWebReference(t *testing.T) {
	client := &Client{}
	documents, err := client.prepareDocumentAttachments(context.Background(), []Attachment{{
		Name:      "existing.txt",
		MIMEType:  "text/plain",
		FileID:    "web-file-existing",
		SizeBytes: 42,
	}})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if len(documents) != 1 || documents[0].fileID != "web-file-existing" || documents[0].size != 42 {
		t.Fatalf("documents = %#v", documents)
	}
}

func TestPrepareDocumentAttachmentsRejectsZeroSizeWebReference(t *testing.T) {
	client := &Client{}
	_, err := client.prepareDocumentAttachments(context.Background(), []Attachment{{
		Name:     "existing.txt",
		MIMEType: "text/plain",
		FileID:   "web-file-existing",
	}})
	if err == nil || !strings.Contains(err.Error(), "trusted non-zero size") {
		t.Fatalf("error = %v", err)
	}
}

func TestUploadDocumentPollsOnlyWhenFinalizeIsProcessing(t *testing.T) {
	var pollCalls atomic.Int32
	client, closeServer := uploadStatusTestClient(t, `{"status":"processing"}`, func(w http.ResponseWriter, _ *http.Request) {
		pollCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"processed"}`)
	})
	defer closeServer()

	fileID, err := client.UploadDocument(context.Background(), "context.txt", []byte("document"))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if fileID != "web-file-status" || pollCalls.Load() != 1 {
		t.Fatalf("fileID=%q poll calls=%d", fileID, pollCalls.Load())
	}
}

func TestUploadDocumentRejectsFailedFinalizeStatus(t *testing.T) {
	client, closeServer := uploadStatusTestClient(t, `{"status":"failed"}`, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "failed status must not poll", http.StatusInternalServerError)
	})
	defer closeServer()

	_, err := client.UploadDocument(context.Background(), "context.txt", []byte("document"))
	if err == nil || !strings.Contains(err.Error(), `entered "failed" status`) {
		t.Fatalf("error = %v", err)
	}
}

func uploadStatusTestClient(t *testing.T, finalizeBody string, poll http.HandlerFunc) (*Client, func()) {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/backend-api/files":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"file_id":"web-file-status","upload_url":`+mustTestJSONString(t, server.URL+"/blob")+`}`)
		case r.Method == http.MethodPut && r.URL.Path == "/blob":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPost && r.URL.Path == "/backend-api/files/web-file-status/uploaded":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, finalizeBody)
		case r.Method == http.MethodGet && r.URL.Path == "/backend-api/files/web-file-status":
			poll(w, r)
		default:
			http.Error(w, "unexpected route", http.StatusNotFound)
		}
	}))
	client := New(Config{BaseURL: server.URL, AccessToken: "test-token", Timeout: 2 * time.Second})
	return client, server.Close
}

func mustTestJSONString(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal test string: %v", err)
	}
	return string(encoded)
}
