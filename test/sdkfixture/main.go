package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
	gateway "github.com/5yu4n/gptweb2api/internal/openai"
)

const (
	fixtureAPIKey  = "sdk-fixture-key"
	exactPrefix    = "Reply with exactly this token and nothing else: "
	rememberPrefix = "Remember this token for the next message: "
	rememberSuffix = ". Reply with exactly READY."
	recallPrompt   = "Return only the token I asked you to remember."
)

type fixtureBackend struct {
	mu     sync.Mutex
	memory map[string]string
}

func (*fixtureBackend) Models(context.Context) ([]chatgpt.Model, error) {
	return []chatgpt.Model{{ID: "fixture-model", Name: "Fixture Model"}}, nil
}

func (*fixtureBackend) GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	return chatgpt.ImageGenerationResult{
		Created: 123,
		Images:  []chatgpt.GeneratedImage{{MIMEType: "image/png", DataBase64: "iVBORw0KGgo="}},
	}, nil
}

func (b *fixtureBackend) Stream(_ context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	prompt := lastUserText(in.Turns)
	conversationID := strings.TrimSpace(in.ConversationID)
	rememberedToken := parseRememberToken(prompt)
	if conversationID == "" {
		conversationID = "fixture-conversation"
		if rememberedToken != "" {
			conversationID += "-" + rememberedToken
		}
	}

	output := "fixture response"
	switch {
	case strings.HasPrefix(prompt, exactPrefix):
		output = strings.TrimSpace(strings.TrimPrefix(prompt, exactPrefix))
	case rememberedToken != "":
		b.mu.Lock()
		b.memory[conversationID] = rememberedToken
		b.mu.Unlock()
		output = "READY"
	case prompt == recallPrompt && strings.TrimSpace(in.ConversationID) != "":
		b.mu.Lock()
		output = b.memory[conversationID]
		b.mu.Unlock()
		if output == "" {
			output = "MEMORY_NOT_FOUND"
		}
	}

	if err := emit(chatgpt.Event{
		ConversationID:     conversationID,
		AssistantMessageID: "fixture-assistant-message",
		ResolvedModel:      "fixture-model",
	}); err != nil {
		return err
	}
	mid := len(output) / 2
	if err := emit(chatgpt.Event{Text: output[:mid]}); err != nil {
		return err
	}
	if err := emit(chatgpt.Event{Text: output[mid:]}); err != nil {
		return err
	}
	return emit(chatgpt.Event{Done: true})
}

func lastUserText(turns []chatgpt.Turn) string {
	for index := len(turns) - 1; index >= 0; index-- {
		if turns[index].Role == "user" {
			return strings.TrimSpace(turns[index].Text)
		}
	}
	return ""
}

func parseRememberToken(prompt string) string {
	if !strings.HasPrefix(prompt, rememberPrefix) || !strings.HasSuffix(prompt, rememberSuffix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(prompt, rememberPrefix), rememberSuffix))
}

func main() {
	listen := strings.TrimSpace(os.Getenv("SDK_FIXTURE_LISTEN"))
	if listen == "" {
		listen = "127.0.0.1:18788"
	}
	backend := &fixtureBackend{memory: make(map[string]string)}
	fileStorePath := strings.TrimSpace(os.Getenv("SDK_FIXTURE_FILE_STORE"))
	if fileStorePath == "" {
		fileStorePath = filepath.Join(os.TempDir(), "gptweb2api-sdkfixture-files")
	}
	if err := os.RemoveAll(fileStorePath); err != nil {
		log.Fatal(err)
	}
	fileStore, err := gateway.NewFileStore(fileStorePath)
	if err != nil {
		log.Fatal(err)
	}
	api := gateway.Handler{Backend: backend, APIKey: fixtureAPIKey, Files: fileStore}
	handler := gateway.WrapOperations(api.Routes(), gateway.OperationsConfig{
		APIKey:         fixtureAPIKey,
		AuthConfigured: true,
		StartedAt:      time.Now(),
	})
	server := &http.Server{
		Addr:              listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("SDK fixture listening on %s", listen)
	log.Fatal(server.ListenAndServe())
}
