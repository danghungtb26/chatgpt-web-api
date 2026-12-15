package openai

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

type Backend interface {
	Stream(ctx context.Context, in chatgpt.Request, emit func(chatgpt.Event) error) error
}
type Handler struct {
	Backend         Backend
	ProjectProvider interface {
		Projects(context.Context) ([]chatgpt.Project, error)
	}
	APIKey                string
	ResponseContinuations *ResponseContinuationStore
	Files                 *FileStore
	Local                 *LocalStore
}

func (h Handler) responseContinuationStore() *ResponseContinuationStore {
	if h.ResponseContinuations != nil {
		return h.ResponseContinuations
	}
	return responseContinuations
}

func (h Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.health)
	mux.HandleFunc("GET /v1/models", h.auth(h.models))
	mux.HandleFunc("GET /v1/chatgpt/projects", h.auth(h.chatGPTProjects))
	mux.HandleFunc("GET /v1/models/{model}", h.auth(h.model))
	mux.HandleFunc("POST /v1/completions", h.auth(h.completions))
	mux.HandleFunc("POST /v1/chat/completions", h.auth(h.chatCompletions))
	mux.HandleFunc("GET /v1/chat/completions", h.auth(h.listStoredChatCompletions))
	mux.HandleFunc("GET /v1/chat/completions/{completion_id}", h.auth(h.retrieveStoredChatCompletion))
	mux.HandleFunc("POST /v1/chat/completions/{completion_id}", h.auth(h.updateStoredChatCompletion))
	mux.HandleFunc("DELETE /v1/chat/completions/{completion_id}", h.auth(h.deleteStoredChatCompletion))
	mux.HandleFunc("GET /v1/chat/completions/{completion_id}/messages", h.auth(h.listStoredChatMessages))
	mux.HandleFunc("POST /v1/vision/analyze", h.auth(h.visionAnalyze))
	mux.HandleFunc("POST /v1/images/generations", h.auth(h.imageGenerations))
	mux.HandleFunc("POST /v1/images/edits", h.auth(h.imageEdits))
	mux.HandleFunc("POST /v1/images/variations", h.auth(h.imageVariations))
	mux.HandleFunc("POST /v1/files", h.auth(h.createFile))
	mux.HandleFunc("GET /v1/files", h.auth(h.listFiles))
	mux.HandleFunc("GET /v1/files/{file_id}", h.auth(h.retrieveFile))
	mux.HandleFunc("DELETE /v1/files/{file_id}", h.auth(h.deleteFile))
	mux.HandleFunc("GET /v1/files/{file_id}/content", h.auth(h.fileContent))
	mux.HandleFunc("POST /v1/responses", h.auth(h.responses))
	mux.HandleFunc("GET /v1/responses/{response_id}", h.auth(h.retrieveResponse))
	mux.HandleFunc("DELETE /v1/responses/{response_id}", h.auth(h.deleteResponse))
	mux.HandleFunc("GET /v1/responses/{response_id}/input_items", h.auth(h.listResponseInputItems))
	mux.HandleFunc("GET /v1/responses/{response_id}/input_items/{input_item_id}", h.auth(h.retrieveResponseInputItem))
	mux.HandleFunc("POST /v1/conversations", h.auth(h.createConversation))
	mux.HandleFunc("GET /v1/conversations/{conversation_id}", h.auth(h.retrieveConversation))
	mux.HandleFunc("POST /v1/conversations/{conversation_id}", h.auth(h.updateConversation))
	mux.HandleFunc("DELETE /v1/conversations/{conversation_id}", h.auth(h.deleteConversation))
	mux.HandleFunc("GET /v1/conversations/{conversation_id}/items", h.auth(h.listConversationItems))
	mux.HandleFunc("POST /v1/conversations/{conversation_id}/items", h.auth(h.createConversationItems))
	mux.HandleFunc("GET /v1/conversations/{conversation_id}/items/{item_id}", h.auth(h.retrieveConversationItem))
	mux.HandleFunc("DELETE /v1/conversations/{conversation_id}/items/{item_id}", h.auth(h.deleteConversationItem))
	mux.HandleFunc("POST /v1/uploads", h.auth(h.createUpload))
	mux.HandleFunc("POST /v1/uploads/{upload_id}/parts", h.auth(h.addUploadPart))
	mux.HandleFunc("POST /v1/uploads/{upload_id}/complete", h.auth(h.completeUpload))
	mux.HandleFunc("POST /v1/uploads/{upload_id}/cancel", h.auth(h.cancelUpload))
	mux.HandleFunc("POST /v1/batches", h.auth(h.createBatch))
	mux.HandleFunc("GET /v1/batches", h.auth(h.listBatches))
	mux.HandleFunc("GET /v1/batches/{batch_id}", h.auth(h.retrieveBatch))
	mux.HandleFunc("POST /v1/batches/{batch_id}/cancel", h.auth(h.cancelBatch))
	return requestIDMiddleware(mux)
}

