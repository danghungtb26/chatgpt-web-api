package openai

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

// visionAnalyze is a Discord-bot-friendly convenience endpoint. It exposes the
// same multimodal chat path as Chat Completions without forcing clients to
// create data URLs or a nested content-parts array.
func (h Handler) visionAnalyze(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_multipart", "image", "invalid multipart vision request")
		return
	}
	defer r.MultipartForm.RemoveAll()
	allowed := map[string]bool{"prompt": true, "model": true, "stream": true}
	for name := range r.MultipartForm.Value {
		if !allowed[name] {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown request parameter %q", name))
			return
		}
	}
	for name := range r.MultipartForm.File {
		if name != "image" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown request parameter %q", name))
			return
		}
	}
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	if prompt == "" || len(prompt) > 32000 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "prompt", "prompt must contain 1 to 32000 characters")
		return
	}
	stream := false
	if raw := strings.TrimSpace(r.FormValue("stream")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "stream", "stream must be true or false")
			return
		}
		stream = parsed
	}
	files := r.MultipartForm.File["image"]
	if len(files) == 0 || len(files) > 10 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "image", "between 1 and 10 image files are required")
		return
	}
	attachments := make([]chatgpt.Attachment, 0, len(files))
	var total int64
	for index, header := range files {
		attachment, size, err := imageAttachment(header, index)
		if err != nil {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "image", err.Error())
			return
		}
		total += size
		if total > maxImageEditBytes {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "image", "image files exceed the 20 MiB total limit")
			return
		}
		attachments = append(attachments, attachment)
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		model = "auto"
	}
	backendRequest, err := requestForBackend(r, model, []chatgpt.Turn{{Role: "user", Text: prompt}})
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	backendRequest.Attachments = attachments
	id := "chatcmpl-vision-" + fmt.Sprint(time.Now().UnixNano())
	created := time.Now().Unix()
	if stream {
		h.stream(w, r, id, created, backendRequest)
		return
	}
	h.chatCompletionResult(w, r, id, created, model, backendRequest)
}

func (h Handler) chatCompletionResult(w http.ResponseWriter, r *http.Request, id string, created int64, model string, request chatgpt.Request) {
	var text strings.Builder
	responseModel := model
	var metadata gptwebMetadataState
	err := h.Backend.Stream(r.Context(), request, func(event chatgpt.Event) error {
		applyEventHeaders(w, event)
		metadata.Update(event)
		if strings.TrimSpace(event.ResolvedModel) != "" {
			responseModel = strings.TrimSpace(event.ResolvedModel)
		}
		text.WriteString(event.Text)
		return nil
	})
	if err != nil {
		h.backendError(w, err)
		return
	}
	finish := "stop"
	writeJSON(w, http.StatusOK, ChatCompletionResponse{
		ID: id, Object: "chat.completion", Created: created, Model: responseModel,
		Choices: []Choice{{Index: 0, Message: &ResponseMsg{Role: "assistant", Content: text.String()}, FinishReason: &finish}},
		GPTWeb:  metadata.Snapshot(),
	})
}
