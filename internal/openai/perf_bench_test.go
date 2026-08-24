package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type benchStreamBackend struct {
	n      int
	token  string
	header bool
}

func (b *benchStreamBackend) Stream(_ context.Context, _ chatgpt.Request, emit func(chatgpt.Event) error) error {
	if b.header {
		if err := emit(chatgpt.Event{ConversationID: "conv-bench", AssistantMessageID: "msg-bench", ResolvedModel: "gpt-bench"}); err != nil {
			return err
		}
	}
	for i := 0; i < b.n; i++ {
		if err := emit(chatgpt.Event{Text: b.token}); err != nil {
			return err
		}
	}
	return emit(chatgpt.Event{Done: true})
}

func benchRequest(b *testing.B, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer k")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	return nil
}

func BenchmarkHandlerChatCompletionsNonStreaming(b *testing.B) {
	h := Handler{Backend: &benchStreamBackend{n: 500, token: "word ", header: true}, APIKey: "k"}.Routes()
	benchRequest(b, h, http.MethodPost, "/v1/chat/completions", `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)
}

func BenchmarkHandlerChatCompletionsStreaming(b *testing.B) {
	h := Handler{Backend: &benchStreamBackend{n: 500, token: "word ", header: true}, APIKey: "k"}.Routes()
	benchRequest(b, h, http.MethodPost, "/v1/chat/completions", `{"model":"auto","messages":[{"role":"user","content":"hi"}],"stream":true}`)
}

func BenchmarkHandlerResponsesNonStreamingStored(b *testing.B) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		b.Fatal(err)
	}
	h := Handler{Backend: &benchStreamBackend{n: 500, token: "word ", header: true}, APIKey: "k", ResponseContinuations: store}.Routes()
	benchRequest(b, h, http.MethodPost, "/v1/responses", `{"model":"auto","input":"hi","store":true}`)
}

func BenchmarkHandlerResponsesStreaming(b *testing.B) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		b.Fatal(err)
	}
	h := Handler{Backend: &benchStreamBackend{n: 500, token: "word ", header: true}, APIKey: "k", ResponseContinuations: store}.Routes()
	benchRequest(b, h, http.MethodPost, "/v1/responses", `{"model":"auto","input":"hi","stream":true,"store":true}`)
}

func BenchmarkHandlerModelsList(b *testing.B) {
	h := Handler{Backend: catalogBackend{models: []chatgpt.Model{{ID: "gpt-5-6-pro", Name: "GPT-5.6 Pro"}}}, APIKey: "k"}.Routes()
	benchRequest(b, h, http.MethodGet, "/v1/models", "")
}

// Disk-backed store benchmarks: these include the WAL append + fsync cost that
// every stored response pays on the request path.
func BenchmarkResponseStorePutDisk(b *testing.B) {
	path := filepath.Join(b.TempDir(), "state.json")
	s, err := NewResponseContinuationStore(path)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	response := ResponsesResponse{ID: "resp", Status: "completed"}
	inputItems := []ResponsesInputItem{{ID: "item-1", Role: "user", Content: []ResponsesInputContent{{Type: "input_text", Text: strings.Repeat("x", 512)}}}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := s.PutResponse("resp-"+strings.Repeat("a", 8), "conv", "parent", response, inputItems); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkResponseStorePutMemory(b *testing.B) {
	s, err := NewResponseContinuationStore("")
	if err != nil {
		b.Fatal(err)
	}
	response := ResponsesResponse{ID: "resp", Status: "completed"}
	inputItems := []ResponsesInputItem{{ID: "item-1", Role: "user", Content: []ResponsesInputContent{{Type: "input_text", Text: strings.Repeat("x", 512)}}}}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := s.PutResponse("resp-"+strings.Repeat("a", 8), "conv", "parent", response, inputItems); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkResponseStoreGetHit(b *testing.B) {
	s, err := NewResponseContinuationStore("")
	if err != nil {
		b.Fatal(err)
	}
	if err := s.Put("resp-1", "conv", "parent"); err != nil {
		b.Fatal(err)
	}
	// Fill toward the bound so pruneLocked's full-map scan is visible.
	for i := 0; i < 4000; i++ {
		_ = s.Put("fill-"+string(rune('a'+i%26))+string(rune('0'+i/26%26)), "conv", "parent")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := s.Get("resp-1"); !ok {
			b.Fatal("miss")
		}
	}
}

func BenchmarkLocalFileStoreRoundTripSmall(b *testing.B) {
	fs, err := NewFileStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	payload := strings.Repeat("a", 4096)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		file, err := fs.Put("bench.txt", "user_data", "text/plain", []byte(payload))
		if err != nil {
			b.Fatal(err)
		}
		object, data, ok, err := fs.Content(file.ID)
		if err != nil || !ok {
			b.Fatalf("content ok=%v err=%v", ok, err)
		}
		if len(data) != len(payload) {
			b.Fatalf("len=%d", len(data))
		}
		if _, err := fs.Delete(object.ID); err != nil {
			b.Fatal(err)
		}
	}
}