func (h Handler) completions(w http.ResponseWriter, r *http.Request) {
	var req CompletionRequest
	fields, err := decodeContractRequest(w, r, &req, completionRequestFields)
	if err != nil {
		writeContractError(w, err)
		return
	}
	if err := validateCompletionContract(fields, req); err != nil {
		writeContractError(w, err)
		return
	}
	if req.Model == "" {
		req.Model = "auto"
	}
	backendReq, err := requestForBackend(r, req.Model, []chatgpt.Turn{{Role: "user", Text: req.Prompt}})
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	id := "cmpl-" + fmt.Sprint(time.Now().UnixNano())
	created := time.Now().Unix()
	if req.Stream {
		h.streamCompletion(w, r, id, created, backendReq)
		return
	}
	var text strings.Builder
	responseModel := req.Model
	var metadata gptwebMetadataState
	err = h.Backend.Stream(r.Context(), backendReq, func(ev chatgpt.Event) error {
		applyEventHeaders(w, ev)
		metadata.Update(ev)
		if strings.TrimSpace(ev.ResolvedModel) != "" {
			responseModel = strings.TrimSpace(ev.ResolvedModel)
		}
		text.WriteString(ev.Text)
		return nil
	})
	if err != nil {
		h.backendError(w, err)
		return
	}
	finish := "stop"
	writeJSON(w, http.StatusOK, CompletionResponse{
		ID: id, Object: "text_completion", Created: created, Model: responseModel,
		Choices: []CompletionChoice{{Text: text.String(), Index: 0, Logprobs: nil, FinishReason: &finish}},
		GPTWeb:  metadata.Snapshot(),
	})
}

