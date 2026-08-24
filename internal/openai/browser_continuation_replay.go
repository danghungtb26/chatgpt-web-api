package openai

import (
	"context"
	"strings"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type browserReplayModelCatalog interface {
	Models(context.Context) ([]chatgpt.Model, error)
}

type browserReplayImageGenerator interface {
	GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
}

// browserContinuationReplayBackend reconstructs stored Responses history for
// the browser relay instead of relying on a history-disabled Web conversation
// to remain reloadable at /c/{conversation_id}.
type browserContinuationReplayBackend struct {
	backend Backend
	store   *ResponseContinuationStore
}

type browserContinuationReplayCatalogBackend struct {
	*browserContinuationReplayBackend
	catalog browserReplayModelCatalog
}

type browserContinuationReplayImageBackend struct {
	*browserContinuationReplayBackend
	generator browserReplayImageGenerator
}

type browserContinuationReplayCatalogImageBackend struct {
	*browserContinuationReplayBackend
	catalog   browserReplayModelCatalog
	generator browserReplayImageGenerator
}

func (b *browserContinuationReplayCatalogBackend) Models(ctx context.Context) ([]chatgpt.Model, error) {
	return b.catalog.Models(ctx)
}

func (b *browserContinuationReplayImageBackend) GenerateImage(ctx context.Context, in chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	return b.generator.GenerateImage(ctx, in)
}

func (b *browserContinuationReplayCatalogImageBackend) Models(ctx context.Context) ([]chatgpt.Model, error) {
	return b.catalog.Models(ctx)
}

func (b *browserContinuationReplayCatalogImageBackend) GenerateImage(ctx context.Context, in chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error) {
	return b.generator.GenerateImage(ctx, in)
}

// WithBrowserContinuationReplay preserves ordinary backend behavior and its
// optional model-catalog/image-generation capabilities. When
// previous_response_id resolves to a stored text-only Responses chain, it sends
// that chain as fresh turns and clears the fragile Web continuation IDs.
func WithBrowserContinuationReplay(backend Backend, store *ResponseContinuationStore) Backend {
	if backend == nil || store == nil {
		return backend
	}
	core := &browserContinuationReplayBackend{backend: backend, store: store}
	catalog, hasCatalog := backend.(browserReplayModelCatalog)
	generator, hasGenerator := backend.(browserReplayImageGenerator)
	switch {
	case hasCatalog && hasGenerator:
		return &browserContinuationReplayCatalogImageBackend{
			browserContinuationReplayBackend: core,
			catalog:                          catalog,
			generator:                        generator,
		}
	case hasCatalog:
		return &browserContinuationReplayCatalogBackend{
			browserContinuationReplayBackend: core,
			catalog:                          catalog,
		}
	case hasGenerator:
		return &browserContinuationReplayImageBackend{
			browserContinuationReplayBackend: core,
			generator:                        generator,
		}
	default:
		return core
	}
}

func (b *browserContinuationReplayBackend) Stream(ctx context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error {
	if strings.TrimSpace(in.ParentMessageID) == "" {
		return b.backend.Stream(ctx, in, emit)
	}
	priorTurns, ok := b.replayTurns(in.ParentMessageID)
	if !ok {
		// store=false and attachment-bearing chains still use the existing Web
		// continuation path rather than silently dropping unsupported context.
		return b.backend.Stream(ctx, in, emit)
	}
	replay := in
	replay.Turns = append(priorTurns, in.Turns...)
	replay.ConversationID = ""
	replay.ParentMessageID = ""
	return b.backend.Stream(ctx, replay, emit)
}

func (b *browserContinuationReplayBackend) replayTurns(parentMessageID string) ([]chatgpt.Turn, bool) {
	chain, ok := b.lookupChain(parentMessageID)
	if !ok {
		return nil, false
	}
	turns := make([]chatgpt.Turn, 0, len(chain)*2)
	for _, item := range chain {
		inputTurns, ok := replayInputTurns(item.InputItems)
		if !ok {
			return nil, false
		}
		turns = append(turns, inputTurns...)
		text := storedResponseText(*item.Response)
		if strings.TrimSpace(text) == "" {
			return nil, false
		}
		turns = append(turns, chatgpt.Turn{Role: "assistant", Text: text})
	}
	return turns, true
}

func (b *browserContinuationReplayBackend) lookupChain(parentMessageID string) ([]responseContinuation, bool) {
	parentMessageID = strings.TrimSpace(parentMessageID)
	if parentMessageID == "" {
		return nil, false
	}

	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.pruneLocked(time.Now())

	responseID := ""
	for id, item := range b.store.items {
		if item.ParentMessageID == parentMessageID && item.Response != nil {
			responseID = id
			break
		}
	}
	if responseID == "" {
		return nil, false
	}

	seen := make(map[string]struct{})
	reverse := make([]responseContinuation, 0, 4)
	for responseID != "" {
		if _, duplicate := seen[responseID]; duplicate || len(reverse) >= responseContinuationMax {
			return nil, false
		}
		seen[responseID] = struct{}{}
		item, ok := b.store.items[responseID]
		if !ok || item.Response == nil {
			return nil, false
		}
		responseCopy := *item.Response
		item.Response = &responseCopy
		item.InputItems = append([]ResponsesInputItem(nil), item.InputItems...)
		reverse = append(reverse, item)
		responseID = strings.TrimSpace(responseCopy.PreviousResponseID)
	}

	chain := make([]responseContinuation, len(reverse))
	for index := range reverse {
		chain[len(reverse)-1-index] = reverse[index]
	}
	return chain, true
}

func replayInputTurns(items []ResponsesInputItem) ([]chatgpt.Turn, bool) {
	turns := make([]chatgpt.Turn, 0, len(items))
	for _, item := range items {
		role := strings.TrimSpace(item.Role)
		if role == "developer" {
			role = "system"
		}
		switch role {
		case "system", "user", "assistant":
		default:
			return nil, false
		}

		textParts := make([]string, 0, len(item.Content))
		for _, content := range item.Content {
			if content.Type != "input_text" {
				return nil, false
			}
			if text := strings.TrimSpace(content.Text); text != "" {
				textParts = append(textParts, text)
			}
		}
		if len(textParts) == 0 {
			return nil, false
		}
		turns = append(turns, chatgpt.Turn{Role: role, Text: strings.Join(textParts, "\n")})
	}
	return turns, len(turns) != 0
}

func storedResponseText(response ResponsesResponse) string {
	var text strings.Builder
	for _, output := range response.Output {
		if output.Type != "" && output.Type != "message" {
			continue
		}
		for _, content := range output.Content {
			if content.Type == "output_text" {
				text.WriteString(content.Text)
			}
		}
	}
	return text.String()
}
