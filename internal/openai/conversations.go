package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

const conversationsNamespace = "conversations"

type Conversation struct {
	ID        string             `json:"id"`
	Object    string             `json:"object"`
	CreatedAt int64              `json:"created_at"`
	Metadata  map[string]string  `json:"metadata"`
	Items     []ConversationItem `json:"-"`
}

type conversationRecord struct {
	Conversation
	Items              []ConversationItem `json:"items"`
	WebConversationID  string             `json:"web_conversation_id,omitempty"`
	WebParentMessageID string             `json:"web_parent_message_id,omitempty"`
}

type ConversationItem struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Role      string `json:"role,omitempty"`
	Status    string `json:"status,omitempty"`
	Content   any    `json:"content,omitempty"`
	CreatedAt int64  `json:"created_at,omitempty"`
}

type conversationItemList struct {
	Object  string             `json:"object"`
	Data    []ConversationItem `json:"data"`
	FirstID *string            `json:"first_id"`
	LastID  *string            `json:"last_id"`
	HasMore bool               `json:"has_more"`
}

func (h Handler) createConversation(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	var request struct {
		Metadata map[string]string  `json:"metadata"`
		Items    []ConversationItem `json:"items"`
	}
	if err := decodeStrictJSON(w, r, &request, 4<<20); err != nil {
		writeContractError(w, err)
		return
	}
	if err := validateMetadata(request.Metadata); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "metadata", err.Error())
		return
	}
	items, err := prepareConversationItems(request.Items)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "items", err.Error())
		return
	}
	id, err := newLocalID("conv_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "server_error", "failed to generate conversation ID")
		return
	}
	record := conversationRecord{Conversation: Conversation{ID: id, Object: "conversation", CreatedAt: time.Now().Unix(), Metadata: nonNilMetadata(request.Metadata)}, Items: items}
	if err := h.Local.Write(conversationsNamespace, id, record); err != nil {
		writeError(w, http.StatusInternalServerError, "conversation_storage_error", "failed to store conversation")
		return
	}
	w.Header().Set("X-GPTWeb-Storage", "local")
	writeJSON(w, http.StatusOK, record.Conversation)
}

func (h Handler) retrieveConversation(w http.ResponseWriter, r *http.Request) {
	record, ok := h.getConversation(w, r.PathValue("conversation_id"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, record.Conversation)
}

func (h Handler) updateConversation(w http.ResponseWriter, r *http.Request) {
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
	id := strings.TrimSpace(r.PathValue("conversation_id"))
	var updated Conversation
	_, err := h.Local.Mutate(conversationsNamespace, id, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var record conversationRecord
		if err := json.Unmarshal(existing, &record); err != nil {
			return nil, false, err
		}
		record.Metadata = nonNilMetadata(request.Metadata)
		updated = record.Conversation
		data, err := json.Marshal(record)
		return data, false, err
	})
	if errors.Is(err, osErrNotExist) {
		writeConversationNotFound(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "conversation_storage_error", "failed to update conversation")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h Handler) deleteConversation(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("conversation_id"))
	deleted, err := h.Local.Delete(conversationsNamespace, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "conversation_storage_error", "failed to delete conversation")
		return
	}
	if !deleted {
		writeConversationNotFound(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "object": "conversation.deleted", "deleted": true})
}

func (h Handler) createConversationItems(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	var request struct {
		Items []ConversationItem `json:"items"`
	}
	if err := decodeStrictJSON(w, r, &request, 4<<20); err != nil {
		writeContractError(w, err)
		return
	}
	items, err := prepareConversationItems(request.Items)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "items", err.Error())
		return
	}
	id := strings.TrimSpace(r.PathValue("conversation_id"))
	_, err = h.Local.Mutate(conversationsNamespace, id, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var record conversationRecord
		if err := json.Unmarshal(existing, &record); err != nil {
			return nil, false, err
		}
		if len(record.Items)+len(items) > 10000 {
			return nil, false, errors.New("conversation item limit exceeded")
		}
		record.Items = append(record.Items, items...)
		data, err := json.Marshal(record)
		return data, false, err
	})
	if errors.Is(err, osErrNotExist) {
		writeConversationNotFound(w)
		return
	}
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "items", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, conversationItemPage(items, 100))
}

