package openai

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestResponseContinuationStorePutGetAndExpire(t *testing.T) {
	s := &ResponseContinuationStore{items: make(map[string]responseContinuation)}
	if err := s.Put("resp-1", "conv-1", "msg-1"); err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get("resp-1")
	if !ok || got.ConversationID != "conv-1" || got.ParentMessageID != "msg-1" {
		t.Fatalf("got=%#v ok=%v", got, ok)
	}

	s.mu.Lock()
	item := s.items["resp-1"]
	item.ExpiresAt = time.Now().Add(-time.Second)
	s.items["resp-1"] = item
	// The expiry was mutated behind the store's back, so drop the cached
	// minimum the same way a fresh scan would have computed it.
	s.minExpiry = time.Time{}
	s.mu.Unlock()
	if _, ok := s.Get("resp-1"); ok {
		t.Fatal("expired continuation should be pruned")
	}
}

func TestResponseContinuationStoreIsBounded(t *testing.T) {
	s := &ResponseContinuationStore{items: make(map[string]responseContinuation)}
	for i := 0; i < responseContinuationMax+25; i++ {
		if err := s.Put(fmt.Sprintf("resp-%d", i), "conv", "msg"); err != nil {
			t.Fatal(err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) > responseContinuationMax {
		t.Fatalf("items=%d max=%d", len(s.items), responseContinuationMax)
	}
}

func TestResponseContinuationStorePersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	first, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := first.Put("resp-persisted", "conv-persisted", "msg-persisted"); err != nil {
		t.Fatal(err)
	}
	// A second update verifies atomic replacement on platforms where replacing
	// an existing file has different filesystem semantics.
	if err := first.Put("resp-second", "conv-second", "msg-second"); err != nil {
		t.Fatal(err)
	}
	stored := completedResponse("resp-stored", "msg-local", "", 1, 2, "auto", "persisted output", nil)
	inputItems := []ResponsesInputItem{{ID: "msg-input", Type: "message", Role: "user", Status: "completed", Content: []ResponsesInputContent{{Type: "input_text", Text: "persisted input"}}}}
	if err := first.PutResponse("resp-stored", "conv-stored", "msg-stored", stored, inputItems); err != nil {
		t.Fatal(err)
	}

	loaded, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := loaded.Get("resp-persisted")
	if !ok || got.ConversationID != "conv-persisted" || got.ParentMessageID != "msg-persisted" {
		t.Fatalf("got=%#v ok=%v", got, ok)
	}
	if _, ok := loaded.Get("resp-second"); !ok {
		t.Fatal("second persisted continuation is missing")
	}
	gotResponse, ok := loaded.GetResponse("resp-stored")
	if !ok || gotResponse.Output[0].Content[0].Text != "persisted output" {
		t.Fatalf("stored response=%#v ok=%v", gotResponse, ok)
	}
	gotInput, ok := loaded.GetInputItems("resp-stored")
	if !ok || len(gotInput) != 1 || gotInput[0].Content[0].Text != "persisted input" {
		t.Fatalf("stored input=%#v ok=%v", gotInput, ok)
	}
}

func TestResponseContinuationStoreRejectsInvalidDocument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	if err := os.WriteFile(path, []byte(`{"version":99,"items":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewResponseContinuationStore(path); err == nil {
		t.Fatal("expected unsupported version error")
	}
}

func TestResponseContinuationStoreRecoversIncompleteFinalWALRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	store, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Put("resp-complete", "conv-complete", "msg-complete"); err != nil {
		t.Fatal(err)
	}

	walPath := path + ".wal"
	completeInfo, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(walPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"operation":"put","id":"resp-incomplete","item":`); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	loaded, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatalf("load state with incomplete final WAL record: %v", err)
	}
	if _, ok := loaded.Get("resp-complete"); !ok {
		t.Fatal("complete WAL record was not recovered")
	}
	if _, ok := loaded.Get("resp-incomplete"); ok {
		t.Fatal("incomplete WAL record must not be applied")
	}
	repairedInfo, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if repairedInfo.Size() != completeInfo.Size() {
		t.Fatalf("repaired WAL size=%d want=%d", repairedInfo.Size(), completeInfo.Size())
	}
	if _, err := NewResponseContinuationStore(path); err != nil {
		t.Fatalf("load repaired WAL a second time: %v", err)
	}
}