func (h Handler) streamCompletion(w http.ResponseWriter, r *http.Request, id string, created int64, backendReq chatgpt.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "server_error", "streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	wroteResponse := false
	model := backendReq.Model
	var metadata gptwebMetadataState
	err := h.Backend.Stream(r.Context(), backendReq, func(ev chatgpt.Event) error {
		applyEventHeaders(w, ev)
		metadata.Update(ev)
		if strings.TrimSpace(ev.ResolvedModel) != "" {
			model = strings.TrimSpace(ev.ResolvedModel)
		}
		if ev.Done {
			wroteResponse = true
			finish := "stop"
			chunk := CompletionResponse{
				ID: id, Object: "text_completion", Created: created, Model: model,
				Choices: []CompletionChoice{{Text: "", Index: 0, Logprobs: nil, FinishReason: &finish}},
				GPTWeb:  metadata.Snapshot(),
			}
			if err := writeSSE(w, chunk); err != nil {
				return err
			}
			_, err := fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return err
		}
		if ev.Text == "" {
			return nil
		}
		wroteResponse = true
		chunk := CompletionResponse{
			ID: id, Object: "text_completion", Created: created, Model: model,
			Choices: []CompletionChoice{{Text: ev.Text, Index: 0, Logprobs: nil, FinishReason: nil}},
			GPTWeb:  metadata.Consume(),
		}
		if err := writeSSE(w, chunk); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	})
	if err == nil {
		return
	}
	if !wroteResponse {
		h.backendError(w, err)
		return
	}
	_ = writeSSE(w, ErrorResponse{Error: APIError{Message: err.Error(), Type: backendErrorType(err)}})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func (h Handler) imageGenerations(w http.ResponseWriter, r *http.Request) {
	var req ImageGenerationRequest
	fields, err := decodeContractRequest(w, r, &req, imageGenerationRequestFields)
	if err != nil {
		writeContractError(w, err)
		return
	}
	if err := validateImageGenerationContract(fields, req); err != nil {
		writeContractError(w, err)
		return
	}
	generator, ok := h.Backend.(interface {
		GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "image_generation_unavailable", "the configured backend does not support image generation")
		return
	}
	if req.Model == "" {
		req.Model = "auto"
	}
	result, err := generator.GenerateImage(r.Context(), chatgpt.ImageGenerationRequest{Model: req.Model, Prompt: req.Prompt, N: 1})
	if err != nil {
		h.backendError(w, err)
		return
	}
	data := make([]ImageGenerationData, 0, len(result.Images))
	for _, image := range result.Images {
		if _, err := base64.StdEncoding.DecodeString(image.DataBase64); err != nil {
			writeError(w, http.StatusBadGateway, "upstream_image_error", "generated image payload was invalid")
			return
		}
		data = append(data, ImageGenerationData{Base64JSON: image.DataBase64})
	}
	writeJSON(w, http.StatusOK, ImageGenerationResponse{Created: result.Created, Data: data})
}
func (h Handler) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
func (h Handler) models(w http.ResponseWriter, r *http.Request) {
	catalog, ok := h.Backend.(interface {
		Models(context.Context) ([]chatgpt.Model, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "model_catalog_unavailable", "the configured backend does not expose a model catalog")
		return
	}
	models, err := catalog.Models(r.Context())
	if err != nil {
		h.backendError(w, err)
		return
	}
	if len(models) == 0 {
		writeError(w, http.StatusBadGateway, "upstream_catalog_error", "ChatGPT Web model catalog returned no selectable models")
		return
	}

	data := make([]ModelItem, 0, len(models)+1)
	data = append(data, ModelItem{ID: "auto", Object: "model", OwnedBy: "chatgpt-web"})
	seen := map[string]struct{}{"auto": {}}
	for _, model := range models {
		if model.ID == "" {
			continue
		}
		if _, exists := seen[model.ID]; exists {
			continue
		}
		seen[model.ID] = struct{}{}
		data = append(data, ModelItem{ID: model.ID, Object: "model", OwnedBy: "chatgpt-web"})
	}
	w.Header().Set("X-GPTWeb-Models-Source", "upstream")
	writeJSON(w, http.StatusOK, ModelList{Object: "list", Data: data})
}

func (h Handler) model(w http.ResponseWriter, r *http.Request) {
	modelID := strings.TrimSpace(r.PathValue("model"))
	if modelID == "" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "missing_parameter", "model", "model is required")
		return
	}
	if modelID == "auto" {
		writeJSON(w, http.StatusOK, ModelItem{ID: "auto", Object: "model", OwnedBy: "chatgpt-web"})
		return
	}
	catalog, ok := h.Backend.(interface {
		Models(context.Context) ([]chatgpt.Model, error)
	})
	if !ok {
		writeModelNotFound(w, modelID)
		return
	}
	models, err := catalog.Models(r.Context())
	if err != nil {
		h.backendError(w, err)
		return
	}
	for _, model := range models {
		if strings.TrimSpace(model.ID) == modelID {
			writeJSON(w, http.StatusOK, ModelItem{ID: model.ID, Object: "model", OwnedBy: "chatgpt-web"})
			return
		}
	}
	writeModelNotFound(w, modelID)
}

func writeModelNotFound(w http.ResponseWriter, modelID string) {
	writeParamError(
		w,
		http.StatusNotFound,
		"invalid_request_error",
		"model_not_found",
		"model",
		fmt.Sprintf("The model %q does not exist or is not available to this ChatGPT account.", modelID),
	)
}

