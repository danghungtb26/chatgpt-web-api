package openai

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	responseContinuationTTL = 30 * 24 * time.Hour
	responseContinuationMax = 4096
	responseStateVersion    = 1
	responseStateMaxBytes   = 128 << 20
	responseWALCompactEvery = 256
)

type responseContinuation struct {
	ConversationID  string               `json:"conversation_id"`
	ParentMessageID string               `json:"parent_message_id"`
	ExpiresAt       time.Time            `json:"expires_at"`
	Response        *ResponsesResponse   `json:"response,omitempty"`
	InputItems      []ResponsesInputItem `json:"input_items,omitempty"`
}

type persistedResponseState struct {
	Version     int                             `json:"version"`
	Items       map[string]responseContinuation `json:"items"`
	WALBytes    int64                           `json:"wal_bytes,omitempty"`
	WALChecksum string                          `json:"wal_checksum,omitempty"`
}

type responseWALRecord struct {
	Operation string                `json:"operation"`
	ID        string                `json:"id"`
	Item      *responseContinuation `json:"item,omitempty"`
}

// ResponseContinuationStore maps OpenAI Responses IDs to the real ChatGPT Web
// conversation state needed by previous_response_id. When Path is non-empty,
// updates are atomically persisted so continuation survives gateway restarts.
type ResponseContinuationStore struct {
	mu                    sync.Mutex
	path                  string
	items                 map[string]responseContinuation
	walEntries            int
	walCheckpointBytes    int64
	walCheckpointChecksum string
	// minExpiry is the earliest ExpiresAt across items; while it is in the
	// future, pruneLocked can skip its full-map scan on every access.
	minExpiry time.Time
	// walFile is kept open between appends so each put pays one write+sync
	// instead of open/stat/read-tail/seek/write/sync/close. It is closed
	// before the compaction path renames over the state and removes the WAL,
	// which Windows requires.
	walFile *os.File
	walSize int64
}

var responseContinuations = &ResponseContinuationStore{items: make(map[string]responseContinuation)}

func NewResponseContinuationStore(path string) (*ResponseContinuationStore, error) {
	s := &ResponseContinuationStore{
		path:  strings.TrimSpace(path),
		items: make(map[string]responseContinuation),
	}
	if s.path == "" {
		return s, nil
	}
	b, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read response state: %w", err)
	}
	if len(b) > responseStateMaxBytes {
		return nil, fmt.Errorf("response state exceeds %d bytes", responseStateMaxBytes)
	}
	now := time.Now()
	if len(b) != 0 {
		var document persistedResponseState
		if err := json.Unmarshal(b, &document); err != nil {
			return nil, fmt.Errorf("decode response state: %w", err)
		}
		if document.Version != responseStateVersion {
			return nil, fmt.Errorf("unsupported response state version %d", document.Version)
		}
		if document.WALBytes < 0 || document.WALBytes > responseStateMaxBytes {
			return nil, errors.New("invalid response WAL checkpoint size")
		}
		if (document.WALBytes == 0) != (document.WALChecksum == "") || (document.WALBytes > 0 && len(document.WALChecksum) != sha256.Size*2) {
			return nil, errors.New("invalid response WAL checkpoint")
		}
		s.walCheckpointBytes = document.WALBytes
		s.walCheckpointChecksum = document.WALChecksum
		for id, item := range document.Items {
			if strings.TrimSpace(id) == "" || strings.TrimSpace(item.ConversationID) == "" || strings.TrimSpace(item.ParentMessageID) == "" || !item.ExpiresAt.After(now) {
				continue
			}
			s.items[id] = item
		}
	}
	if err := s.loadWAL(now); err != nil {
		return nil, err
	}
	s.enforceBoundLocked()
	return s, nil
}

func (s *ResponseContinuationStore) Put(responseID, conversationID, parentMessageID string) error {
	return s.put(responseID, conversationID, parentMessageID, nil)
}

func (s *ResponseContinuationStore) PutResponse(responseID, conversationID, parentMessageID string, response ResponsesResponse, inputItems []ResponsesInputItem) error {
	return s.put(responseID, conversationID, parentMessageID, &response, inputItems)
}