func TestResponseContinuationStoreRejectsCompleteAndNonfinalWALCorruption(t *testing.T) {
	now := time.Now()
	valid := responseWALRecord{
		Operation: "put",
		ID:        "resp-valid",
		Item: &responseContinuation{
			ConversationID:  "conv-valid",
			ParentMessageID: "msg-valid",
			ExpiresAt:       now.Add(time.Hour),
		},
	}
	validLine := marshalResponseWALRecord(t, valid)

	tests := []struct {
		name string
		wal  []byte
	}{
		{name: "complete final record", wal: append(append([]byte{}, validLine...), []byte("not-json\n")...)},
		{name: "complete nonfinal record", wal: append(append(append([]byte{}, validLine...), []byte("not-json\n")...), []byte(`{"operation":"put"`)...)},
		{name: "semantically incomplete final record", wal: append(append([]byte{}, validLine...), []byte("{\"operation\":\"put\",\"id\":\"broken\"}\n")...)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "responses.json")
			walPath := path + ".wal"
			if err := os.WriteFile(walPath, test.wal, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := NewResponseContinuationStore(path); err == nil {
				t.Fatal("expected corrupt complete WAL record to be rejected")
			}
			info, err := os.Stat(walPath)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() != int64(len(test.wal)) {
				t.Fatalf("corrupt WAL was truncated: size=%d want=%d", info.Size(), len(test.wal))
			}
		})
	}
}

func TestResponseContinuationStoreRecoversWindowsLineEndingBeforePartialTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	record := responseWALRecord{
		Operation: "put",
		ID:        "resp-crlf",
		Item: &responseContinuation{
			ConversationID:  "conv-crlf",
			ParentMessageID: "msg-crlf",
			ExpiresAt:       time.Now().Add(time.Hour),
		},
	}
	line := marshalResponseWALRecord(t, record)
	line[len(line)-1] = '\r'
	line = append(line, '\n')
	data := append(append([]byte{}, line...), []byte(`{"operation":"delete"`)...)
	if err := os.WriteFile(path+".wal", data, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.Get("resp-crlf"); !ok {
		t.Fatal("CRLF-terminated WAL record was not loaded")
	}
	info, err := os.Stat(path + ".wal")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(line)) {
		t.Fatalf("WAL size=%d want=%d", info.Size(), len(line))
	}
}

func TestResponseContinuationStoreRollsBackPutWhenWALAppendFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	if err := os.Mkdir(path+".wal", 0o700); err != nil {
		t.Fatal(err)
	}
	expired := responseContinuation{ConversationID: "conv-expired", ParentMessageID: "msg-expired", ExpiresAt: time.Now().Add(-time.Hour)}
	existing := responseContinuation{ConversationID: "conv-existing", ParentMessageID: "msg-existing", ExpiresAt: time.Now().Add(time.Hour)}
	store := &ResponseContinuationStore{
		path:       path,
		items:      map[string]responseContinuation{"expired": expired, "existing": existing},
		walEntries: 7,
	}

	if err := store.Put("resp-new", "conv-new", "msg-new"); err == nil {
		t.Fatal("expected WAL append failure")
	}
	if len(store.items) != 2 || store.items["expired"].ConversationID != expired.ConversationID || store.items["existing"].ConversationID != existing.ConversationID {
		t.Fatalf("items were not rolled back: %#v", store.items)
	}
	if _, ok := store.items["resp-new"]; ok {
		t.Fatal("failed put remained in memory")
	}
	if store.walEntries != 7 {
		t.Fatalf("walEntries=%d want=7", store.walEntries)
	}
}

func TestResponseContinuationStoreRollsBackDeleteWhenWALAppendFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	if err := os.Mkdir(path+".wal", 0o700); err != nil {
		t.Fatal(err)
	}
	response := ResponsesResponse{}
	expired := responseContinuation{ConversationID: "conv-expired", ParentMessageID: "msg-expired", ExpiresAt: time.Now().Add(-time.Hour)}
	stored := responseContinuation{ConversationID: "conv-stored", ParentMessageID: "msg-stored", ExpiresAt: time.Now().Add(time.Hour), Response: &response}
	store := &ResponseContinuationStore{
		path:       path,
		items:      map[string]responseContinuation{"expired": expired, "resp-stored": stored},
		walEntries: 11,
	}

	deleted, err := store.DeleteResponse("resp-stored")
	if err == nil || deleted {
		t.Fatalf("deleted=%v err=%v; want failed deletion", deleted, err)
	}
	if len(store.items) != 2 || store.items["expired"].ConversationID != expired.ConversationID || store.items["resp-stored"].Response == nil {
		t.Fatalf("items were not rolled back: %#v", store.items)
	}
	if store.walEntries != 11 {
		t.Fatalf("walEntries=%d want=11", store.walEntries)
	}
}

