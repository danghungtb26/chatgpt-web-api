package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"time"
)

const batchesNamespace = "batches"

var batchExecutionSlots = make(chan struct{}, 1)

type Batch struct {
	ID               string             `json:"id"`
	Object           string             `json:"object"`
	Endpoint         string             `json:"endpoint"`
	Errors           any                `json:"errors"`
	InputFileID      string             `json:"input_file_id"`
	CompletionWindow string             `json:"completion_window"`
	Status           string             `json:"status"`
	OutputFileID     *string            `json:"output_file_id"`
	ErrorFileID      *string            `json:"error_file_id"`
	CreatedAt        int64              `json:"created_at"`
	InProgressAt     *int64             `json:"in_progress_at"`
	ExpiresAt        *int64             `json:"expires_at"`
	FinalizingAt     *int64             `json:"finalizing_at"`
	CompletedAt      *int64             `json:"completed_at"`
	FailedAt         *int64             `json:"failed_at"`
	ExpiredAt        *int64             `json:"expired_at"`
	CancellingAt     *int64             `json:"cancelling_at"`
	CancelledAt      *int64             `json:"cancelled_at"`
	RequestCounts    BatchRequestCounts `json:"request_counts"`
	Metadata         map[string]string  `json:"metadata"`
}

type BatchRequestCounts struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
	Failed    int `json:"failed"`
}

type batchList struct {
	Object  string  `json:"object"`
	Data    []Batch `json:"data"`
	FirstID *string `json:"first_id"`
	LastID  *string `json:"last_id"`
	HasMore bool    `json:"has_more"`
}

type batchLine struct {
	CustomID string          `json:"custom_id"`
	Method   string          `json:"method"`
	URL      string          `json:"url"`
	Body     json.RawMessage `json:"body"`
}

func (h Handler) createBatch(w http.ResponseWriter, r *http.Request) {
	if !h.requireUploadStores(w) {
		return
	}
	var request struct {
		InputFileID      string            `json:"input_file_id"`
		Endpoint         string            `json:"endpoint"`
		CompletionWindow string            `json:"completion_window"`
		Metadata         map[string]string `json:"metadata"`
	}
	if err := decodeStrictJSON(w, r, &request, 1<<20); err != nil {
		writeContractError(w, err)
		return
	}
	if !batchEndpointAllowed(request.Endpoint) {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "endpoint", "endpoint must be /v1/chat/completions, /v1/responses, or /v1/completions")
		return
	}
	if request.CompletionWindow != "24h" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "completion_window", "only completion_window=24h is supported")
		return
	}
	if err := validateMetadata(request.Metadata); err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "metadata", err.Error())
		return
	}
	file, ok, err := h.Files.Get(strings.TrimSpace(request.InputFileID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "file_storage_error", "batch input file metadata could not be read")
		return
	}
	if !ok || file.Purpose != "batch" {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "input_file_id", "input_file_id must identify a local file with purpose=batch")
		return
	}
	id, err := newLocalID("batch_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "server_error", "failed to generate batch ID")
		return
	}
	now := time.Now().Unix()
	expires := now + int64((24 * time.Hour).Seconds())
	batch := Batch{ID: id, Object: "batch", Endpoint: request.Endpoint, Errors: nil, InputFileID: file.ID, CompletionWindow: "24h", Status: "validating", CreatedAt: now, ExpiresAt: &expires, Metadata: nonNilMetadata(request.Metadata)}
	if err := h.Local.Write(batchesNamespace, id, batch); err != nil {
		writeError(w, http.StatusInternalServerError, "batch_storage_error", "failed to store batch")
		return
	}
	go h.runBatch(id)
	writeJSON(w, http.StatusOK, batch)
}

func (h Handler) retrieveBatch(w http.ResponseWriter, r *http.Request) {
	batch, ok := h.getBatch(w, r.PathValue("batch_id"))
	if ok {
		writeJSON(w, http.StatusOK, batch)
	}
}

