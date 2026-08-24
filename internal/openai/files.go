package openai

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func (h Handler) createFile(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil {
		writeError(w, http.StatusNotImplemented, "file_storage_unavailable", "local file storage is not configured")
		return
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_multipart", "file", "invalid multipart file request")
		return
	}
	defer r.MultipartForm.RemoveAll()
	for name := range r.MultipartForm.Value {
		if name != "purpose" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown request parameter %q", name))
			return
		}
	}
	for name := range r.MultipartForm.File {
		if name != "file" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown request parameter %q", name))
			return
		}
	}
	files := r.MultipartForm.File["file"]
	if len(files) != 1 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "file", "exactly one file is required")
		return
	}
	header := files[0]
	if header.Size <= 0 || header.Size > maxFileBytes {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "file", "file must be between 1 byte and 25 MiB")
		return
	}
	file, err := header.Open()
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "file", "file could not be opened")
		return
	}
	defer file.Close()
	probe := make([]byte, 512)
	n, err := io.ReadFull(file, probe)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "file", "file could not be read")
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "file", "file could not be rewound")
		return
	}
	object, err := h.Files.PutReader(header.Filename, r.FormValue("purpose"), http.DetectContentType(probe[:n]), header.Size, file)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "file", err.Error())
		return
	}
	w.Header().Set("X-GPTWeb-Storage", "local")
	writeJSON(w, http.StatusOK, object)
}

func (h Handler) listFiles(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil {
		writeError(w, http.StatusNotImplemented, "file_storage_unavailable", "local file storage is not configured")
		return
	}
	for name := range r.URL.Query() {
		if name != "purpose" && name != "limit" && name != "after" && name != "order" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown query parameter %q", name))
			return
		}
	}
	files, err := h.Files.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "file_storage_error", "local file metadata could not be read")
		return
	}
	purpose := strings.TrimSpace(r.URL.Query().Get("purpose"))
	if purpose != "" {
		filtered := files[:0]
		for _, file := range files {
			if file.Purpose == purpose {
				filtered = append(filtered, file)
			}
		}
		files = filtered
	}
	order := strings.TrimSpace(r.URL.Query().Get("order"))
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "order", "order must be asc or desc")
		return
	}
	if order == "asc" {
		sort.Slice(files, func(i, j int) bool { return files[i].CreatedAt < files[j].CreatedAt })
	}
	if after := strings.TrimSpace(r.URL.Query().Get("after")); after != "" {
		found := -1
		for index := range files {
			if files[index].ID == after {
				found = index
				break
			}
		}
		if found < 0 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_cursor", "after", "after does not identify a file in this list")
			return
		}
		files = files[found+1:]
	}
	limit := 10000
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 10000 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "limit", "limit must be between 1 and 10000")
			return
		}
		limit = parsed
	}
	hasMore := len(files) > limit
	if hasMore {
		files = files[:limit]
	}
	var firstID, lastID *string
	if len(files) != 0 {
		first, last := files[0].ID, files[len(files)-1].ID
		firstID, lastID = &first, &last
	}
	w.Header().Set("X-GPTWeb-Storage", "local")
	writeJSON(w, http.StatusOK, FileList{Object: "list", Data: files, FirstID: firstID, LastID: lastID, HasMore: hasMore})
}

func (h Handler) retrieveFile(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil {
		writeError(w, http.StatusNotImplemented, "file_storage_unavailable", "local file storage is not configured")
		return
	}
	if r.URL.RawQuery != "" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", "query", "file retrieval query parameters are not supported")
		return
	}
	object, ok, err := h.Files.Get(r.PathValue("file_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "file_storage_error", "local file metadata could not be read")
		return
	}
	if !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "The file does not exist or was deleted.")
		return
	}
	w.Header().Set("X-GPTWeb-Storage", "local")
	writeJSON(w, http.StatusOK, object)
}

func (h Handler) deleteFile(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil {
		writeError(w, http.StatusNotImplemented, "file_storage_unavailable", "local file storage is not configured")
		return
	}
	ok, err := h.Files.Delete(r.PathValue("file_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "file_storage_error", "local file could not be deleted")
		return
	}
	if !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "The file does not exist or was deleted.")
		return
	}
	w.Header().Set("X-GPTWeb-Storage", "local")
	writeJSON(w, http.StatusOK, DeletedFile{ID: r.PathValue("file_id"), Object: "file", Deleted: true})
}

func (h Handler) fileContent(w http.ResponseWriter, r *http.Request) {
	if h.Files == nil {
		writeError(w, http.StatusNotImplemented, "file_storage_unavailable", "local file storage is not configured")
		return
	}
	object, file, ok, err := h.Files.OpenContent(r.PathValue("file_id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "file_storage_error", "local file content could not be read")
		return
	}
	if !ok {
		writeParamError(w, http.StatusNotFound, "invalid_request_error", "file_not_found", "file_id", "The file does not exist or was deleted.")
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", object.MIMEType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", strings.ReplaceAll(object.Filename, "\"", "")))
	w.Header().Set("X-GPTWeb-Storage", "local")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}