func (s *ResponseContinuationStore) put(responseID, conversationID, parentMessageID string, response *ResponsesResponse, inputItems ...[]ResponsesInputItem) error {
	responseID = strings.TrimSpace(responseID)
	conversationID = strings.TrimSpace(conversationID)
	parentMessageID = strings.TrimSpace(parentMessageID)
	var storedInput []ResponsesInputItem
	if len(inputItems) != 0 {
		storedInput = append([]ResponsesInputItem(nil), inputItems[0]...)
	}
	if response != nil && conversationID == "" && strings.HasPrefix(parentMessageID, "browser-") && replayableBrowserResponse(response, storedInput) {
		conversationID = "browser_replay_" + responseID
	}
	if responseID == "" || conversationID == "" || parentMessageID == "" {
		return nil
	}

	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := s.collectExpiredLocked(now)
	// An undo snapshot is needed only on the rare path where bound eviction
	// will remove entries beyond the one upserted key; expiry-pruned entries
	// are restored individually. The steady-state put stays allocation-light.
	snapshot := s.items
	snapshotActive := len(removed) == 0 && len(s.items) >= responseContinuationMax
	if snapshotActive {
		snapshot = cloneResponseContinuations(s.items)
	}
	previousWALEntries := s.walEntries
	previous, hadPrevious := s.items[responseID]
	expiresAt := now.Add(responseContinuationTTL)
	s.items[responseID] = responseContinuation{
		ConversationID:  conversationID,
		ParentMessageID: parentMessageID,
		ExpiresAt:       expiresAt,
		Response:        response,
		InputItems:      storedInput,
	}
	if s.minExpiry.IsZero() || expiresAt.Before(s.minExpiry) {
		s.minExpiry = expiresAt
	}
	bounded := s.enforceBoundLocked()
	var err error
	if bounded || s.walEntries >= responseWALCompactEvery {
		err = s.persistLocked()
	} else {
		item := s.items[responseID]
		err = s.appendWALLocked(responseWALRecord{Operation: "put", ID: responseID, Item: &item})
	}
	if err != nil {
		if snapshotActive {
			s.items = snapshot
		} else if hadPrevious {
			s.items[responseID] = previous
		} else {
			delete(s.items, responseID)
		}
		for id, item := range removed {
			s.items[id] = item
		}
		s.recomputeMinExpiryLocked()
		s.walEntries = previousWALEntries
	}
	return err
}

func replayableBrowserResponse(response *ResponsesResponse, inputItems []ResponsesInputItem) bool {
	if response == nil || strings.TrimSpace(storedResponseText(*response)) == "" || len(inputItems) == 0 {
		return false
	}
	for _, item := range inputItems {
		role := strings.TrimSpace(item.Role)
		if role == "developer" {
			role = "system"
		}
		switch role {
		case "system", "user", "assistant":
		default:
			return false
		}
		if len(item.Content) == 0 {
			return false
		}
		for _, content := range item.Content {
			if content.Type != "input_text" || strings.TrimSpace(content.Text) == "" {
				return false
			}
		}
	}
	return true
}

func (s *ResponseContinuationStore) GetInputItems(responseID string) ([]ResponsesInputItem, bool) {
	item, ok := s.Get(responseID)
	if !ok || item.Response == nil {
		return nil, false
	}
	return append([]ResponsesInputItem(nil), item.InputItems...), true
}

func (s *ResponseContinuationStore) GetInputItem(responseID, inputItemID string) (ResponsesInputItem, bool) {
	item, ok := s.Get(responseID)
	if !ok || item.Response == nil {
		return ResponsesInputItem{}, false
	}
	inputItemID = strings.TrimSpace(inputItemID)
	for _, input := range item.InputItems {
		if input.ID == inputItemID {
			return input, true
		}
	}
	return ResponsesInputItem{}, false
}

func (s *ResponseContinuationStore) GetResponse(responseID string) (ResponsesResponse, bool) {
	item, ok := s.Get(responseID)
	if !ok || item.Response == nil {
		return ResponsesResponse{}, false
	}
	return *item.Response, true
}