func (h Handler) listBatches(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	limit, order, after, err := listParameters(r, 20, 100)
	if err != nil {
		writeContractError(w, err)
		return
	}
	ids, err := h.Local.List(batchesNamespace)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "batch_storage_error", "failed to list batches")
		return
	}
	batches := make([]Batch, 0, len(ids))
	for _, id := range ids {
		var batch Batch
		if ok, err := h.Local.Read(batchesNamespace, id, &batch); err != nil {
			writeError(w, http.StatusInternalServerError, "batch_storage_error", "failed to read batch")
			return
		} else if ok {
			batches = append(batches, batch)
		}
	}
	sort.Slice(batches, func(i, j int) bool {
		if order == "asc" {
			return batches[i].CreatedAt < batches[j].CreatedAt
		}
		return batches[i].CreatedAt > batches[j].CreatedAt
	})
	if after != "" {
		index := -1
		for i := range batches {
			if batches[i].ID == after {
				index = i
				break
			}
		}
		if index < 0 {
			writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_cursor", "after", "after does not identify a batch")
			return
		}
		batches = batches[index+1:]
	}
	hasMore := len(batches) > limit
	if hasMore {
		batches = batches[:limit]
	}
	var firstID, lastID *string
	if len(batches) != 0 {
		first, last := batches[0].ID, batches[len(batches)-1].ID
		firstID, lastID = &first, &last
	}
	writeJSON(w, http.StatusOK, batchList{Object: "list", Data: batches, FirstID: firstID, LastID: lastID, HasMore: hasMore})
}