func (h Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	var req ChatCompletionRequest
	fields, err := decodeContractRequest(w, r, &req, chatCompletionRequestFields)
	if err != nil {
		writeContractError(w, err)
		return
	}
	if err := validateChatCompletionContract(fields); err != nil {
		writeContractError(w, err)
		return
	}
	if req.Store && h.Local == nil {
		writeError(w, http.StatusNotImplemented, "local_storage_unavailable", "store=true requires local API storage")
		return
	}
	turns, attachments, err := toTurns(r.Context(), req.Messages)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "messages", err.Error())
		return
	}
	if req.Model == "" {
		req.Model = "auto"
	}
	backendReq, err := requestForBackend(r, req.Model, turns)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	backendReq.Attachments = attachments
	id := "chatcmpl-" + fmt.Sprint(time.Now().UnixNano())
	created := time.Now().Unix()
	if req.Stream {
		h.streamChat(w, r, id, created, backendReq, &storedChatInput{Store: req.Store, Messages: req.Messages, Metadata: req.Metadata})
		return
	}
	var text strings.Builder
	responseModel := req.Model
	var metadata gptwebMetadataState
	err = h.Backend.Stream(r.Context(), backendReq, func(ev chatgpt.Event) error {
		applyEventHeaders(w, ev)
		metadata.Update(ev)
		if strings.TrimSpace(ev.ResolvedModel) != "" {
			responseModel = strings.TrimSpace(ev.ResolvedModel)
		}
		text.WriteString(ev.Text)
		return nil
	})
	if err != nil {
		h.backendError(w, err)
		return
	}
	finish := "stop"
	response := ChatCompletionResponse{
		ID:       id,
		Object:   "chat.completion",
		Created:  created,
		Model:    responseModel,
		Choices:  []Choice{{Index: 0, Message: &ResponseMsg{Role: "assistant", Content: text.String()}, FinishReason: &finish}},
		GPTWeb:   metadata.Snapshot(),
		Metadata: req.Metadata,
	}
	if req.Store {
		if err := h.storeChatCompletion(response, req.Messages, req.Metadata); err != nil {
			writeError(w, http.StatusInternalServerError, "chat_completion_storage_error", "failed to store chat completion")
			return
		}
	}
	writeJSON(w, http.StatusOK, response)
}
func (h Handler) stream(w http.ResponseWriter, r *http.Request, id string, created int64, backendReq chatgpt.Request) {
	h.streamChat(w, r, id, created, backendReq, nil)
}