func TestResponseContinuationStoreRollsBackPutWhenPersistFails(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state-target")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "block-replacement"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	existing := responseContinuation{ConversationID: "conv-existing", ParentMessageID: "msg-existing", ExpiresAt: time.Now().Add(time.Hour)}
	store := &ResponseContinuationStore{
		path:       path,
		items:      map[string]responseContinuation{"existing": existing},
		walEntries: responseWALCompactEvery,
	}

	if err := store.Put("resp-new", "conv-new", "msg-new"); err == nil {
		t.Fatal("expected state persistence failure")
	}
	if len(store.items) != 1 || store.items["existing"].ConversationID != existing.ConversationID {
		t.Fatalf("items were not rolled back: %#v", store.items)
	}
	if _, ok := store.items["resp-new"]; ok {
		t.Fatal("failed persisted put remained in memory")
	}
	if store.walEntries != responseWALCompactEvery {
		t.Fatalf("walEntries=%d want=%d", store.walEntries, responseWALCompactEvery)
	}
}

func TestResponseContinuationStoreChecksWALSizeBeforeAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	walPath := path + ".wal"
	if err := os.WriteFile(walPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(walPath, responseStateMaxBytes); err != nil {
		t.Fatal(err)
	}
	store := &ResponseContinuationStore{path: path, items: make(map[string]responseContinuation), walEntries: 3}

	if err := store.Put("resp-too-large", "conv", "msg"); err == nil {
		t.Fatal("expected response WAL size error")
	}
	if _, ok := store.items["resp-too-large"]; ok {
		t.Fatal("size-rejected put remained in memory")
	}
	if store.walEntries != 3 {
		t.Fatalf("walEntries=%d want=3", store.walEntries)
	}
	info, err := os.Stat(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != responseStateMaxBytes {
		t.Fatalf("WAL size=%d want=%d", info.Size(), responseStateMaxBytes)
	}
}

func TestResponseContinuationStoreCompactionReplacesExistingState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	store, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.walEntries = responseWALCompactEvery
	if err := store.Put("resp-first", "conv-first", "msg-first"); err != nil {
		t.Fatal(err)
	}
	store.walEntries = responseWALCompactEvery
	if err := store.Put("resp-second", "conv-second", "msg-second"); err != nil {
		t.Fatal(err)
	}

	loaded, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := loaded.Get("resp-first"); !ok {
		t.Fatal("first compacted item is missing")
	}
	if _, ok := loaded.Get("resp-second"); !ok {
		t.Fatal("second compacted item is missing")
	}
}

func TestResponseContinuationStoreSkipsCheckpointedWALAfterCompactionCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "responses.json")
	oldRecord := responseWALRecord{
		Operation: "put",
		ID:        "resp-updated",
		Item: &responseContinuation{
			ConversationID:  "conv-old",
			ParentMessageID: "msg-old",
			ExpiresAt:       time.Now().Add(time.Hour),
		},
	}
	checkpointedWAL := marshalResponseWALRecord(t, oldRecord)
	checksum := sha256.Sum256(checkpointedWAL)
	current := responseContinuation{
		ConversationID:  "conv-current",
		ParentMessageID: "msg-current",
		ExpiresAt:       time.Now().Add(time.Hour),
	}
	document, err := json.Marshal(persistedResponseState{
		Version:     responseStateVersion,
		Items:       map[string]responseContinuation{"resp-updated": current},
		WALBytes:    int64(len(checkpointedWAL)),
		WALChecksum: fmt.Sprintf("%x", checksum),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(document, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	walWithCrashTail := append(append([]byte{}, checkpointedWAL...), []byte(`{"operation":"delete"`)...)
	if err := os.WriteFile(path+".wal", walWithCrashTail, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := NewResponseContinuationStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := loaded.Get("resp-updated")
	if !ok || got.ConversationID != "conv-current" || got.ParentMessageID != "msg-current" {
		t.Fatalf("got=%#v ok=%v; checkpointed WAL regressed the snapshot", got, ok)
	}
	info, err := os.Stat(path + ".wal")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != int64(len(checkpointedWAL)) {
		t.Fatalf("repaired WAL size=%d want=%d", info.Size(), len(checkpointedWAL))
	}
}

func marshalResponseWALRecord(t *testing.T, record responseWALRecord) []byte {
	t.Helper()
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, '\n')
}