func (s *ResponseContinuationStore) DeleteResponse(responseID string) (bool, error) {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	previousWALEntries := s.walEntries
	removed := s.collectExpiredLocked(time.Now())
	item, ok := s.items[responseID]
	if !ok || item.Response == nil {
		for id, expired := range removed {
			s.items[id] = expired
		}
		// Force the next access to rescan; the restored entries are expired.
		s.minExpiry = time.Time{}
		return false, nil
	}
	wasMin := s.minExpiry.Equal(item.ExpiresAt)
	delete(s.items, responseID)
	if wasMin {
		s.recomputeMinExpiryLocked()
	}
	if err := s.appendWALLocked(responseWALRecord{Operation: "delete", ID: responseID}); err != nil {
		s.items[responseID] = item
		for id, expired := range removed {
			s.items[id] = expired
		}
		s.recomputeMinExpiryLocked()
		s.walEntries = previousWALEntries
		return false, err
	}
	return true, nil
}

func cloneResponseContinuations(items map[string]responseContinuation) map[string]responseContinuation {
	cloned := make(map[string]responseContinuation, len(items))
	for id, item := range items {
		cloned[id] = item
	}
	return cloned
}

func (s *ResponseContinuationStore) Get(responseID string) (responseContinuation, bool) {
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return responseContinuation{}, false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	item, ok := s.items[responseID]
	return item, ok
}

func (s *ResponseContinuationStore) pruneLocked(now time.Time) bool {
	// Fast path: nothing can have expired since the last full scan.
	if !s.minExpiry.IsZero() && now.Before(s.minExpiry) {
		return false
	}
	return s.collectExpiredLocked(now) != nil
}

// collectExpiredLocked removes expired entries and returns them so a failed
// mutation can put every removed entry back. It refreshes minExpiry whenever
// it scans.
func (s *ResponseContinuationStore) collectExpiredLocked(now time.Time) map[string]responseContinuation {
	if !s.minExpiry.IsZero() && now.Before(s.minExpiry) {
		return nil
	}
	var removed map[string]responseContinuation
	var min time.Time
	for id, item := range s.items {
		if !item.ExpiresAt.After(now) {
			if removed == nil {
				removed = make(map[string]responseContinuation)
			}
			removed[id] = item
			delete(s.items, id)
			continue
		}
		if min.IsZero() || item.ExpiresAt.Before(min) {
			min = item.ExpiresAt
		}
	}
	s.minExpiry = min
	return removed
}

func (s *ResponseContinuationStore) recomputeMinExpiryLocked() {
	var min time.Time
	for _, item := range s.items {
		if min.IsZero() || item.ExpiresAt.Before(min) {
			min = item.ExpiresAt
		}
	}
	s.minExpiry = min
}

func (s *ResponseContinuationStore) enforceBoundLocked() bool {
	removed := false
	for len(s.items) > responseContinuationMax {
		var victim string
		var victimExpiry time.Time
		for id, item := range s.items {
			if victim == "" || item.ExpiresAt.Before(victimExpiry) {
				victim = id
				victimExpiry = item.ExpiresAt
			}
		}
		delete(s.items, victim)
		removed = true
	}
	if removed {
		// Victims carry the oldest expiries, so the cached minimum is stale.
		s.recomputeMinExpiryLocked()
	}
	return removed
}