func (h Handler) streamChat(w http.ResponseWriter, r *http.Request, id string, created int64, backendReq chatgpt.Request, stored *storedChatInput) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "server_error", "streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	first := true
	wroteResponse := false
	model := backendReq.Model
	var metadata gptwebMetadataState
	var fullText strings.Builder
	err := h.Backend.Stream(r.Context(), backendReq, func(ev chatgpt.Event) error {
		applyEventHeaders(w, ev)
		metadata.Update(ev)
		if strings.TrimSpace(ev.ResolvedModel) != "" {
			model = strings.TrimSpace(ev.ResolvedModel)
		}
		if ev.Done {
			if stored != nil && stored.Store {
				finish := "stop"
				response := ChatCompletionResponse{
					ID: id, Object: "chat.completion", Created: created, Model: model,
					Choices: []Choice{{Index: 0, Message: &ResponseMsg{Role: "assistant", Content: fullText.String()}, FinishReason: &finish}},
					GPTWeb:  metadata.Snapshot(), Metadata: stored.Metadata,
				}
				if err := h.storeChatCompletion(response, stored.Messages, stored.Metadata); err != nil {
					return fmt.Errorf("store chat completion: %w", err)
				}
			}
			wroteResponse = true
			finish := "stop"
			chunk := ChatCompletionResponse{
				ID:      id,
				Object:  "chat.completion.chunk",
				Created: created,
				Model:   model,
				Choices: []Choice{{Index: 0, Delta: &ResponseMsg{}, FinishReason: &finish}},
				GPTWeb:  metadata.Snapshot(),
			}
			if err := writeSSE(w, chunk); err != nil {
				return err
			}
			_, err := fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return err
		}
		if ev.Text == "" {
			return nil
		}
		fullText.WriteString(ev.Text)
		wroteResponse = true
		delta := &ResponseMsg{Content: ev.Text}
		if first {
			delta.Role = "assistant"
			first = false
		}
		chunk := ChatCompletionResponse{
			ID:      id,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   model,
			Choices: []Choice{{Index: 0, Delta: delta}},
			GPTWeb:  metadata.Consume(),
		}
		if err := writeSSE(w, chunk); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	})
	if err == nil {
		return
	}
	if !wroteResponse {
		h.backendError(w, err)
		return
	}
	_ = writeSSE(w, ErrorResponse{Error: APIError{Message: err.Error(), Type: backendErrorType(err)}})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func requestForBackend(r *http.Request, model string, turns []chatgpt.Turn) (chatgpt.Request, error) {
	conversationID := strings.TrimSpace(r.Header.Get("X-GPTWeb-Conversation-ID"))
	parentMessageID := strings.TrimSpace(r.Header.Get("X-GPTWeb-Parent-Message-ID"))
	if parentMessageID == "" {
		parentMessageID = strings.TrimSpace(r.Header.Get("X-GPTWeb-Assistant-Message-ID"))
	}
	if (conversationID == "") != (parentMessageID == "") {
		return chatgpt.Request{}, errors.New("continuation requires both X-GPTWeb-Conversation-ID and X-GPTWeb-Assistant-Message-ID (or X-GPTWeb-Parent-Message-ID)")
	}
	if conversationID != "" {
		foundUser := false
		for i := len(turns) - 1; i >= 0; i-- {
			if turns[i].Role == "user" && strings.TrimSpace(turns[i].Text) != "" {
				foundUser = true
				break
			}
		}
		if !foundUser {
			return chatgpt.Request{}, errors.New("continuation requires a non-empty user message")
		}
	}
	return chatgpt.Request{
		Model:           model,
		Turns:           turns,
		ConversationID:  conversationID,
		ParentMessageID: parentMessageID,
	}, nil
}

func applyEventHeaders(w http.ResponseWriter, ev chatgpt.Event) {
	if ev.ConversationID != "" {
		w.Header().Set("X-GPTWeb-Conversation-ID", ev.ConversationID)
	}
	if ev.AssistantMessageID != "" {
		w.Header().Set("X-GPTWeb-Assistant-Message-ID", ev.AssistantMessageID)
	}
	if ev.ResolvedModel != "" {
		w.Header().Set("X-GPTWeb-Resolved-Model", ev.ResolvedModel)
	}
	if ev.ToolUsed != "" {
		current := w.Header().Get("X-GPTWeb-Tools-Used")
		seen := false
		for _, tool := range strings.Split(current, ",") {
			if strings.TrimSpace(tool) == ev.ToolUsed {
				seen = true
				break
			}
		}
		if !seen {
			if current == "" {
				w.Header().Set("X-GPTWeb-Tools-Used", ev.ToolUsed)
			} else {
				w.Header().Set("X-GPTWeb-Tools-Used", current+", "+ev.ToolUsed)
			}
		}
	}
	if ev.Context != nil {
		if ev.Context.Mode != "" {
			w.Header().Set("X-GPTWeb-Context-Mode", ev.Context.Mode)
		}
		if ev.Context.Model != "" {
			w.Header().Set("X-GPTWeb-Context-Model", ev.Context.Model)
		}
		if ev.Context.InputBytes > 0 {
			w.Header().Set("X-GPTWeb-Context-Input-Bytes", strconv.FormatInt(ev.Context.InputBytes, 10))
		}
		if ev.Context.DocumentBytes > 0 {
			w.Header().Set("X-GPTWeb-Context-Document-Bytes", strconv.FormatInt(ev.Context.DocumentBytes, 10))
		}
		if ev.Context.Parts > 0 {
			w.Header().Set("X-GPTWeb-Context-Parts", strconv.Itoa(ev.Context.Parts))
		}
	}
}

