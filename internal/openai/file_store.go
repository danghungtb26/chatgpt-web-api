package openai

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxFileBytes       = 25 << 20
	maxStoredFiles     = 512
	maxStoredFileBytes = 512 << 20
)

type FileObject struct {
	ID        string `json:"id"`
	Object    string `json:"object"`
	Bytes     int64  `json:"bytes"`
	CreatedAt int64  `json:"created_at"`
	Filename  string `json:"filename"`
	Purpose   string `json:"purpose"`
	Status    string `json:"status"`
	MIMEType  string `json:"-"`
}

type FileList struct {
	Object  string       `json:"object"`
	Data    []FileObject `json:"data"`
	FirstID *string      `json:"first_id"`
	LastID  *string      `json:"last_id"`
	HasMore bool         `json:"has_more"`
}

type DeletedFile struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Deleted bool   `json:"deleted"`
}

type FileStore struct {
	dir        string
	mu         sync.RWMutex
	fileCount  int
	totalBytes int64
}

func NewFileStore(dir string) (*FileStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("file store directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create file store: %w", err)
	}
	store := &FileStore{dir: dir}
	files, total, err := store.listLocked()
	if err != nil {
		return nil, fmt.Errorf("scan file store: %w", err)
	}
	store.fileCount = len(files)
	store.totalBytes = total
	return store, nil
}

func (s *FileStore) Put(filename, purpose, mimeType string, data []byte) (FileObject, error) {
	return s.PutReader(filename, purpose, mimeType, int64(len(data)), bytes.NewReader(data))
}

// PutReader streams a file directly to the local store. The declared size is
// checked before and after the copy, so multipart and Uploads API callers do
// not need to keep the entire payload in RAM.
func (s *FileStore) PutReader(filename, purpose, mimeType string, size int64, reader io.Reader) (FileObject, error) {
	if size <= 0 || size > maxFileBytes {
		return FileObject{}, errors.New("file must be between 1 byte and 25 MiB")
	}
	filename = filepath.Base(strings.TrimSpace(filename))
	if filename == "." || filename == "" || len(filename) > 255 {
		return FileObject{}, errors.New("filename is invalid")
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" || len(purpose) > 64 {
		return FileObject{}, errors.New("purpose is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fileCount >= maxStoredFiles || s.totalBytes+size > maxStoredFileBytes {
		return FileObject{}, errors.New("local file store capacity exceeded")
	}
	id, err := newFileID()
	if err != nil {
		return FileObject{}, err
	}
	object := FileObject{ID: id, Object: "file", Bytes: size, CreatedAt: time.Now().Unix(), Filename: filename, Purpose: purpose, Status: "processed", MIMEType: mimeType}
	if err := writeAtomicReader(s.dataPath(id), reader, size, 0o600); err != nil {
		return FileObject{}, err
	}
	metadata, err := json.Marshal(object)
	if err != nil {
		_ = os.Remove(s.dataPath(id))
		return FileObject{}, err
	}
	if err := writeAtomicFile(s.metaPath(id), metadata, 0o600); err != nil {
		_ = os.Remove(s.dataPath(id))
		return FileObject{}, err
	}
	s.fileCount++
	s.totalBytes += size
	return object, nil
}

// OpenContent returns an open file handle and metadata for zero-copy download.
// The caller must close the returned file.
func (s *FileStore) OpenContent(id string) (FileObject, *os.File, bool, error) {
	if !validFileID(id) {
		return FileObject{}, nil, false, nil
	}
	s.mu.RLock()
	object, ok, err := s.getLocked(id)
	if err != nil || !ok {
		s.mu.RUnlock()
		return FileObject{}, nil, ok, err
	}
	file, err := os.Open(s.dataPath(id))
	s.mu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		return FileObject{}, nil, false, nil
	}
	if err != nil {
		return FileObject{}, nil, false, err
	}
	info, err := file.Stat()
	if err != nil || info.Size() != object.Bytes {
		file.Close()
		if err != nil {
			return FileObject{}, nil, false, err
		}
		return FileObject{}, nil, false, errors.New("stored file size does not match metadata")
	}
	probe := make([]byte, 512)
	n, readErr := file.Read(probe)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		file.Close()
		return FileObject{}, nil, false, readErr
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		file.Close()
		return FileObject{}, nil, false, err
	}
	object.MIMEType = http.DetectContentType(probe[:n])
	return object, file, true, nil
}

func (s *FileStore) List() ([]FileObject, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	files, _, err := s.listLocked()
	return files, err
}

func (s *FileStore) Get(id string) (FileObject, bool, error) {
	if !validFileID(id) {
		return FileObject{}, false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.getLocked(id)
}

func (s *FileStore) Content(id string) (FileObject, []byte, bool, error) {
	if !validFileID(id) {
		return FileObject{}, nil, false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	object, ok, err := s.getLocked(id)
	if err != nil || !ok {
		return FileObject{}, nil, ok, err
	}
	data, err := os.ReadFile(s.dataPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return FileObject{}, nil, false, nil
	}
	if err != nil {
		return FileObject{}, nil, false, err
	}
	if int64(len(data)) != object.Bytes {
		return FileObject{}, nil, false, errors.New("stored file size does not match metadata")
	}
	object.MIMEType = http.DetectContentType(data)
	return object, data, true, nil
}

func (s *FileStore) Delete(id string) (bool, error) {
	if !validFileID(id) {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	object, ok, err := s.getLocked(id)
	if err != nil || !ok {
		return ok, err
	}
	if err := os.Remove(s.metaPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.Remove(s.dataPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if s.fileCount > 0 {
		s.fileCount--
	}
	s.totalBytes -= object.Bytes
	if s.totalBytes < 0 {
		s.totalBytes = 0
	}
	return true, nil
}

func (s *FileStore) listLocked() ([]FileObject, int64, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, 0, err
	}
	files := make([]FileObject, 0)
	var total int64
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		object, ok, err := s.getLocked(id)
		if err != nil {
			return nil, 0, err
		}
		if ok {
			files = append(files, object)
			total += object.Bytes
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].CreatedAt > files[j].CreatedAt })
	return files, total, nil
}

func (s *FileStore) getLocked(id string) (FileObject, bool, error) {
	metadata, err := os.ReadFile(s.metaPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return FileObject{}, false, nil
	}
	if err != nil {
		return FileObject{}, false, err
	}
	var object FileObject
	if err := json.Unmarshal(metadata, &object); err != nil {
		return FileObject{}, false, err
	}
	if object.ID != id || object.Object != "file" || object.Bytes < 0 {
		return FileObject{}, false, errors.New("stored file metadata is invalid")
	}
	return object, true, nil
}

func (s *FileStore) metaPath(id string) string { return filepath.Join(s.dir, id+".json") }
func (s *FileStore) dataPath(id string) string { return filepath.Join(s.dir, id+".bin") }

func validFileID(id string) bool {
	if !strings.HasPrefix(id, "file_") || len(id) != 37 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(id, "file_"))
	return err == nil
}

func newFileID() (string, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("generate file ID: %w", err)
	}
	return "file_" + hex.EncodeToString(entropy[:]), nil
}

func writeAtomicFile(target string, data []byte, mode os.FileMode) error {
	return writeAtomicReader(target, bytes.NewReader(data), int64(len(data)), mode)
}

func writeAtomicReader(target string, reader io.Reader, size int64, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(target), ".tmp-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	written, err := io.Copy(temp, io.LimitReader(reader, size+1))
	if err != nil {
		temp.Close()
		return err
	}
	if written != size {
		temp.Close()
		return errors.New("file size did not match the declared size")
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, target)
}