func (s *ResponseContinuationStore) persistLocked() error {
	if s.path == "" {
		return nil
	}
	wal, err := os.ReadFile(s.walPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read response WAL for compaction: %w", err)
	}
	if len(wal) > responseStateMaxBytes {
		return errors.New("response WAL exceeds maximum size")
	}
	if len(wal) != 0 && wal[len(wal)-1] != '\n' {
		return errors.New("response WAL has an incomplete tail")
	}
	if err := validateCompleteResponseWAL(wal); err != nil {
		return err
	}
	var walChecksum string
	if len(wal) != 0 {
		checksum := sha256.Sum256(wal)
		walChecksum = fmt.Sprintf("%x", checksum)
	}
	payload, err := json.Marshal(persistedResponseState{
		Version:     responseStateVersion,
		Items:       s.items,
		WALBytes:    int64(len(wal)),
		WALChecksum: walChecksum,
	})
	if err != nil {
		return fmt.Errorf("encode response state: %w", err)
	}
	payload = append(payload, '\n')
	if len(payload) > responseStateMaxBytes {
		return fmt.Errorf("response state exceeds %d bytes", responseStateMaxBytes)
	}
	directory := filepath.Dir(s.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create response state directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".gptweb2api-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary response state: %w", err)
	}
	temporaryPath := temporary.Name()
	keep := false
	defer func() {
		_ = temporary.Close()
		if !keep {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return fmt.Errorf("protect response state: %w", err)
	}
	if written, err := temporary.Write(payload); err != nil {
		return fmt.Errorf("write response state: %w", err)
	} else if written != len(payload) {
		return fmt.Errorf("write response state: %w", io.ErrShortWrite)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync response state: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close response state: %w", err)
	}
	if err := os.Rename(temporaryPath, s.path); err != nil {
		return fmt.Errorf("replace response state: %w", err)
	}
	keep = true
	// The checkpoint now covers every WAL byte, so the log can start over.
	// Close the cached handle first; Windows cannot remove an open file.
	s.closeWALLocked()
	if err := os.Remove(s.walPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		// The snapshot records a checksum checkpoint for every WAL byte it
		// contains. If cleanup is interrupted or temporarily blocked, restart
		// skips that exact prefix and only replays records appended afterward.
		// Keep the count so a later mutation retries cleanup.
		return nil
	}
	s.walEntries = 0
	return nil
}

func (s *ResponseContinuationStore) walPath() string { return s.path + ".wal" }

// Close releases the cached WAL handle. It is safe to call more than once and
// on memory-only stores.
func (s *ResponseContinuationStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeWALLocked()
	return nil
}

func (s *ResponseContinuationStore) closeWALLocked() {
	if s.walFile == nil {
		return
	}
	_ = s.walFile.Close()
	s.walFile = nil
	s.walSize = 0
}

func (s *ResponseContinuationStore) appendWALLocked(record responseWALRecord) error {
	if s.path == "" {
		return nil
	}
	payload, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode response WAL: %w", err)
	}
	payload = append(payload, '\n')
	if len(payload) > responseStateMaxBytes {
		return errors.New("response WAL record exceeds maximum size")
	}
	if s.walFile == nil {
		if err := s.openWALLocked(); err != nil {
			return err
		}
	}
	if s.walSize+int64(len(payload)) > responseStateMaxBytes {
		return errors.New("response WAL exceeds maximum size")
	}
	if _, err := s.walFile.Write(payload); err != nil {
		return s.rollbackWALLocked(fmt.Errorf("append response WAL: %w", err))
	}
	if err := s.walFile.Sync(); err != nil {
		return s.rollbackWALLocked(fmt.Errorf("sync response WAL: %w", err))
	}
	s.walSize += int64(len(payload))
	s.walEntries++
	return nil
}

// openWALLocked lazily opens the WAL once and validates the tail of whatever a
// previous run left behind; steady-state appends then reuse the handle.
func (s *ResponseContinuationStore) openWALLocked() error {
	directory := filepath.Dir(s.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create response state directory: %w", err)
	}
	file, err := os.OpenFile(s.walPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open response WAL: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("stat response WAL: %w", err)
	}
	size := info.Size()
	if size > responseStateMaxBytes {
		_ = file.Close()
		return errors.New("response WAL exceeds maximum size")
	}
	if size != 0 {
		var finalByte [1]byte
		if _, err := file.ReadAt(finalByte[:], size-1); err != nil {
			_ = file.Close()
			return fmt.Errorf("inspect response WAL tail: %w", err)
		}
		if finalByte[0] != '\n' {
			_ = file.Close()
			return errors.New("response WAL has an incomplete tail")
		}
	}
	s.walFile = file
	s.walSize = size
	return nil
}

