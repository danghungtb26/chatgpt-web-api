package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

// ResponsesRequest implements the text-only subset of POST /v1/responses that
// can be represented faithfully by the ChatGPT Web conversation transport.
type ResponsesRequest struct {
	Model              string          `json:"model"`
	Reasoning          *struct { Effort string `json:"effort"` } `json:"reasoning,omitempty"`
	Input              any             `json:"input"`
	Instructions       any             `json:"instructions,omitempty"`
	Stream             bool            `json:"stream,omitempty"`
	Tools              []any           `json:"tools,omitempty"`
	PreviousResponseID string          `json:"previous_response_id,omitempty"`
	Conversation       json.RawMessage `json:"conversation,omitempty"`
	Background         *bool           `json:"background,omitempty"`
	Store              *bool           `json:"store,omitempty"`
}

type ResponsesResponse struct {
	ID                 string                `json:"id"`
	Object             string                `json:"object"`
	CreatedAt          float64               `json:"created_at"`
	CompletedAt        *float64              `json:"completed_at,omitempty"`
	Status             string                `json:"status"`
	Model              string                `json:"model"`
	PreviousResponseID string                `json:"previous_response_id,omitempty"`
	Output             []ResponsesOutputItem `json:"output"`
	ParallelToolCalls  bool                  `json:"parallel_tool_calls"`
	ToolChoice         string                `json:"tool_choice"`
	Tools              []any                 `json:"tools"`
	Error              any                   `json:"error"`
	IncompleteDetails  any                   `json:"incomplete_details"`
	GPTWeb             *GPTWebMetadata       `json:"gptweb,omitempty"`
}

type ResponsesOutputItem struct {
	ID      string                   `json:"id"`
	Type    string                   `json:"type"`
	Status  string                   `json:"status"`
	Role    string                   `json:"role"`
	Content []ResponsesOutputContent `json:"content"`
}

type ResponsesOutputContent struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	Annotations []any  `json:"annotations"`
	Logprobs    []any  `json:"logprobs,omitempty"`
}

type ResponsesInputItem struct {
	ID      string                  `json:"id"`
	Type    string                  `json:"type"`
	Role    string                  `json:"role"`
	Status  string                  `json:"status"`
	Content []ResponsesInputContent `json:"content"`
}

type ResponsesInputContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	Detail   string `json:"detail,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	Filename string `json:"filename,omitempty"`
}

type ResponsesInputItemList struct {
	Object  string               `json:"object"`
	Data    []ResponsesInputItem `json:"data"`
	FirstID *string              `json:"first_id"`
	LastID  *string              `json:"last_id"`
	HasMore bool                 `json:"has_more"`
}

type responsesLifecycleEvent struct {
	Type           string            `json:"type"`
	SequenceNumber int               `json:"sequence_number"`
	Response       ResponsesResponse `json:"response"`
}

type responsesOutputItemEvent struct {
	Type           string              `json:"type"`
	SequenceNumber int                 `json:"sequence_number"`
	OutputIndex    int                 `json:"output_index"`
	Item           ResponsesOutputItem `json:"item"`
}

type responsesContentPartEvent struct {
	Type           string                 `json:"type"`
	SequenceNumber int                    `json:"sequence_number"`
	ItemID         string                 `json:"item_id"`
	OutputIndex    int                    `json:"output_index"`
	ContentIndex   int                    `json:"content_index"`
	Part           ResponsesOutputContent `json:"part"`
}

type responsesTextDeltaEvent struct {
	Type           string          `json:"type"`
	SequenceNumber int             `json:"sequence_number"`
	ItemID         string          `json:"item_id"`
	OutputIndex    int             `json:"output_index"`
	ContentIndex   int             `json:"content_index"`
	Delta          string          `json:"delta"`
	Logprobs       []any           `json:"logprobs"`
	GPTWeb         *GPTWebMetadata `json:"gptweb,omitempty"`
}

type responsesTextDoneEvent struct {
	Type           string `json:"type"`
	SequenceNumber int    `json:"sequence_number"`
	ItemID         string `json:"item_id"`
	OutputIndex    int    `json:"output_index"`
	ContentIndex   int    `json:"content_index"`
	Text           string `json:"text"`
	Logprobs       []any  `json:"logprobs"`
}

type responsesStreamError struct {
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

type deletedResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Deleted bool   `json:"deleted"`
}

func (h Handler) retrieveResponse(w http.ResponseWriter, r *http.Request) {
	responseID := strings.TrimSpace(r.PathValue("response_id"))
	if r.URL.RawQuery != "" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "query", "response retrieval query parameters are not supported yet")
		return
	}
	response, ok := h.responseContinuationStore().GetResponse(responseID)
	if !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "response_not_found", "response_id", "The response does not exist, was not stored, or has expired.")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (h Handler) deleteResponse(w http.ResponseWriter, r *http.Request) {
	responseID := strings.TrimSpace(r.PathValue("response_id"))
	deleted, err := h.responseContinuationStore().DeleteResponse(responseID)
	if err != nil {
		slog.Error("response_state_delete_failed", "error", err)
		writeError(w, http.StatusInternalServerError, "server_error", "failed to delete stored response")
		return
	}
	if !deleted {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "response_not_found", "response_id", "The response does not exist, was not stored, or has expired.")
		return
	}
	writeJSON(w, http.StatusOK, deletedResponse{ID: responseID, Object: "response", Deleted: true})
}

func (h Handler) listResponseInputItems(w http.ResponseWriter, r *http.Request) {
	responseID := strings.TrimSpace(r.PathValue("response_id"))
	query := r.URL.Query()
	for name := range query {
		if name != "after" && name != "limit" && name != "order" && name != "include" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown query parameter %q", name))
			return
		}
	}
	if len(query["include"]) != 0 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "include", "input item include expansions are not supported yet")
		return
	}
	limit := 20
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 100 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "limit", "limit must be between 1 and 100")
			return
		}
		limit = value
	}
	order := strings.TrimSpace(query.Get("order"))
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "order", "order must be asc or desc")
		return
	}
	items, ok := h.responseContinuationStore().GetInputItems(responseID)
	if !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "response_not_found", "response_id", "The response does not exist, was not stored, or has expired.")
		return
	}
	if order == "desc" {
		for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
			items[left], items[right] = items[right], items[left]
		}
	}
	if after := strings.TrimSpace(query.Get("after")); after != "" {
		index := -1
		for i := range items {
			if items[i].ID == after {
				index = i
				break
			}
		}
		if index < 0 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_cursor", "after", "after does not identify an input item in this response")
			return
		}
		items = items[index+1:]
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	var firstID, lastID *string
	if len(items) != 0 {
		first := items[0].ID
		last := items[len(items)-1].ID
		firstID, lastID = &first, &last
	}
	writeJSON(w, http.StatusOK, ResponsesInputItemList{Object: "list", Data: items, FirstID: firstID, LastID: lastID, HasMore: hasMore})
}

func (h Handler) retrieveResponseInputItem(w http.ResponseWriter, r *http.Request) {
	responseID := strings.TrimSpace(r.PathValue("response_id"))
	inputItemID := strings.TrimSpace(r.PathValue("input_item_id"))
	if r.URL.RawQuery != "" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "query", "input item retrieval query parameters are not supported")
		return
	}
	if _, ok := h.responseContinuationStore().GetResponse(responseID); !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "response_not_found", "response_id", "The response does not exist, was not stored, or has expired.")
		return
	}
	item, ok := h.responseContinuationStore().GetInputItem(responseID, inputItemID)
	if !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "input_item_not_found", "input_item_id", "The input item does not exist in this response.")
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (h Handler) responses(w http.ResponseWriter, r *http.Request) {
	var req ResponsesRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxOpenAIRequestBody))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON request: "+err.Error())
		return
	}
	if err := validateResponsesRequest(req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	localConversationID, err := responsesConversationID(req.Conversation)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "conversation", err.Error())
		return
	}
	turns, attachments, err := h.responseTurns(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	var localConversation conversationRecord
	if localConversationID != "" {
		conversationTurns, conversationAttachments, record, err := h.localConversationTurns(r.Context(), localConversationID)
		if err != nil {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "conversation_not_found", "conversation", err.Error())
			return
		}
		turns = append(conversationTurns, turns...)
		attachments = append(conversationAttachments, attachments...)
		localConversation = record
	}
	if strings.TrimSpace(req.Model) == "" {
		req.Model = "auto"
	}
	backendReq, err := requestForBackend(r, req.Model, turns)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	backendReq.Attachments = attachments
	if req.Reasoning != nil { backendReq.ThinkingEffort = "extended" }
	if localConversationID != "" && localConversation.Metadata["chathub_binding"] != "" {
		if hasExplicitWebContinuationHeaders(r) {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "ChatHub conversation cannot be combined with X-GPTWeb continuation headers")
			return
		}
		historyDisabled := false
		backendReq.HistoryDisabled = &historyDisabled
		backendReq.ConversationID = localConversation.WebConversationID
		backendReq.ParentMessageID = localConversation.WebParentMessageID
		if strings.HasPrefix(localConversation.Metadata["chathub_scope"], "g-p-") {
			backendReq.ProjectID = localConversation.Metadata["chathub_scope"]
		}
	}

	previousResponseID := strings.TrimSpace(req.PreviousResponseID)
	if previousResponseID != "" {
		if localConversationID != "" {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "conversation cannot be combined with previous_response_id")
			return
		}
		if hasExplicitWebContinuationHeaders(r) {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "previous_response_id cannot be combined with X-GPTWeb continuation headers")
			return
		}
		continuation, ok := h.responseContinuationStore().Get(previousResponseID)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid_request_error", "unknown or expired previous_response_id")
			return
		}
		backendReq.ConversationID = continuation.ConversationID
		backendReq.ParentMessageID = continuation.ParentMessageID
	}

	created := float64(time.Now().UnixMilli()) / 1000
	responseID := "resp_" + fmt.Sprint(time.Now().UnixNano())
	messageID := "msg_" + fmt.Sprint(time.Now().UnixNano())
	storeResponse := req.Store == nil || *req.Store
	storedInputItems := responseInputItems(turns, attachments)
	if req.Stream {
		h.streamResponse(w, r, responseID, messageID, previousResponseID, localConversationID, req.Input, created, backendReq, storeResponse, storedInputItems)
		return
	}

	var text strings.Builder
	responseModel := req.Model
	var conversationID string
	var assistantMessageID string
	var metadata gptwebMetadataState
	err = h.Backend.Stream(r.Context(), backendReq, func(ev chatgpt.Event) error {
		applyEventHeaders(w, ev)
		metadata.Update(ev)
		if strings.TrimSpace(ev.ResolvedModel) != "" {
			responseModel = strings.TrimSpace(ev.ResolvedModel)
		}
		if strings.TrimSpace(ev.ConversationID) != "" {
			conversationID = strings.TrimSpace(ev.ConversationID)
		}
		if strings.TrimSpace(ev.AssistantMessageID) != "" {
			assistantMessageID = strings.TrimSpace(ev.AssistantMessageID)
		}
		text.WriteString(ev.Text)
		return nil
	})
	if err != nil {
		h.backendError(w, err)
		return
	}
	completed := float64(time.Now().UnixMilli()) / 1000
	result := completedResponse(responseID, messageID, previousResponseID, created, completed, responseModel, text.String(), metadata.Snapshot())
	var persistErr error
	if storeResponse {
		persistErr = h.responseContinuationStore().PutResponse(responseID, conversationID, assistantMessageID, result, storedInputItems)
	} else {
		persistErr = h.responseContinuationStore().Put(responseID, conversationID, assistantMessageID)
	}
	if persistErr != nil {
		slog.Error("response_state_persist_failed", "error", persistErr)
	}
	if localConversationID != "" {
		if err := h.appendResponseConversation(localConversationID, req.Input, text.String(), conversationID, assistantMessageID); err != nil {
			slog.Error("conversation_append_failed", "error", err)
		}
	}
	writeJSON(w, http.StatusOK, result)
}

func validateResponsesRequest(req ResponsesRequest) error {
	if len(req.Tools) != 0 {
		return errors.New("tools are not supported by the ChatGPT Web Responses adapter yet")
	}
	if req.Background != nil && *req.Background {
		return errors.New("background Responses are not supported")
	}
	if strings.TrimSpace(req.PreviousResponseID) != "" && req.Instructions != nil {
		if instructions, ok := req.Instructions.(string); !ok || strings.TrimSpace(instructions) != "" {
			return errors.New("instructions with previous_response_id are not supported yet because Web continuation sends only the new user turn")
		}
	}
	return nil
}

func rawJSONSet(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func hasExplicitWebContinuationHeaders(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("X-GPTWeb-Conversation-ID")) != "" ||
		strings.TrimSpace(r.Header.Get("X-GPTWeb-Assistant-Message-ID")) != "" ||
		strings.TrimSpace(r.Header.Get("X-GPTWeb-Parent-Message-ID")) != ""
}

func (h Handler) responseTurns(ctx context.Context, req ResponsesRequest) ([]chatgpt.Turn, []chatgpt.Attachment, error) {
	turns := make([]chatgpt.Turn, 0, 4)
	var attachments []chatgpt.Attachment
	if req.Instructions != nil {
		instructions, ok := req.Instructions.(string)
		if !ok {
			return nil, nil, errors.New("instructions currently supports only a string")
		}
		if strings.TrimSpace(instructions) != "" {
			turns = append(turns, chatgpt.Turn{Role: "system", Text: instructions})
		}
	}

	switch input := req.Input.(type) {
	case string:
		if strings.TrimSpace(input) == "" {
			return nil, nil, errors.New("input must not be empty")
		}
		turns = append(turns, chatgpt.Turn{Role: "user", Text: input})
	case []any:
		if len(input) == 0 {
			return nil, nil, errors.New("input must not be empty")
		}
		for i, raw := range input {
			item, ok := raw.(map[string]any)
			if !ok {
				return nil, nil, fmt.Errorf("input item %d must be an object", i)
			}
			typ, _ := item["type"].(string)
			if typ == "input_text" {
				text, _ := item["text"].(string)
				if strings.TrimSpace(text) == "" {
					return nil, nil, fmt.Errorf("input item %d has no text", i)
				}
				turns = append(turns, chatgpt.Turn{Role: "user", Text: text})
				continue
			}
			if typ == "input_image" {
				_, images, err := contentParts(ctx, []any{item})
				if err != nil {
					return nil, nil, fmt.Errorf("input item %d: %w", i, err)
				}
				turns = append(turns, chatgpt.Turn{Role: "user"})
				attachments = append(attachments, images...)
				continue
			}
			if typ == "input_file" {
				fileID, _ := item["file_id"].(string)
				attachment, err := h.fileAttachment(fileID)
				if err != nil {
					return nil, nil, fmt.Errorf("input item %d: %w", i, err)
				}
				turns = append(turns, chatgpt.Turn{Role: "user"})
				attachments = append(attachments, attachment)
				continue
			}
			if typ != "" && typ != "message" {
				return nil, nil, fmt.Errorf("unsupported Responses input item type %q", typ)
			}
			role, _ := item["role"].(string)
			role = strings.TrimSpace(role)
			if role != "system" && role != "developer" && role != "user" && role != "assistant" {
				return nil, nil, fmt.Errorf("unsupported Responses message role %q", role)
			}
			text, images, err := contentParts(ctx, item["content"])
			if err != nil {
				return nil, nil, fmt.Errorf("input item %d: %w", i, err)
			}
			if len(images) != 0 && role != "user" {
				return nil, nil, fmt.Errorf("input item %d: image content is supported only for user messages", i)
			}
			if role == "developer" {
				role = "system"
			}
			turns = append(turns, chatgpt.Turn{Role: role, Text: text})
			attachments = append(attachments, images...)
		}
	case nil:
		return nil, nil, errors.New("input is required")
	default:
		return nil, nil, fmt.Errorf("unsupported input type %T", req.Input)
	}
	if len(turns) == 0 {
		return nil, nil, errors.New("input is required")
	}
	if err := validateAttachmentSet(attachments); err != nil {
		return nil, nil, err
	}
	return turns, attachments, nil
}

func responseInputItems(turns []chatgpt.Turn, attachments []chatgpt.Attachment) []ResponsesInputItem {
	items := make([]ResponsesInputItem, 0, len(turns))
	base := time.Now().UnixNano()
	for index, turn := range turns {
		var content []ResponsesInputContent
		if turn.Text != "" {
			content = append(content, ResponsesInputContent{Type: "input_text", Text: turn.Text})
		}
		items = append(items, ResponsesInputItem{
			ID:      fmt.Sprintf("msg_%d_%d", base, index),
			Type:    "message",
			Role:    turn.Role,
			Status:  "completed",
			Content: content,
		})
	}
	if len(attachments) != 0 {
		index := len(items) - 1
		for index > 0 && items[index].Role != "user" {
			index--
		}
		for _, attachment := range attachments {
			if attachment.FileID != "" {
				items[index].Content = append(items[index].Content, ResponsesInputContent{Type: "input_file", FileID: attachment.FileID, Filename: attachment.Name})
			} else {
				items[index].Content = append(items[index].Content, ResponsesInputContent{
					Type:     "input_image",
					ImageURL: "data:" + attachment.MIMEType + ";base64," + attachment.DataBase64,
					Detail:   "auto",
				})
			}
		}
	}
	return items
}

func (h Handler) fileAttachment(fileID string) (chatgpt.Attachment, error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" {
		return chatgpt.Attachment{}, errors.New("input_file.file_id is required")
	}
	if h.Files == nil {
		return chatgpt.Attachment{}, errors.New("local file storage is not configured")
	}
	object, data, ok, err := h.Files.Content(fileID)
	if err != nil {
		return chatgpt.Attachment{}, errors.New("input file could not be read")
	}
	if !ok {
		return chatgpt.Attachment{}, errors.New("input file does not exist or was deleted")
	}
	mimeType := strings.TrimSpace(strings.Split(object.MIMEType, ";")[0])
	switch strings.ToLower(filepath.Ext(object.Filename)) {
	case ".md":
		mimeType = "text/markdown"
	case ".csv":
		mimeType = "text/csv"
	case ".json":
		mimeType = "application/json"
	case ".pdf":
		mimeType = "application/pdf"
	case ".docx":
		mimeType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xlsx":
		mimeType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".pptx":
		mimeType = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	}
	return chatgpt.Attachment{Name: object.Filename, MIMEType: mimeType, DataBase64: base64.StdEncoding.EncodeToString(data), FileID: object.ID}, nil
}

func completedResponse(responseID, messageID, previousResponseID string, created, completed float64, model, text string, metadata *GPTWebMetadata) ResponsesResponse {
	return ResponsesResponse{
		ID:                 responseID,
		Object:             "response",
		CreatedAt:          created,
		CompletedAt:        &completed,
		Status:             "completed",
		Model:              model,
		PreviousResponseID: previousResponseID,
		Output:             []ResponsesOutputItem{completedOutputItem(messageID, text)},
		ParallelToolCalls:  false,
		ToolChoice:         "auto",
		Tools:              []any{},
		Error:              nil,
		IncompleteDetails:  nil,
		GPTWeb:             metadata,
	}
}

func inProgressResponse(responseID, previousResponseID string, created float64, model string, metadata *GPTWebMetadata) ResponsesResponse {
	return ResponsesResponse{
		ID:                 responseID,
		Object:             "response",
		CreatedAt:          created,
		Status:             "in_progress",
		Model:              model,
		PreviousResponseID: previousResponseID,
		Output:             []ResponsesOutputItem{},
		ParallelToolCalls:  false,
		ToolChoice:         "auto",
		Tools:              []any{},
		Error:              nil,
		IncompleteDetails:  nil,
		GPTWeb:             metadata,
	}
}

func inProgressOutputItem(messageID string) ResponsesOutputItem {
	return ResponsesOutputItem{ID: messageID, Type: "message", Status: "in_progress", Role: "assistant", Content: []ResponsesOutputContent{}}
}

func completedOutputItem(messageID, text string) ResponsesOutputItem {
	return ResponsesOutputItem{
		ID:     messageID,
		Type:   "message",
		Status: "completed",
		Role:   "assistant",
		Content: []ResponsesOutputContent{{
			Type:        "output_text",
			Text:        text,
			Annotations: []any{},
			Logprobs:    []any{},
		}},
	}
}

func (h Handler) streamResponse(w http.ResponseWriter, r *http.Request, responseID, messageID, previousResponseID, localConversationID string, conversationInput any, created float64, backendReq chatgpt.Request, storeResponse bool, storedInputItems []ResponsesInputItem) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "server_error", "streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	sequence := 0
	started := false
	finished := false
	responseModel := backendReq.Model
	var conversationID string
	var assistantMessageID string
	var text strings.Builder
	var metadata gptwebMetadataState

	writeEvent := func(eventType string, value any) error {
		if err := writeNamedSSE(w, eventType, value); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	start := func() error {
		if started {
			return nil
		}
		started = true
		progress := inProgressResponse(responseID, previousResponseID, created, responseModel, metadata.Consume())
		if err := writeEvent("response.created", responsesLifecycleEvent{Type: "response.created", SequenceNumber: sequence, Response: progress}); err != nil {
			return err
		}
		sequence++
		if err := writeEvent("response.in_progress", responsesLifecycleEvent{Type: "response.in_progress", SequenceNumber: sequence, Response: progress}); err != nil {
			return err
		}
		sequence++
		if err := writeEvent("response.output_item.added", responsesOutputItemEvent{Type: "response.output_item.added", SequenceNumber: sequence, OutputIndex: 0, Item: inProgressOutputItem(messageID)}); err != nil {
			return err
		}
		sequence++
		part := ResponsesOutputContent{Type: "output_text", Text: "", Annotations: []any{}, Logprobs: []any{}}
		if err := writeEvent("response.content_part.added", responsesContentPartEvent{Type: "response.content_part.added", SequenceNumber: sequence, ItemID: messageID, OutputIndex: 0, ContentIndex: 0, Part: part}); err != nil {
			return err
		}
		sequence++
		return nil
	}
	finish := func() error {
		if finished {
			return nil
		}
		if err := start(); err != nil {
			return err
		}
		finished = true
		finalText := text.String()
		if err := writeEvent("response.output_text.done", responsesTextDoneEvent{Type: "response.output_text.done", SequenceNumber: sequence, ItemID: messageID, OutputIndex: 0, ContentIndex: 0, Text: finalText, Logprobs: []any{}}); err != nil {
			return err
		}
		sequence++
		part := ResponsesOutputContent{Type: "output_text", Text: finalText, Annotations: []any{}, Logprobs: []any{}}
		if err := writeEvent("response.content_part.done", responsesContentPartEvent{Type: "response.content_part.done", SequenceNumber: sequence, ItemID: messageID, OutputIndex: 0, ContentIndex: 0, Part: part}); err != nil {
			return err
		}
		sequence++
		item := completedOutputItem(messageID, finalText)
		if err := writeEvent("response.output_item.done", responsesOutputItemEvent{Type: "response.output_item.done", SequenceNumber: sequence, OutputIndex: 0, Item: item}); err != nil {
			return err
		}
		sequence++
		completed := float64(time.Now().UnixMilli()) / 1000
		result := completedResponse(responseID, messageID, previousResponseID, created, completed, responseModel, finalText, metadata.Snapshot())
		var persistErr error
		if storeResponse {
			persistErr = h.responseContinuationStore().PutResponse(responseID, conversationID, assistantMessageID, result, storedInputItems)
		} else {
			persistErr = h.responseContinuationStore().Put(responseID, conversationID, assistantMessageID)
		}
		if persistErr != nil {
			slog.Error("response_state_persist_failed", "error", persistErr)
		}
		if localConversationID != "" {
			if err := h.appendResponseConversation(localConversationID, conversationInput, finalText, conversationID, assistantMessageID); err != nil {
				slog.Error("conversation_append_failed", "error", err)
			}
		}
		if err := writeEvent("response.completed", responsesLifecycleEvent{Type: "response.completed", SequenceNumber: sequence, Response: result}); err != nil {
			return err
		}
		sequence++
		return nil
	}

	err := h.Backend.Stream(r.Context(), backendReq, func(ev chatgpt.Event) error {
		applyEventHeaders(w, ev)
		metadata.Update(ev)
		if strings.TrimSpace(ev.ResolvedModel) != "" {
			responseModel = strings.TrimSpace(ev.ResolvedModel)
		}
		if strings.TrimSpace(ev.ConversationID) != "" {
			conversationID = strings.TrimSpace(ev.ConversationID)
		}
		if strings.TrimSpace(ev.AssistantMessageID) != "" {
			assistantMessageID = strings.TrimSpace(ev.AssistantMessageID)
		}
		if ev.Done {
			return finish()
		}
		if ev.Text == "" {
			return nil
		}
		if err := start(); err != nil {
			return err
		}
		text.WriteString(ev.Text)
		event := responsesTextDeltaEvent{
			Type:           "response.output_text.delta",
			SequenceNumber: sequence,
			ItemID:         messageID,
			OutputIndex:    0,
			ContentIndex:   0,
			Delta:          ev.Text,
			Logprobs:       []any{},
			GPTWeb:         metadata.Consume(),
		}
		sequence++
		return writeEvent("response.output_text.delta", event)
	})
	if err == nil {
		if !finished {
			_ = finish()
		}
		return
	}
	if !started {
		h.backendError(w, err)
		return
	}
	_ = writeEvent("error", responsesStreamError{Type: "error", Code: backendErrorType(err), Message: err.Error()})
}

func writeNamedSSE(w http.ResponseWriter, eventType string, value any) error {
	buf := sseBufferPool.Get().(*bytes.Buffer)
	defer sseBufferPool.Put(buf)
	buf.Reset()
	buf.WriteString("event: ")
	buf.WriteString(eventType)
	buf.WriteString("\ndata: ")
	// Encode appends one newline; adding another reproduces this writer's
	// exact "event: ...\ndata: {...}\n\n" framing.
	if err := json.NewEncoder(buf).Encode(value); err != nil {
		return err
	}
	buf.WriteByte('\n')
	_, err := w.Write(buf.Bytes())
	return err
}
