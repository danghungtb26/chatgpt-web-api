package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type echoBackend struct{}

func (echoBackend) Stream(_ context.Context, request chatgpt.Request, emit func(chatgpt.Event) error) error {
	text := ""
	for i := len(request.Turns) - 1; i >= 0; i-- {
		if request.Turns[i].Role == "user" {
			text = request.Turns[i].Text
			break
		}
	}
	mid := len(text) / 2
	if err := emit(chatgpt.Event{Text: text[:mid], ResolvedModel: "fixture-model"}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: text[mid:]}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func TestConcurrentStreamingAndNonStreamingRequestsDoNotCrossTalk(t *testing.T) {
	const requests = 64
	handler := Handler{Backend: echoBackend{}}.Routes()

	var wait sync.WaitGroup
	errors := make(chan error, requests)
	requestIDs := make(chan string, requests)

	for index := 0; index < requests; index++ {
		index := index
		wait.Add(1)
		go func() {
			defer wait.Done()
			message := fmt.Sprintf("soak-request-%03d", index)
			stream := index%2 == 1
			body := fmt.Sprintf(`{"model":"fixture-model","messages":[{"role":"user","content":%q}],"stream":%t}`, message, stream)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				errors <- fmt.Errorf("request %d status=%d body=%s", index, w.Code, w.Body.String())
				return
			}
			requestID := w.Header().Get("X-Request-ID")
			if !strings.HasPrefix(requestID, "req_") {
				errors <- fmt.Errorf("request %d invalid request id %q", index, requestID)
				return
			}
			requestIDs <- requestID

			var output string
			if stream {
				var err error
				output, err = streamedChatText(w.Body.String())
				if err != nil {
					errors <- fmt.Errorf("request %d: %w", index, err)
					return
				}
			} else {
				var response ChatCompletionResponse
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
					errors <- fmt.Errorf("request %d decode: %w", index, err)
					return
				}
				if len(response.Choices) == 0 || response.Choices[0].Message == nil {
					errors <- fmt.Errorf("request %d missing message", index)
					return
				}
				output = response.Choices[0].Message.Content
			}
			if output != message {
				errors <- fmt.Errorf("request %d output=%q want=%q", index, output, message)
			}
		}()
	}

	wait.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}

	close(requestIDs)
	seen := make(map[string]struct{}, requests)
	for requestID := range requestIDs {
		if _, exists := seen[requestID]; exists {
			t.Errorf("duplicate request id %q", requestID)
		}
		seen[requestID] = struct{}{}
	}
	if len(seen) != requests {
		t.Fatalf("request ids=%d want=%d", len(seen), requests)
	}
}

func streamedChatText(body string) (string, error) {
	var output strings.Builder
	scanner := bufio.NewScanner(strings.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			continue
		}
		var chunk ChatCompletionResponse
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return "", fmt.Errorf("decode stream chunk: %w", err)
		}
		if len(chunk.Choices) != 0 && chunk.Choices[0].Delta != nil {
			output.WriteString(chunk.Choices[0].Delta.Content)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return output.String(), nil
}
