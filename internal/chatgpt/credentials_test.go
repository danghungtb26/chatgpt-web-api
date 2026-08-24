package chatgpt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFileCredentialSourceNestedCodexShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(`{"tokens":{"access_token":"access-1","account_id":"acct-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &FileCredentialSource{Path: path, CheckInterval: time.Hour}
	got, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-1" || got.AccountID != "acct-1" {
		t.Fatalf("snapshot=%+v", got)
	}
}

func TestFileCredentialSourceReloadsAfterInvalidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(`{"access_token":"old","account_id":"acct-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &FileCredentialSource{Path: path, CheckInterval: time.Hour}
	first, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.AccessToken != "old" {
		t.Fatalf("first=%+v", first)
	}

	if err := os.WriteFile(path, []byte(`{"access_token":"new","account_id":"acct-2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cached, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cached.AccessToken != "old" {
		t.Fatalf("expected cached old token, got %+v", cached)
	}

	s.Invalidate()
	refreshed, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.AccessToken != "new" || refreshed.AccountID != "acct-2" {
		t.Fatalf("refreshed=%+v", refreshed)
	}
}

func TestFileCredentialSourceAccountOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("access-raw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &FileCredentialSource{Path: path, AccountIDOverride: "acct-override"}
	got, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-raw" || got.AccountID != "acct-override" {
		t.Fatalf("snapshot=%+v", got)
	}
}

func TestFileCredentialSourceRefreshesExpiredFlatDocument(t *testing.T) {
	var request map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected request method=%s content-type=%s", r.Method, r.Header.Get("Content-Type"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, `{"access_token":"new-access","refresh_token":"new-refresh","id_token":"new-id"}`)
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "auth.json")
	expired := testJWT(time.Now().Add(-time.Hour))
	doc := `{"access_token":"` + expired + `","refresh_token":"old-refresh","account_id":"acct-1","preserved":"yes"}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &FileCredentialSource{Path: path, RefreshURL: server.URL, ClientID: "test-client"}
	got, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "new-access" || got.AccountID != "acct-1" {
		t.Fatalf("snapshot=%+v", got)
	}
	if request["client_id"] != "test-client" || request["grant_type"] != "refresh_token" || request["refresh_token"] != "old-refresh" {
		t.Fatalf("refresh request fields=%v", request)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	if err := json.Unmarshal(updated, &saved); err != nil {
		t.Fatal(err)
	}
	if string(saved["preserved"]) != `"yes"` || string(saved["access_token"]) != `"new-access"` || string(saved["refresh_token"]) != `"new-refresh"` {
		t.Fatalf("saved document did not preserve/update expected fields: %s", updated)
	}
}

func TestFileCredentialSourceDoesNotRefreshUnexpiredToken(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "auth.json")
	token := testJWT(time.Now().Add(time.Hour))
	if err := os.WriteFile(path, []byte(`{"access_token":"`+token+`","refresh_token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &FileCredentialSource{Path: path, RefreshURL: server.URL}
	got, err := s.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if called || got.AccessToken != token {
		t.Fatalf("called=%v snapshot=%+v", called, got)
	}
}

func TestFileCredentialSourceRefreshErrorDoesNotLeakTokens(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"refresh_token_expired","message":"contains super-secret"}}`)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(`{"access_token":"`+testJWT(time.Now().Add(-time.Hour))+`","refresh_token":"super-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := (&FileCredentialSource{Path: path, RefreshURL: server.URL}).Current(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refresh_token_expired") || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("unexpected sanitized error: %v", err)
	}
}

func TestFileCredentialSourceRefreshesNestedDocument(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"access_token":"nested-new"}`)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "auth.json")
	doc := `{"tokens":{"access_token":"` + testJWT(time.Now().Add(-time.Hour)) + `","refresh_token":"nested-refresh","account_id":"acct-nested","preserve_nested":true},"preserve_root":true}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (&FileCredentialSource{Path: path, RefreshURL: server.URL}).Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "nested-new" || got.AccountID != "acct-nested" {
		t.Fatalf("snapshot=%+v", got)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated), `"preserve_root": true`) || !strings.Contains(string(updated), `"preserve_nested": true`) || !strings.Contains(string(updated), `"refresh_token": "nested-refresh"`) {
		t.Fatalf("nested fields not preserved: %s", updated)
	}
}

func TestWriteCredentialFileAtomicallyPreservesMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	initial := []byte("{\"access_token\":\"old\"}\n")
	updated := []byte("{\"access_token\":\"new\"}\n")
	if err := os.WriteFile(path, initial, 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if err := writeCredentialFile(path, updated, newCredentialFileVersion(before, initial)); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, updated) {
		t.Fatal("credential file does not contain the complete refreshed document")
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("credential file was updated in place instead of atomically replaced")
	}
	if runtime.GOOS != "windows" && after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("credential mode changed from %v to %v", before.Mode().Perm(), after.Mode().Perm())
	}
	assertNoCredentialTempFiles(t, dir, filepath.Base(path))
}

func TestFileCredentialSourceRefreshRejectsConcurrentCredentialChange(t *testing.T) {
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var refreshRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if refreshRequests.Add(1) != 1 {
			t.Error("unexpected second OAuth refresh after credential-file conflict")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		close(refreshStarted)
		<-releaseRefresh
		_, _ = io.WriteString(w, `{"access_token":"refreshed","refresh_token":"refreshed-refresh"}`)
	}))
	defer server.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")
	expired := testJWT(time.Now().Add(-time.Hour))
	unexpired := testJWT(time.Now().Add(time.Hour))
	initial := []byte(`{"access_token":"` + expired + `","refresh_token":"refresh-a","account_id":"acct-a"}`)
	concurrent := []byte(`{"access_token":"` + unexpired + `","refresh_token":"refresh-b","account_id":"acct-b"}`)
	if len(initial) != len(concurrent) {
		t.Fatal("test documents must have equal size to exercise content-hash conflict detection")
	}
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	source := &FileCredentialSource{Path: path, RefreshURL: server.URL}
	source.Invalidate()
	errCh := make(chan error, 1)
	go func() {
		_, err := source.Current(context.Background())
		errCh <- err
	}()

	select {
	case <-refreshStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OAuth refresh")
	}
	if err := os.WriteFile(path, concurrent, before.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	close(releaseRefresh)

	var refreshErr error
	select {
	case refreshErr = <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for refresh conflict")
	}
	var changed *CredentialFileChangedError
	if !errors.Is(refreshErr, ErrCredentialFileChanged) || !errors.As(refreshErr, &changed) {
		t.Fatalf("expected typed credential-file conflict, got %v", refreshErr)
	}
	if changed.Path != path {
		t.Fatalf("conflict path=%q, want test credential path", changed.Path)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, concurrent) {
		t.Fatal("concurrently updated credential file was clobbered")
	}
	assertNoCredentialTempFiles(t, dir, filepath.Base(path))

	snapshot, err := source.Current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.AccessToken != unexpired || snapshot.AccountID != "acct-b" {
		t.Fatal("retry did not load the latest concurrently written credentials")
	}
	if refreshRequests.Load() != 1 {
		t.Fatalf("OAuth refresh requests=%d, want 1", refreshRequests.Load())
	}
}

func assertNoCredentialTempFiles(t *testing.T, dir, credentialName string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != credentialName {
		t.Fatalf("temporary credential files were not cleaned up: entries=%d", len(entries))
	}
}

func testJWT(exp time.Time) string {
	payload, _ := json.Marshal(map[string]int64{"exp": exp.Unix()})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}
