package openai

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// LocalStore persists API compatibility records one object per file. Updating
// one conversation, completion, upload, or batch never rewrites unrelated
// records and only the requested record is decoded into memory.
type LocalStore struct {
	dir string
	mu  sync.RWMutex
}

func NewLocalStore(dir string) (*LocalStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("API store directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create API store: %w", err)
	}
	return &LocalStore{dir: dir}, nil
}

func (s *LocalStore) Write(namespace, id string, value any) error {
	if !safeStoreName(namespace) || !safeStoreName(id) {
		return errors.New("invalid local store key")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(data) > 32<<20 {
		return errors.New("local API record exceeds 32 MiB")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dir, namespace)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(dir, id+".json"), data, 0o600)
}

func (s *LocalStore) Read(namespace, id string, value any) (bool, error) {
	if !safeStoreName(namespace) || !safeStoreName(id) {
		return false, nil
	}
	s.mu.RLock()
	data, err := os.ReadFile(filepath.Join(s.dir, namespace, id+".json"))
	s.mu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(data) > 32<<20 {
		return false, errors.New("local API record exceeds 32 MiB")
	}
	if err := json.Unmarshal(data, value); err != nil {
		return false, err
	}
	return true, nil
}

func (s *LocalStore) Delete(namespace, id string) (bool, error) {
	if !safeStoreName(namespace) || !safeStoreName(id) {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(filepath.Join(s.dir, namespace, id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *LocalStore) Mutate(namespace, id string, mutate func([]byte, bool) ([]byte, bool, error)) (bool, error) {
	if !safeStoreName(namespace) || !safeStoreName(id) {
		return false, errors.New("invalid local store key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.dir, namespace)
	target := filepath.Join(dir, id+".json")
	existing, err := os.ReadFile(target)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	next, remove, err := mutate(existing, exists)
	if err != nil {
		return exists, err
	}
	if remove {
		if !exists {
			return false, nil
		}
		return true, os.Remove(target)
	}
	if len(next) > 32<<20 {
		return exists, errors.New("local API record exceeds 32 MiB")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return exists, err
	}
	return exists, writeAtomicFile(target, next, 0o600)
}

func (s *LocalStore) List(namespace string) ([]string, error) {
	if !safeStoreName(namespace) {
		return nil, errors.New("invalid local store namespace")
	}
	s.mu.RLock()
	entries, err := os.ReadDir(filepath.Join(s.dir, namespace))
	s.mu.RUnlock()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if safeStoreName(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *LocalStore) Path(namespace, name string) (string, error) {
	if !safeStoreName(namespace) || !safeStoreName(name) {
		return "", errors.New("invalid local store path")
	}
	dir := filepath.Join(s.dir, namespace)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

func safeStoreName(value string) bool {
	if value == "" || len(value) > 200 {
		return false
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || character == '-' || character == '_' || character == '.' {
			continue
		}
		return false
	}
	return value != "." && value != ".."
}

func newLocalID(prefix string) (string, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(entropy[:]), nil
}
