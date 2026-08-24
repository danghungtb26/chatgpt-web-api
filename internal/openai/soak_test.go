package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type soakBackend struct {
	calls atomic.Int64
}

func (b *soakBackend) Stream(_ context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	call := b.calls.Add(1)
	conversationID := in.ConversationID
	if conversationID == "" {
		conversationID = fmt.Sprintf("conv-soak-%d", call)
	}
	if err := emit(chatgpt.Event{ConversationID: conversationID, AssistantMessageID: fmt.Sprintf("msg-soak-%d", call), ResolvedModel: "auto"}); err != nil {
		return err
	}
	for _, part := range []string{"hello", " ", "world"} {
		if err := emit(chatgpt.Event{Text: part}); err != nil {
			return err
		}
	}
	return emit(chatgpt.Event{Done: true})
}

func TestConcurrentStreamingSoak(t *testing.T) {
	const requests = 96
	backend := &soakBackend{}
	handler := WrapOperations(
		Handler{Backend: backend, APIKey: "soak-key"}.Routes(),
		OperationsConfig{APIKey: "soak-key", AuthConfigured: true, StartedAt: time.Now()},
	)
	server := httptest.NewServer(handler)
	defer server.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	errorsCh := make(chan error, requests)
	var wg sync.WaitGroup
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"model":"auto","messages":[{"role":"user","content":"request %d"}],"stream":true}`, i)
			req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/chat/completions", strings.NewReader(body))
			if err != nil {
				errorsCh <- err
				return
			}
			req.Header.Set("Authorization", "Bearer soak-key")
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				errorsCh <- err
				return
			}
			defer resp.Body.Close()
			data, err := io.ReadAll(resp.Body)
			if err != nil {
				errorsCh <- err
				return
			}
			if resp.StatusCode != http.StatusOK {
				errorsCh <- fmt.Errorf("request %d status=%d body=%s", i, resp.StatusCode, data)
				return
			}
			if !strings.Contains(string(data), `"content":"hello"`) || !strings.Contains(string(data), "data: [DONE]") {
				errorsCh <- fmt.Errorf("request %d malformed SSE: %s", i, data)
				return
			}
			if !strings.HasPrefix(resp.Header.Get("X-Request-ID"), "req_") {
				errorsCh <- fmt.Errorf("request %d missing request id", i)
			}
		}(i)
	}
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}
}

type blockingSoakBackend struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingSoakBackend) Stream(ctx context.Context, _ chatgpt.Request, emit func(chatgpt.Event) error) error {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
		return emit(chatgpt.Event{Text: "done", Done: true})
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestConcurrentRequestsAreNotLocallyRejected(t *testing.T) {
	backend := &blockingSoakBackend{started: make(chan struct{}, 2), release: make(chan struct{})}
	handler := WrapOperations(
		Handler{Backend: backend}.Routes(),
		OperationsConfig{AuthConfigured: true, StartedAt: time.Now()},
	)
	server := httptest.NewServer(handler)
	defer server.Close()

	body := []byte(`{"model":"auto","messages":[{"role":"user","content":"hold"}]}`)
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			resp, err := http.Post(server.URL+"/v1/chat/completions", "application/json", bytes.NewReader(body))
			if err == nil {
				defer resp.Body.Close()
				_, _ = io.Copy(io.Discard, resp.Body)
				if resp.StatusCode != http.StatusOK {
					err = fmt.Errorf("request status=%d", resp.StatusCode)
				}
			}
			done <- err
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-backend.started:
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent request did not enter backend")
		}
	}

	close(backend.release)
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestResponsesContinuationSoak(t *testing.T) {
	backend := &soakBackend{}
	server := httptest.NewServer(Handler{Backend: backend}.Routes())
	defer server.Close()

	client := &http.Client{Timeout: 5 * time.Second}
	previous := ""
	for i := 0; i < 32; i++ {
		payload := map[string]any{"model": "auto", "input": fmt.Sprintf("turn %d", i)}
		if previous != "" {
			payload["previous_response_id"] = previous
		}
		body, _ := json.Marshal(payload)
		resp, err := client.Post(server.URL+"/v1/responses", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("turn=%d status=%d body=%s", i, resp.StatusCode, data)
		}
		var decoded struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(decoded.ID, "resp_") {
			t.Fatalf("turn=%d response id=%q", i, decoded.ID)
		}
		previous = decoded.ID
	}
	if got := backend.calls.Load(); got != 32 {
		t.Fatalf("backend calls=%d", got)
	}
}