func (s *ResponseContinuationStore) rollbackWALLocked(cause error) error {
	var rollbackErr error
	if err := s.walFile.Truncate(s.walSize); err != nil {
		rollbackErr = err
	} else if err := s.walFile.Sync(); err != nil {
		rollbackErr = err
	}
	if rollbackErr != nil {
		return errors.Join(cause, fmt.Errorf("rollback response WAL append: %w", rollbackErr))
	}
	return cause
}

func truncateAndSyncFile(path string, size int64) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := file.Truncate(size); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func validateCompleteResponseWAL(data []byte) error {
	for lineNumber, offset := 1, 0; offset < len(data); lineNumber++ {
		lineEnd := bytes.IndexByte(data[offset:], '\n')
		if lineEnd < 0 {
			return errors.New("response WAL has an incomplete tail")
		}
		if _, err := decodeResponseWALRecord(data[offset:offset+lineEnd], lineNumber); err != nil {
			return err
		}
		offset += lineEnd + 1
	}
	return nil
}

func decodeResponseWALRecord(line []byte, lineNumber int) (responseWALRecord, error) {
	var record responseWALRecord
	if err := json.Unmarshal(line, &record); err != nil {
		return responseWALRecord{}, fmt.Errorf("decode response WAL record %d: %w", lineNumber, err)
	}
	if strings.TrimSpace(record.ID) == "" {
		return responseWALRecord{}, fmt.Errorf("response WAL record %d has an empty id", lineNumber)
	}
	switch record.Operation {
	case "put":
		if record.Item == nil || strings.TrimSpace(record.Item.ConversationID) == "" || strings.TrimSpace(record.Item.ParentMessageID) == "" || record.Item.ExpiresAt.IsZero() {
			return responseWALRecord{}, fmt.Errorf("response WAL put record %d is incomplete", lineNumber)
		}
	case "delete":
	default:
		return responseWALRecord{}, fmt.Errorf("unknown response WAL operation %q in record %d", record.Operation, lineNumber)
	}
	return record, nil
}

func (s *ResponseContinuationStore) loadWAL(now time.Time) error {
	if s.path == "" {
		return nil
	}
	data, err := os.ReadFile(s.walPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read response WAL: %w", err)
	}
	if len(data) > responseStateMaxBytes {
		return errors.New("response WAL exceeds maximum size")
	}
	start := 0
	if s.walCheckpointBytes > 0 && s.walCheckpointBytes <= int64(len(data)) {
		checkpoint := data[:s.walCheckpointBytes]
		checksum := sha256.Sum256(checkpoint)
		if fmt.Sprintf("%x", checksum) == s.walCheckpointChecksum {
			if checkpoint[len(checkpoint)-1] != '\n' {
				return errors.New("response WAL checkpoint does not end at a record boundary")
			}
			if err := validateCompleteResponseWAL(checkpoint); err != nil {
				return err
			}
			start = len(checkpoint)
			s.walEntries = bytes.Count(checkpoint, []byte{'\n'})
		}
	}
	suffix := data[start:]
	completeSuffixBytes := bytes.LastIndexByte(suffix, '\n') + 1
	completeBytes := start + completeSuffixBytes
	complete := data[start:completeBytes]
	lineNumber := s.walEntries + 1
	for offset := 0; offset < len(complete); lineNumber++ {
		lineEnd := bytes.IndexByte(complete[offset:], '\n')
		line := complete[offset : offset+lineEnd]
		offset += lineEnd + 1
		record, err := decodeResponseWALRecord(line, lineNumber)
		if err != nil {
			return err
		}
		switch record.Operation {
		case "put":
			if record.Item != nil && record.Item.ExpiresAt.After(now) {
				s.items[record.ID] = *record.Item
			}
		case "delete":
			delete(s.items, record.ID)
		}
		s.walEntries++
	}
	if completeBytes != len(data) {
		if err := truncateAndSyncFile(s.walPath(), int64(completeBytes)); err != nil {
			return fmt.Errorf("truncate incomplete response WAL tail: %w", err)
		}
	}
	s.walSize = int64(completeBytes)
	return nil
}
