package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const uploadsNamespace = "uploads"

type Upload struct {
	ID        string      `json:"id"`
	Object    string      `json:"object"`
	Bytes     int64       `json:"bytes"`
	CreatedAt int64       `json:"created_at"`
	ExpiresAt int64       `json:"expires_at"`
	Filename  string      `json:"filename"`
	Purpose   string      `json:"purpose"`
	Status    string      `json:"status"`
	MIMEType  string      `json:"mime_type"`
	File      *FileObject `json:"file,omitempty"`
}

type uploadPartRecord struct {
	ID        string `json:"id"`
	Object    string `json:"object"`
	CreatedAt int64  `json:"created_at"`
	UploadID  string `json:"upload_id"`
	Bytes     int64  `json:"bytes"`
	PathName  string `json:"-"`
}

type uploadRecord struct {
	Upload
	Parts map[string]uploadPartRecord `json:"parts"`
}

func (h Handler) createUpload(w http.ResponseWriter, r *http.Request) {
	if !h.requireUploadStores(w) {
		return
	}
	var request struct {
		Bytes    int64  `json:"bytes"`
		Filename string `json:"filename"`
		MIMEType string `json:"mime_type"`
		Purpose  string `json:"purpose"`
	}
	if err := decodeStrictJSON(w, r, &request, 1<<20); err != nil {
		writeContractError(w, err)
		return
	}
	request.Filename = strings.TrimSpace(request.Filename)
	request.MIMEType = strings.TrimSpace(request.MIMEType)
	request.Purpose = strings.TrimSpace(request.Purpose)
	if request.Bytes <= 0 || request.Bytes > maxFileBytes {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "bytes", "bytes must be between 1 and 26214400 (25 MiB)")
		return
	}
	if request.Filename == "" || len(request.Filename) > 255 || request.MIMEType == "" || len(request.MIMEType) > 128 || request.Purpose == "" || len(request.Purpose) > 64 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "filename", "filename, mime_type, and purpose are required")
		return
	}
	id, err := newLocalID("upload_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "server_error", "failed to generate upload ID")
		return
	}
	now := time.Now()
	record := uploadRecord{Upload: Upload{ID: id, Object: "upload", Bytes: request.Bytes, CreatedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix(), Filename: request.Filename, Purpose: request.Purpose, Status: "pending", MIMEType: request.MIMEType}, Parts: map[string]uploadPartRecord{}}
	if err := h.Local.Write(uploadsNamespace, id, record); err != nil {
		writeError(w, http.StatusInternalServerError, "upload_storage_error", "failed to create upload")
		return
	}
	writeJSON(w, http.StatusOK, record.Upload)
}

func (h Handler) addUploadPart(w http.ResponseWriter, r *http.Request) {
	if !h.requireUploadStores(w) {
		return
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_multipart", "data", "invalid multipart upload part request")
		return
	}
	defer r.MultipartForm.RemoveAll()
	if len(r.MultipartForm.Value) != 0 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", "form", "upload parts accept only the data file field")
		return
	}
	for name := range r.MultipartForm.File {
		if name != "data" {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "unknown_parameter", name, fmt.Sprintf("unknown request parameter %q", name))
			return
		}
	}
	files := r.MultipartForm.File["data"]
	if len(files) != 1 || files[0].Size <= 0 || files[0].Size > maxFileBytes {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "data", "exactly one non-empty part up to 25 MiB is required")
		return
	}
	uploadID := strings.TrimSpace(r.PathValue("upload_id"))
	partID, err := newLocalID("part_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "server_error", "failed to generate upload part ID")
		return
	}
	pathName := uploadID + "_" + partID + ".part"
	target, err := h.Local.Path("upload_parts", pathName)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upload_storage_error", "failed to allocate upload part")
		return
	}
	file, err := files[0].Open()
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "data", "upload part could not be opened")
		return
	}
	if err := writeAtomicReader(target, file, files[0].Size, 0o600); err != nil {
		file.Close()
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "data", "upload part could not be stored")
		return
	}
	file.Close()
	part := uploadPartRecord{ID: partID, Object: "upload.part", CreatedAt: time.Now().Unix(), UploadID: uploadID, Bytes: files[0].Size, PathName: pathName}
	_, err = h.Local.Mutate(uploadsNamespace, uploadID, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var record uploadRecord
		if err := json.Unmarshal(existing, &record); err != nil {
			return nil, false, err
		}
		if record.Status != "pending" || time.Now().Unix() >= record.ExpiresAt {
			return nil, false, errors.New("upload is not pending or has expired")
		}
		var total int64
		for _, stored := range record.Parts {
			total += stored.Bytes
		}
		if total+part.Bytes > record.Bytes {
			return nil, false, errors.New("upload parts exceed declared byte count")
		}
		if record.Parts == nil {
			record.Parts = map[string]uploadPartRecord{}
		}
		record.Parts[partID] = part
		data, err := json.Marshal(record)
		return data, false, err
	})
	if err != nil {
		_ = os.Remove(target)
		if errors.Is(err, osErrNotExist) {
			writeUploadNotFound(w)
			return
		}
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "data", err.Error())
		return
	}
	part.PathName = ""
	writeJSON(w, http.StatusOK, part)
}

