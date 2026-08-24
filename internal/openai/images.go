package openai

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

const maxImageEditBytes = 20 << 20

var imageMIMEs = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

func (h Handler) imageEdits(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_multipart", "image", "invalid multipart image edit request")
		return
	}
	defer r.MultipartForm.RemoveAll()
	allowed := map[string]bool{"prompt": true, "model": true, "n": true, "response_format": true}
	for name := range r.MultipartForm.Value {
		if !allowed[name] {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", name, fmt.Sprintf("%s is not supported by the ChatGPT Web transport", name))
			return
		}
	}
	for name := range r.MultipartForm.File {
		if name != "image" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", name, fmt.Sprintf("%s is not supported by the ChatGPT Web transport", name))
			return
		}
	}
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	if prompt == "" || len(prompt) > 32000 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "prompt", "prompt must contain 1 to 32000 characters")
		return
	}
	if raw := strings.TrimSpace(r.FormValue("n")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n != 1 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "n", "only n=1 is supported")
			return
		}
	}
	if format := strings.TrimSpace(r.FormValue("response_format")); format != "" && format != "b64_json" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "response_format", "only response_format=b64_json is supported")
		return
	}
	files := r.MultipartForm.File["image"]
	if len(files) == 0 || len(files) > 10 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "image", "between 1 and 10 image files are required")
		return
	}
	attachments := make([]chatgpt.Attachment, 0, len(files))
	total := int64(0)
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
	generator, ok := h.Backend.(interface {
		GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "image_edit_unavailable", "the configured backend does not support image editing")
		return
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		model = "auto"
	}
	result, err := generator.GenerateImage(r.Context(), chatgpt.ImageGenerationRequest{Model: model, Prompt: prompt, N: 1, Attachments: attachments})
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

func (h Handler) imageVariations(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_multipart", "image", "invalid multipart image variation request")
		return
	}
	defer r.MultipartForm.RemoveAll()
	for name := range r.MultipartForm.Value {
		if name != "model" && name != "n" && name != "response_format" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", name, fmt.Sprintf("%s is not supported", name))
			return
		}
	}
	for name := range r.MultipartForm.File {
		if name != "image" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", name, fmt.Sprintf("%s is not supported", name))
			return
		}
	}
	if raw := strings.TrimSpace(r.FormValue("n")); raw != "" && raw != "1" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "n", "only n=1 is supported")
		return
	}
	if format := strings.TrimSpace(r.FormValue("response_format")); format != "" && format != "b64_json" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unsupported_parameter", "response_format", "only response_format=b64_json is supported")
		return
	}
	files := r.MultipartForm.File["image"]
	if len(files) != 1 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "image", "exactly one image file is required")
		return
	}
	attachment, _, err := imageAttachment(files[0], 0)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "image", err.Error())
		return
	}
	generator, ok := h.Backend.(interface {
		GenerateImage(context.Context, chatgpt.ImageGenerationRequest) (chatgpt.ImageGenerationResult, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "image_variation_unavailable", "the configured backend does not support image variations")
		return
	}
	model := strings.TrimSpace(r.FormValue("model"))
	if model == "" {
		model = "auto"
	}
	result, err := generator.GenerateImage(r.Context(), chatgpt.ImageGenerationRequest{
		Model: model, Prompt: "Create one high-quality variation of the supplied image. Preserve its main subject and intent while changing composition and visual details.", N: 1,
		Attachments: []chatgpt.Attachment{attachment},
	})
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

func imageAttachment(header *multipart.FileHeader, index int) (chatgpt.Attachment, int64, error) {
	if header.Size <= 0 || header.Size > maxImageEditBytes {
		return chatgpt.Attachment{}, 0, fmt.Errorf("image file size is invalid")
	}
	file, err := header.Open()
	if err != nil {
		return chatgpt.Attachment{}, 0, fmt.Errorf("image file could not be opened")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxImageEditBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxImageEditBytes {
		return chatgpt.Attachment{}, 0, fmt.Errorf("image file could not be read")
	}
	mimeType := http.DetectContentType(data)
	extension, ok := imageMIMEs[mimeType]
	if !ok {
		return chatgpt.Attachment{}, 0, fmt.Errorf("image must be PNG, JPEG, GIF, or WebP")
	}
	if supplied := strings.ToLower(filepath.Ext(header.Filename)); supplied != "" && supplied != extension && !(mimeType == "image/jpeg" && supplied == ".jpeg") {
		return chatgpt.Attachment{}, 0, fmt.Errorf("image filename extension does not match its content")
	}
	return chatgpt.Attachment{Name: fmt.Sprintf("image-%d%s", index+1, extension), MIMEType: mimeType, DataBase64: base64.StdEncoding.EncodeToString(data)}, int64(len(data)), nil
}