func (h Handler) listConversationItems(w http.ResponseWriter, r *http.Request) {
	record, ok := h.getConversation(w, r.PathValue("conversation_id"))
	if !ok {
		return
	}
	items := append([]ConversationItem(nil), record.Items...)
	limit, order, after, err := listParameters(r, 20, 100)
	if err != nil {
		writeContractError(w, err)
		return
	}
	if order == "desc" {
		sort.SliceStable(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	}
	if after != "" {
		index := -1
		for i := range items {
			if items[i].ID == after {
				index = i
				break
			}
		}
		if index < 0 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_cursor", "after", "after does not identify an item in this conversation")
			return
		}
		items = items[index+1:]
	}
	writeJSON(w, http.StatusOK, conversationItemPage(items, limit))
}

func (h Handler) retrieveConversationItem(w http.ResponseWriter, r *http.Request) {
	record, ok := h.getConversation(w, r.PathValue("conversation_id"))
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("item_id"))
	for _, item := range record.Items {
		if item.ID == id {
			writeJSON(w, http.StatusOK, item)
			return
		}
	}
	writeParamError(w, http.StatusNotFound, "invalid_request_error", "conversation_item_not_found", "item_id", "The conversation item does not exist or was deleted.")
}

func (h Handler) deleteConversationItem(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	conversationID := strings.TrimSpace(r.PathValue("conversation_id"))
	itemID := strings.TrimSpace(r.PathValue("item_id"))
	found := false
	_, err := h.Local.Mutate(conversationsNamespace, conversationID, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var record conversationRecord
		if err := json.Unmarshal(existing, &record); err != nil {
			return nil, false, err
		}
		kept := record.Items[:0]
		for _, item := range record.Items {
			if item.ID == itemID {
				found = true
				continue
			}
			kept = append(kept, item)
		}
		record.Items = kept
		data, err := json.Marshal(record)
		return data, false, err
	})
	if errors.Is(err, osErrNotExist) {
		writeConversationNotFound(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "conversation_storage_error", "failed to delete conversation item")
		return
	}
	if !found {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "conversation_item_not_found", "item_id", "The conversation item does not exist or was deleted.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": itemID, "object": "conversation.item.deleted", "deleted": true})
}

var osErrNotExist = errors.New("local record does not exist")

func (h Handler) getConversation(w http.ResponseWriter, id string) (conversationRecord, bool) {
	if !h.requireLocalStore(w) {
		return conversationRecord{}, false
	}
	var record conversationRecord
	ok, err := h.Local.Read(conversationsNamespace, strings.TrimSpace(id), &record)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "conversation_storage_error", "failed to read conversation")
		return conversationRecord{}, false
	}
	if !ok {
		writeConversationNotFound(w)
		return conversationRecord{}, false
	}
	return record, true
}

func (h Handler) requireLocalStore(w http.ResponseWriter) bool {
	if h.Local != nil {
		return true
	}
	writeError(w, http.StatusNotImplemented, "local_storage_unavailable", "local API storage is not configured")
	return false
}

func writeConversationNotFound(w http.ResponseWriter) {
	writeParamError(w, http.StatusNotFound, "invalid_request_error", "conversation_not_found", "conversation_id", "The conversation does not exist or was deleted.")
}

func prepareConversationItems(items []ConversationItem) ([]ConversationItem, error) {
	if len(items) > 100 {
		return nil, errors.New("at most 100 items may be added per request")
	}
	now := time.Now().Unix()
	out := make([]ConversationItem, len(items))
	for index, item := range items {
		if item.Type == "" {
			item.Type = "message"
		}
		if item.Type != "message" {
			return nil, fmt.Errorf("item %d: only type=message is supported", index)
		}
		if item.Role != "user" && item.Role != "assistant" && item.Role != "system" && item.Role != "developer" {
			return nil, fmt.Errorf("item %d: unsupported role %q", index, item.Role)
		}
		if item.Content == nil {
			return nil, fmt.Errorf("item %d: content is required", index)
		}
		if item.ID == "" {
			id, err := newLocalID("msg_")
			if err != nil {
				return nil, err
			}
			item.ID = id
		}
		if item.Status == "" {
			item.Status = "completed"
		}
		item.CreatedAt = now + int64(index)
		out[index] = item
	}
	return out, nil
}