func (h Handler) completeUpload(w http.ResponseWriter, r *http.Request) {
	if !h.requireUploadStores(w) {
		return
	}
	var request struct {
		PartIDs []string `json:"part_ids"`
	}
	if err := decodeStrictJSON(w, r, &request, 1<<20); err != nil {
		writeContractError(w, err)
		return
	}
	if len(request.PartIDs) == 0 || len(request.PartIDs) > 1000 {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "part_ids", "part_ids must contain 1 to 1000 IDs in assembly order")
		return
	}
	uploadID := strings.TrimSpace(r.PathValue("upload_id"))
	var record uploadRecord
	ok, err := h.Local.Read(uploadsNamespace, uploadID, &record)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upload_storage_error", "failed to read upload")
		return
	}
	if !ok {
		writeUploadNotFound(w)
		return
	}
	if record.Status != "pending" || time.Now().Unix() >= record.ExpiresAt {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "upload_id", "upload is not pending or has expired")
		return
	}
	readers := make([]io.Reader, 0, len(request.PartIDs))
	files := make([]*os.File, 0, len(request.PartIDs))
	var total int64
	seen := map[string]bool{}
	for _, partID := range request.PartIDs {
		part, exists := record.Parts[partID]
		if !exists || seen[partID] {
			closeFiles(files)
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "part_ids", "part_ids contains an unknown or duplicate part")
			return
		}
		seen[partID] = true
		pathName := part.PathName
		if pathName == "" {
			pathName = uploadID + "_" + partID + ".part"
		}
		path, _ := h.Local.Path("upload_parts", pathName)
		file, err := os.Open(path)
		if err != nil {
			closeFiles(files)
			writeError(w, http.StatusInternalServerError, "upload_storage_error", "an upload part is missing")
			return
		}
		files = append(files, file)
		readers = append(readers, file)
		total += part.Bytes
	}
	if total != record.Bytes {
		closeFiles(files)
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "part_ids", "assembled part bytes do not match the upload's declared bytes")
		return
	}
	object, err := h.Files.PutReader(record.Filename, record.Purpose, record.MIMEType, total, io.MultiReader(readers...))
	closeFiles(files)
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "part_ids", err.Error())
		return
	}
	record.Status = "completed"
	record.File = &object
	if err := h.Local.Write(uploadsNamespace, uploadID, record); err != nil {
		_, _ = h.Files.Delete(object.ID)
		writeError(w, http.StatusInternalServerError, "upload_storage_error", "failed to finalize upload")
		return
	}
	h.removeUploadParts(record)
	writeJSON(w, http.StatusOK, record.Upload)
}

func (h Handler) cancelUpload(w http.ResponseWriter, r *http.Request) {
	if !h.requireUploadStores(w) {
		return
	}
	uploadID := strings.TrimSpace(r.PathValue("upload_id"))
	var record uploadRecord
	ok, err := h.Local.Read(uploadsNamespace, uploadID, &record)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upload_storage_error", "failed to read upload")
		return
	}
	if !ok {
		writeUploadNotFound(w)
		return
	}
	if record.Status == "completed" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "upload_id", "completed uploads cannot be cancelled")
		return
	}
	record.Status = "cancelled"
	if err := h.Local.Write(uploadsNamespace, uploadID, record); err != nil {
		writeError(w, http.StatusInternalServerError, "upload_storage_error", "failed to cancel upload")
		return
	}
	h.removeUploadParts(record)
	writeJSON(w, http.StatusOK, record.Upload)
}

func (h Handler) removeUploadParts(record uploadRecord) {
	parts := make([]uploadPartRecord, 0, len(record.Parts))
	for _, part := range record.Parts {
		parts = append(parts, part)
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].ID < parts[j].ID })
	for _, part := range parts {
		pathName := part.PathName
		if pathName == "" {
			pathName = record.ID + "_" + part.ID + ".part"
		}
		if path, err := h.Local.Path("upload_parts", pathName); err == nil {
			_ = os.Remove(path)
		}
	}
}

func (h Handler) requireUploadStores(w http.ResponseWriter) bool {
	if h.Local != nil && h.Files != nil {
		return true
	}
	writeError(w, http.StatusNotImplemented, "upload_storage_unavailable", "Uploads API requires local API and file storage")
	return false
}

func writeUploadNotFound(w http.ResponseWriter) {
	writeParamError(w, http.StatusNotFound, "invalid_request_error", "upload_not_found", "upload_id", "The upload does not exist or has expired.")
}

func closeFiles(files []*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}