func (h Handler) backendError(w http.ResponseWriter, err error) {
	if upstream := upstreamError(err); upstream != nil && upstream.RetryAfter != "" {
		w.Header().Set("Retry-After", upstream.RetryAfter)
	}
	var relay *chatgpt.BrowserRelayError
	if errors.As(err, &relay) && relay.RetryAfter != "" {
		w.Header().Set("Retry-After", relay.RetryAfter)
	}
	switch {
	case errors.Is(err, chatgpt.ErrAuthRequired):
		writeError(w, http.StatusUnauthorized, "authentication_error", err.Error())
	case errors.Is(err, chatgpt.ErrCloudflareChallenge):
		writeError(w, http.StatusServiceUnavailable, "upstream_cloudflare_challenge", err.Error())
	case errors.Is(err, chatgpt.ErrUpstreamForbidden):
		writeError(w, http.StatusServiceUnavailable, "upstream_forbidden", err.Error())
	case errors.Is(err, chatgpt.ErrRateLimited):
		writeError(w, http.StatusTooManyRequests, "rate_limit_error", err.Error())
	case errors.Is(err, chatgpt.ErrRequestTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "upstream_request_too_large", err.Error())
	case errors.Is(err, chatgpt.ErrUpstreamNotFound):
		writeError(w, http.StatusNotFound, "upstream_not_found", err.Error())
	case relay != nil && (relay.StatusCode == http.StatusTooManyRequests || relay.StatusCode == http.StatusServiceUnavailable || relay.StatusCode == http.StatusGatewayTimeout):
		writeError(w, relay.StatusCode, "upstream_error", err.Error())
	default:
		writeError(w, http.StatusBadGateway, "upstream_error", err.Error())
	}
}

func backendErrorType(err error) string {
	switch {
	case errors.Is(err, chatgpt.ErrAuthRequired):
		return "authentication_error"
	case errors.Is(err, chatgpt.ErrCloudflareChallenge):
		return "upstream_cloudflare_challenge"
	case errors.Is(err, chatgpt.ErrUpstreamForbidden):
		return "upstream_forbidden"
	case errors.Is(err, chatgpt.ErrRateLimited):
		return "rate_limit_error"
	case errors.Is(err, chatgpt.ErrRequestTooLarge):
		return "upstream_request_too_large"
	case errors.Is(err, chatgpt.ErrUpstreamNotFound):
		return "upstream_not_found"
	default:
		return "upstream_error"
	}
}

func upstreamError(err error) *chatgpt.UpstreamError {
	var upstream *chatgpt.UpstreamError
	if errors.As(err, &upstream) {
		return upstream
	}
	return nil
}
func (h Handler) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.APIKey == "" {
			next(w, r)
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(h.APIKey)) != 1 {
			writeError(w, http.StatusUnauthorized, "authentication_error", "invalid API key")
			return
		}
		next(w, r)
	}
}
func toTurns(ctx context.Context, messages []Message) ([]chatgpt.Turn, []chatgpt.Attachment, error) {
	if len(messages) == 0 {
		return nil, nil, errors.New("messages is required")
	}
	turns := make([]chatgpt.Turn, 0, len(messages))
	var attachments []chatgpt.Attachment
	for _, m := range messages {
		role := strings.TrimSpace(m.Role)
		if role != "system" && role != "user" && role != "assistant" && role != "developer" {
			return nil, nil, fmt.Errorf("unsupported message role %q", role)
		}
		text, images, err := contentParts(ctx, m.Content)
		if err != nil {
			return nil, nil, fmt.Errorf("%s message: %w", role, err)
		}
		if len(images) != 0 && role != "user" {
			return nil, nil, fmt.Errorf("%s message: image content is supported only for user messages", role)
		}
		if role == "developer" {
			role = "system"
		}
		turns = append(turns, chatgpt.Turn{Role: role, Text: text})
		attachments = append(attachments, images...)
	}
	if err := validateAttachmentSet(attachments); err != nil {
		return nil, nil, err
	}
	return turns, attachments, nil
}