func validateMetadata(metadata map[string]string) error {
	if len(metadata) > 16 {
		return errors.New("metadata may contain at most 16 entries")
	}
	for key, value := range metadata {
		if strings.TrimSpace(key) == "" || len(key) > 64 || len(value) > 512 {
			return errors.New("metadata keys must be 1-64 characters and values at most 512 characters")
		}
	}
	return nil
}

func nonNilMetadata(metadata map[string]string) map[string]string {
	if metadata == nil {
		return map[string]string{}
	}
	return metadata
}

func conversationItemPage(items []ConversationItem, limit int) conversationItemList {
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	var firstID, lastID *string
	if len(items) != 0 {
		first, last := items[0].ID, items[len(items)-1].ID
		firstID, lastID = &first, &last
	}
	return conversationItemList{Object: "list", Data: items, FirstID: firstID, LastID: lastID, HasMore: hasMore}
}

func listParameters(r *http.Request, defaultLimit, maxLimit int) (int, string, string, error) {
	for name := range r.URL.Query() {
		if name != "limit" && name != "order" && name != "after" {
			return 0, "", "", unsupportedParam(name, fmt.Sprintf("unknown query parameter %q", name), "unknown_parameter")
		}
	}
	limit := defaultLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxLimit {
			return 0, "", "", invalidParam("limit", fmt.Sprintf("limit must be between 1 and %d", maxLimit))
		}
		limit = parsed
	}
	order := strings.TrimSpace(r.URL.Query().Get("order"))
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		return 0, "", "", invalidParam("order", "order must be asc or desc")
	}
	return limit, order, strings.TrimSpace(r.URL.Query().Get("after")), nil
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, destination any, maxBytes int64) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return &requestContractError{Code: "invalid_json", Message: "invalid JSON request: " + err.Error()}
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return &requestContractError{Code: "invalid_json", Message: err.Error()}
	}
	return nil
}

func responsesConversationID(raw json.RawMessage) (string, error) {
	if !rawJSONSet(raw) {
		return "", nil
	}
	var id string
	if err := json.Unmarshal(raw, &id); err == nil {
		if strings.HasPrefix(id, "conv_") {
			return id, nil
		}
		return "", errors.New("conversation must be a valid conv_ ID")
	}
	var reference struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &reference); err != nil || !strings.HasPrefix(reference.ID, "conv_") {
		return "", errors.New("conversation must be a conv_ ID string or an object containing id")
	}
	return reference.ID, nil
}

func (h Handler) localConversationTurns(ctx context.Context, id string) ([]chatgpt.Turn, []chatgpt.Attachment, conversationRecord, error) {
	if h.Local == nil {
		return nil, nil, conversationRecord{}, errors.New("local conversation storage is not configured")
	}
	var record conversationRecord
	ok, err := h.Local.Read(conversationsNamespace, id, &record)
	if err != nil {
		return nil, nil, record, err
	}
	if !ok {
		return nil, nil, record, errors.New("conversation does not exist or was deleted")
	}
	messages := make([]Message, 0, len(record.Items))
	for _, item := range record.Items {
		if item.Type == "message" {
			messages = append(messages, Message{Role: item.Role, Content: item.Content})
		}
	}
	if len(messages) == 0 {
		return nil, nil, record, nil
	}
	turns, attachments, err := toTurns(ctx, messages)
	return turns, attachments, record, err
}

func (h Handler) appendResponseConversation(id string, input any, output, webID, parentID string) error {
	if h.Local == nil {
		return errors.New("local conversation storage is not configured")
	}
	items, err := prepareConversationItems([]ConversationItem{
		{Type: "message", Role: "user", Content: input},
		{Type: "message", Role: "assistant", Content: output},
	})
	if err != nil {
		return err
	}
	_, err = h.Local.Mutate(conversationsNamespace, id, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var record conversationRecord
		if err := json.Unmarshal(existing, &record); err != nil {
			return nil, false, err
		}
		record.Items = append(record.Items, items...)
		if webID != "" && parentID != "" {
			record.WebConversationID = webID
			record.WebParentMessageID = parentID
		}
		data, err := json.Marshal(record)
		return data, false, err
	})
	return err
}