func (h Handler) cancelBatch(w http.ResponseWriter, r *http.Request) {
	if !h.requireLocalStore(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("batch_id"))
	var updated Batch
	_, err := h.Local.Mutate(batchesNamespace, id, func(existing []byte, exists bool) ([]byte, bool, error) {
		if !exists {
			return nil, false, osErrNotExist
		}
		var batch Batch
		if err := json.Unmarshal(existing, &batch); err != nil {
			return nil, false, err
		}
		if batch.Status == "completed" || batch.Status == "failed" || batch.Status == "cancelled" || batch.Status == "expired" {
			return nil, false, errors.New("batch is already terminal")
		}
		now := time.Now().Unix()
		batch.Status = "cancelling"
		batch.CancellingAt = &now
		updated = batch
		data, err := json.Marshal(batch)
		return data, false, err
	})
	if errors.Is(err, osErrNotExist) {
		writeBatchNotFound(w)
		return
	}
	if err != nil {
		writeParamError(w, http.StatusBadRequest, "invalid_request_error", "invalid_value", "batch_id", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h Handler) ResumeBatches() {
	if h.Local == nil || h.Files == nil {
		return
	}
	ids, err := h.Local.List(batchesNamespace)
	if err != nil {
		return
	}
	for _, id := range ids {
		var batch Batch
		if ok, err := h.Local.Read(batchesNamespace, id, &batch); err == nil && ok && (batch.Status == "validating" || batch.Status == "in_progress") {
			go h.runBatch(id)
		}
	}
}

func (h Handler) runBatch(id string) {
	batchExecutionSlots <- struct{}{}
	defer func() { <-batchExecutionSlots }()
	var batch Batch
	if ok, err := h.Local.Read(batchesNamespace, id, &batch); err != nil || !ok {
		return
	}
	if batch.Status == "cancelling" {
		h.finishCancelledBatch(batch)
		return
	}
	now := time.Now().Unix()
	batch.Status = "in_progress"
	batch.InProgressAt = &now
	_ = h.Local.Write(batchesNamespace, id, batch)
	_, input, ok, err := h.Files.OpenContent(batch.InputFileID)
	if err != nil || !ok {
		h.failBatch(batch, "batch input file could not be opened")
		return
	}
	defer input.Close()
	temporary, err := os.CreateTemp("", "gptweb2api-batch-*.jsonl")
	if err != nil {
		h.failBatch(batch, "batch output file could not be created")
		return
	}
	temporaryName := temporary.Name()
	defer temporary.Close()
	defer os.Remove(temporaryName)
	writer := bufio.NewWriterSize(temporary, 64<<10)
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		var current Batch
		if ok, _ := h.Local.Read(batchesNamespace, id, &current); ok && current.Status == "cancelling" {
			writer.Flush()
			temporary.Close()
			h.finishCancelledBatch(current)
			return
		}
		result, succeeded := h.executeBatchLine(batch, scanner.Bytes(), lineNumber)
		if _, err := writer.Write(result); err != nil || writer.WriteByte('\n') != nil {
			h.failBatch(batch, "batch output could not be written")
			return
		}
		batch.RequestCounts.Total++
		if succeeded {
			batch.RequestCounts.Completed++
		} else {
			batch.RequestCounts.Failed++
		}
		_ = h.Local.Write(batchesNamespace, id, batch)
	}
	if err := scanner.Err(); err != nil || lineNumber == 0 {
		h.failBatch(batch, "batch input must be non-empty JSONL with lines no larger than 4 MiB")
		return
	}
	finalizing := time.Now().Unix()
	batch.Status = "finalizing"
	batch.FinalizingAt = &finalizing
	_ = h.Local.Write(batchesNamespace, id, batch)
	if err := writer.Flush(); err != nil {
		h.failBatch(batch, "batch output could not be flushed")
		return
	}
	if err := temporary.Sync(); err != nil {
		h.failBatch(batch, "batch output could not be synced")
		return
	}
	info, err := temporary.Stat()
	if err != nil {
		h.failBatch(batch, "batch output size could not be read")
		return
	}
	if _, err := temporary.Seek(0, io.SeekStart); err != nil {
		h.failBatch(batch, "batch output could not be rewound")
		return
	}
	output, err := h.Files.PutReader("batch-"+id+"-output.jsonl", "batch_output", "application/jsonl", info.Size(), temporary)
	if err != nil {
		h.failBatch(batch, "batch output could not be stored")
		return
	}
	completed := time.Now().Unix()
	batch.Status = "completed"
	batch.CompletedAt = &completed
	batch.OutputFileID = &output.ID
	_ = h.Local.Write(batchesNamespace, id, batch)
}

func (h Handler) executeBatchLine(batch Batch, raw []byte, lineNumber int) ([]byte, bool) {
	var line batchLine
	if err := json.Unmarshal(raw, &line); err != nil || strings.TrimSpace(line.CustomID) == "" || strings.ToUpper(line.Method) != http.MethodPost || line.URL != batch.Endpoint || len(bytes.TrimSpace(line.Body)) == 0 {
		return batchErrorLine(line.CustomID, lineNumber, http.StatusBadRequest, "invalid_request_error", "invalid batch request line"), false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line.Body, &fields); err != nil {
		return batchErrorLine(line.CustomID, lineNumber, http.StatusBadRequest, "invalid_request_error", "body must be a JSON object"), false
	}
	if rawStream, ok := fields["stream"]; ok && string(bytes.TrimSpace(rawStream)) == "true" {
		return batchErrorLine(line.CustomID, lineNumber, http.StatusBadRequest, "invalid_request_error", "streaming is not supported inside batches"), false
	}
	request := httptest.NewRequest(http.MethodPost, line.URL, bytes.NewReader(line.Body)).WithContext(context.Background())
	recorder := httptest.NewRecorder()
	copy := h
	copy.APIKey = ""
	copy.Routes().ServeHTTP(recorder, request)
	response := map[string]any{
		"id": customBatchResponseID(batch.ID, lineNumber), "custom_id": line.CustomID,
		"response": map[string]any{"status_code": recorder.Code, "request_id": recorder.Header().Get("X-Request-ID"), "body": json.RawMessage(recorder.Body.Bytes())},
		"error":    nil,
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return batchErrorLine(line.CustomID, lineNumber, http.StatusInternalServerError, "server_error", "response could not be encoded"), false
	}
	return encoded, recorder.Code >= 200 && recorder.Code < 300
}

func batchErrorLine(customID string, lineNumber, status int, typ, message string) []byte {
	response := map[string]any{"id": customBatchResponseID("batch", lineNumber), "custom_id": customID, "response": map[string]any{"status_code": status, "request_id": "", "body": ErrorResponse{Error: APIError{Message: message, Type: typ}}}, "error": nil}
	encoded, _ := json.Marshal(response)
	return encoded
}

func customBatchResponseID(batchID string, lineNumber int) string {
	return fmt.Sprintf("batch_req_%s_%d", strings.TrimPrefix(batchID, "batch_"), lineNumber)
}

func (h Handler) failBatch(batch Batch, message string) {
	now := time.Now().Unix()
	batch.Status = "failed"
	batch.FailedAt = &now
	batch.Errors = map[string]any{"object": "list", "data": []map[string]any{{"code": "batch_execution_error", "message": message}}}
	_ = h.Local.Write(batchesNamespace, batch.ID, batch)
}

func (h Handler) finishCancelledBatch(batch Batch) {
	now := time.Now().Unix()
	batch.Status = "cancelled"
	batch.CancelledAt = &now
	_ = h.Local.Write(batchesNamespace, batch.ID, batch)
}

func (h Handler) getBatch(w http.ResponseWriter, id string) (Batch, bool) {
	if !h.requireLocalStore(w) {
		return Batch{}, false
	}
	var batch Batch
	ok, err := h.Local.Read(batchesNamespace, strings.TrimSpace(id), &batch)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "batch_storage_error", "failed to read batch")
		return Batch{}, false
	}
	if !ok {
		writeBatchNotFound(w)
		return Batch{}, false
	}
	return batch, true
}

func writeBatchNotFound(w http.ResponseWriter) {
	writeParamError(w, http.StatusNotFound, "invalid_request_error", "batch_not_found", "batch_id", "The batch does not exist.")
}

func batchEndpointAllowed(endpoint string) bool {
	return endpoint == "/v1/chat/completions" || endpoint == "/v1/responses" || endpoint == "/v1/completions"
}