func validateAttachmentSet(attachments []chatgpt.Attachment) error {
	if len(attachments) > 10 {
		return errors.New("at most 10 image attachments are supported")
	}
	totalEncoded := 0
	limit := 20 << 20
	for _, attachment := range attachments {
		totalEncoded += len(attachment.DataBase64)
		if attachment.FileID != "" {
			limit = 25 << 20
		}
	}
	if totalEncoded > (limit+2)/3*4 {
		return fmt.Errorf("attachments must total no more than %d MiB", limit>>20)
	}
	return nil
}

func contentParts(ctx context.Context, v any) (string, []chatgpt.Attachment, error) {
	switch x := v.(type) {
	case string:
		return x, nil, nil
	case []any:
		var b strings.Builder
		var attachments []chatgpt.Attachment
		for _, part := range x {
			obj, ok := part.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := obj["type"].(string)
			if typ == "text" || typ == "input_text" {
				if s, ok := obj["text"].(string); ok {
					b.WriteString(s)
				}
				continue
			}
			if typ == "image_url" || typ == "input_image" {
				var imageURL string
				switch value := obj["image_url"].(type) {
				case string:
					imageURL = value
				case map[string]any:
					imageURL, _ = value["url"].(string)
				}
				attachment, err := decodeImageReference(ctx, imageURL, len(attachments))
				if err != nil {
					return "", nil, err
				}
				attachments = append(attachments, attachment)
			}
		}
		if b.Len() == 0 && len(attachments) == 0 {
			return "", nil, errors.New("no supported text or image content")
		}
		return b.String(), attachments, nil
	case nil:
		return "", nil, nil
	default:
		return "", nil, fmt.Errorf("unsupported content type %T", v)
	}
}

func decodeImageReference(ctx context.Context, value string, index int) (chatgpt.Attachment, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "https://") {
		return fetchRemoteImage(ctx, value, index)
	}
	return decodeImageDataURL(value, index)
}

func decodeImageDataURL(value string, index int) (chatgpt.Attachment, error) {
	value = strings.TrimSpace(value)
	comma := strings.IndexByte(value, ',')
	if comma < 0 || !strings.HasPrefix(value, "data:image/") || !strings.HasSuffix(value[:comma], ";base64") {
		return chatgpt.Attachment{}, errors.New("image_url currently requires a base64 data URL")
	}
	mimeType := strings.TrimSuffix(strings.TrimPrefix(value[:comma], "data:"), ";base64")
	extension := map[string]string{
		"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	}[mimeType]
	if extension == "" {
		return chatgpt.Attachment{}, fmt.Errorf("unsupported image MIME type %q", mimeType)
	}
	encoded := value[comma+1:]
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return chatgpt.Attachment{}, errors.New("image_url contains invalid base64 data")
	}
	if len(decoded) == 0 || len(decoded) > 20<<20 {
		return chatgpt.Attachment{}, errors.New("each image must be between 1 byte and 20 MiB")
	}
	return chatgpt.Attachment{Name: fmt.Sprintf("image-%d%s", index+1, extension), MIMEType: mimeType, DataBase64: encoded}, nil
}

// pooledSSEBuffer recycles per-delta serialization buffers across a stream.
var sseBufferPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func writeSSE(w http.ResponseWriter, v any) error {
	buf := sseBufferPool.Get().(*bytes.Buffer)
	defer sseBufferPool.Put(buf)
	buf.Reset()
	buf.WriteString("data: ")
	// Encode appends one newline; adding another reproduces writeSSE's exact
	// "data: {...}\n\n" framing without an intermediate Marshal copy.
	if err := json.NewEncoder(buf).Encode(v); err != nil {
		return err
	}
	buf.WriteByte('\n')
	_, err := w.Write(buf.Bytes())
	return err
}
func writeError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, ErrorResponse{Error: APIError{Message: msg, Type: typ}})
}
func writeParamError(w http.ResponseWriter, status int, typ, code, param, msg string) {
	var paramPtr *string
	if strings.TrimSpace(param) != "" {
		value := param
		paramPtr = &value
	}
	writeJSON(w, status, ErrorResponse{Error: APIError{Message: msg, Type: typ, Param: paramPtr, Code: code}})
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
