package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

const storedChatsNamespace = "chat_completions"

type storedChatInput struct {
	Store    bool
	Messages []Message
	Metadata map[string]string
}

type storedChatRecord struct {
	Response ChatCompletionResponse `json:"response"`
	Messages []Message              `json:"messages"`
}

type storedChatList struct {
	Object  string                   `json:"object"`
	Data    []ChatCompletionResponse `json:"data"`
	FirstID *string                  `json:"first_id"`
	LastID  *string                  `json:"last_id"`
	HasMore bool                     `json:"has_more"`
}

type storedChatMessage struct {
	ID           string `json:"id"`
	Object       string `json:"object"`
	CreatedAt    int64  `json:"created_at"`
	CompletionID string `json:"completion_id"`
	Role         string `json:"role"`
	Content      any    `json:"content"`
}

func (h Handler) storeChatCompletion(response ChatCompletionResponse, messages []Message, metadata map[string]string) error {
	if h.Local == nil {
		return errors.New("local API storage is not configured")
	}
	response.Metadata = nonNilMetadata(metadata)
	return h.Local.Write(storedChatsNamespace, response.ID, storedChatRecord{Response: response, Messages: append([]Message(nil), messages...)})
}

func (h Handler) listStoredChatCompletions(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	limit, order, after, err := listParameters(r, 20, 100)
	if err != nil {
		writeContractError(w, err)
		return
	}
	ids, err := h.Local.List(storedChatsNamespace)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "chat_completion_storage_error", "failed to list stored chat completions")
		return
	}
	items := make([]ChatCompletionResponse, 0, len(ids))
	for _, id := range ids {
		var record storedChatRecord
		if ok, err := h.Local.Read(storedChatsNamespace, id, &record); err != nil {
			writeError(w, http.StatusInternalServerError, "chat_completion_storage_error", "failed to read stored chat completion")
			return
		} else if ok {
			items = append(items, record.Response)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if order == "asc" {
			return items[i].Created < items[j].Created
		}
		return items[i].Created > items[j].Created
	})
	if after != "" {
		index := -1
		for i := range items {
			if items[i].ID == after {
				index = i
				break
			}
		}
		if index < 0 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_cursor", "after", "after does not identify a stored chat completion")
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
		first, last := items[0].ID, items[len(items)-1].ID
		firstID, lastID = &first, &last
	}
	writeJSON(w, http.StatusOK, storedChatList{Object: "list", Data: items, FirstID: firstID, LastID: lastID, HasMore: hasMore})
}

func (h Handler) retrieveStoredChatCompletion(w http.ResponseWriter, r *http.Request) {
	record, ok := h.getStoredChat(w, r.PathValue("completion_id"))
	if ok {
		writeJSON(w, http.StatusOK, record.Response)
	}
}

func (h Handler) updateStoredChatCompletion(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	var request struct {
		Metadata map[string]string `json:"metadata"`
	}
	if err := decodeStrictJSON(w, r, &request, 1<<20); err != nil {
		writeContractError(w, err)
		return
	}
	if err := validateMetadata(request.Metadata); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "metadata", err.Error())
		return
	}
	id := strings.TrimSpace(r.PathValue("completion_id"))
	var response ChatCompletionResponse
	_, err := h.Local.Mutate(storedChatsNamespace, id, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var record storedChatRecord
		if err := json.Unmarshal(existing, &record); err != nil {
			return nil, false, err
		}
		record.Response.Metadata = nonNilMetadata(request.Metadata)
		response = record.Response
		data, err := json.Marshal(record)
		return data, false, err
	})
	if errors.Is(err, osErrNotExist) {
		writeStoredChatNotFound(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "chat_completion_storage_error", "failed to update stored chat completion")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (h Handler) deleteStoredChatCompletion(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("completion_id"))
	deleted, err := h.Local.Delete(storedChatsNamespace, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "chat_completion_storage_error", "failed to delete stored chat completion")
		return
	}
	if !deleted {
		writeStoredChatNotFound(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "object": "chat.completion.deleted", "deleted": true})
}

func (h Handler) listStoredChatMessages(w http.ResponseWriter, r *http.Request) {
	record, ok := h.getStoredChat(w, r.PathValue("completion_id"))
	if !ok {
		return
	}
	if len(r.URL.Query()) != 0 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "query", "message list query parameters are not supported")
		return
	}
	messages := make([]storedChatMessage, 0, len(record.Messages)+1)
	for index, message := range record.Messages {
		messages = append(messages, storedChatMessage{
			ID: fmt.Sprintf("msg_%s_%d", strings.TrimPrefix(record.Response.ID, "chatcmpl-"), index), Object: "chat.completion.message",
			CreatedAt: record.Response.Created, CompletionID: record.Response.ID, Role: message.Role, Content: message.Content,
		})
	}
	if len(record.Response.Choices) != 0 && record.Response.Choices[0].Message != nil {
		message := record.Response.Choices[0].Message
		messages = append(messages, storedChatMessage{ID: "msg_" + strings.TrimPrefix(record.Response.ID, "chatcmpl-"), Object: "chat.completion.message", CreatedAt: record.Response.Created, CompletionID: record.Response.ID, Role: message.Role, Content: message.Content})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": messages, "first_id": firstStoredMessageID(messages), "last_id": lastStoredMessageID(messages), "has_more": false})
}

func (h Handler) getStoredChat(w http.ResponseWriter, id string) (storedChatRecord, bool) {
	if !h.requireLocalStore(w) {
		return storedChatRecord{}, false
	}
	var record storedChatRecord
	ok, err := h.Local.Read(storedChatsNamespace, strings.TrimSpace(id), &record)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "chat_completion_storage_error", "failed to read stored chat completion")
		return storedChatRecord{}, false
	}
	if !ok {
		writeStoredChatNotFound(w)
		return storedChatRecord{}, false
	}
	return record, true
}

func writeStoredChatNotFound(w http.ResponseWriter) {
	writeParamError(w, http.StatusNotFound, "invalid_request_error", "chat_completion_not_found", "completion_id", "The stored chat completion does not exist or was deleted.")
}

func firstStoredMessageID(messages []storedChatMessage) *string {
	if len(messages) == 0 {
		return nil
	}
	value := messages[0].ID
	return &value
}

func lastStoredMessageID(messages []storedChatMessage) *string {
	if len(messages) == 0 {
		return nil
	}
	value := messages[len(messages)-1].ID
	return &value
}
