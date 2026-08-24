package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultOAuthRefreshURL = "https://auth.openai.com/oauth/token"
	defaultOAuthClientID   = "app_EMoamEEZ73f0CkXaXp7hrann"
)

// CredentialSnapshot is the bearer auth state required by ChatGPT-backed
// requests. AccessToken and AccountID are kept separate because a host can
// switch workspaces without changing the transport client.
type CredentialSnapshot struct {
	AccessToken string
	AccountID   string
}

// CredentialSource provides externally managed ChatGPT credentials.
// Implementations should avoid owning refresh tokens unless they are the
// trusted host that already owns the login lifecycle.
type CredentialSource interface {
	Current(ctx context.Context) (CredentialSnapshot, error)
}

// credentialInvalidator is implemented by sources that can discard a cached
// snapshot after a 401 so the next request re-checks the backing store.
type credentialInvalidator interface {
	Invalidate()
}

// ErrCredentialFileChanged indicates that the credential file was replaced or
// edited while an OAuth refresh was in flight. Callers should retry so the
// latest externally managed credentials can be loaded before another refresh.
var ErrCredentialFileChanged = errors.New("credential file changed during OAuth refresh")

// CredentialFileChangedError reports a lost-update conflict without exposing
// any credential contents. Path identifies the externally managed file whose
// latest version must be reloaded.
type CredentialFileChangedError struct {
	Path string
}

func (e *CredentialFileChangedError) Error() string {
	return "credential file changed while OAuth refresh was in progress; refreshed credentials were not saved; retry using the latest credential file"
}

func (e *CredentialFileChangedError) Unwrap() error { return ErrCredentialFileChanged }

// FileCredentialSource loads a raw access token or a JSON credential document.
// It checks the file at a bounded cadence and only re-reads contents when the
// file metadata changes. This keeps the hot path cheap while allowing a host
// application (for example Codex) to rotate credentials without restarting the
// gateway.
type FileCredentialSource struct {
	Path              string
	AccountIDOverride string
	CheckInterval     time.Duration
	HTTPClient        *http.Client
	RefreshURL        string
	ClientID          string
	RefreshSkew       time.Duration
	DisableRefresh    bool

	mu           sync.Mutex
	cached       CredentialSnapshot
	haveCache    bool
	modTime      time.Time
	size         int64
	nextCheck    time.Time
	forceRefresh bool
}

func (s *FileCredentialSource) Current(ctx context.Context) (CredentialSnapshot, error) {
	if s == nil || strings.TrimSpace(s.Path) == "" {
		return CredentialSnapshot{}, ErrAuthRequired
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	interval := s.CheckInterval
	if interval <= 0 {
		interval = time.Second
	}
	if s.haveCache && now.Before(s.nextCheck) && !s.forceRefresh {
		return s.withOverride(s.cached), nil
	}

	info, err := os.Stat(s.Path)
	if err != nil {
		return CredentialSnapshot{}, fmt.Errorf("stat credential file: %w", err)
	}
	if s.haveCache && info.ModTime().Equal(s.modTime) && info.Size() == s.size && !s.forceRefresh {
		s.nextCheck = now.Add(interval)
		return s.withOverride(s.cached), nil
	}

	b, err := os.ReadFile(s.Path)
	if err != nil {
		return CredentialSnapshot{}, fmt.Errorf("read credential file: %w", err)
	}
	info, err = os.Stat(s.Path)
	if err != nil {
		return CredentialSnapshot{}, fmt.Errorf("stat credential file after read: %w", err)
	}
	version := newCredentialFileVersion(info, b)
	doc, snapshot, err := parseCredentialDocumentFull(b)
	if err != nil {
		return CredentialSnapshot{}, err
	}
	if !s.DisableRefresh && doc.refreshToken() != "" && (s.forceRefresh || tokenNeedsRefresh(snapshot.AccessToken, now, s.refreshSkew())) {
		snapshot, b, err = s.refresh(ctx, doc)
		if err != nil {
			return CredentialSnapshot{}, err
		}
		if err := writeCredentialFile(s.Path, b, version); err != nil {
			if errors.Is(err, ErrCredentialFileChanged) {
				s.haveCache = false
				s.nextCheck = time.Time{}
				s.modTime = time.Time{}
				s.size = -1
				s.forceRefresh = false
			}
			return CredentialSnapshot{}, err
		}
		info, err = os.Stat(s.Path)
		if err != nil {
			return CredentialSnapshot{}, fmt.Errorf("stat refreshed credential file: %w", err)
		}
	}

	s.cached = snapshot
	s.haveCache = true
	s.modTime = info.ModTime()
	s.size = info.Size()
	s.nextCheck = now.Add(interval)
	s.forceRefresh = false
	return s.withOverride(snapshot), nil
}

func (s *FileCredentialSource) Invalidate() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.nextCheck = time.Time{}
	s.modTime = time.Time{}
	s.size = -1
	s.forceRefresh = true
	s.mu.Unlock()
}

func (s *FileCredentialSource) withOverride(in CredentialSnapshot) CredentialSnapshot {
	if account := strings.TrimSpace(s.AccountIDOverride); account != "" {
		in.AccountID = account
	}
	return in
}

type credentialDocument struct {
	AccessToken  string `json:"access_token"`
	AccountID    string `json:"account_id"`
	RefreshToken string `json:"refresh_token"`
	Tokens       *struct {
		AccessToken  string `json:"access_token"`
		AccountID    string `json:"account_id"`
		RefreshToken string `json:"refresh_token"`
	} `json:"tokens"`
	raw map[string]json.RawMessage
}

func parseCredentialDocument(b []byte) (CredentialSnapshot, error) {
	_, snapshot, err := parseCredentialDocumentFull(b)
	return snapshot, err
}

func parseCredentialDocumentFull(b []byte) (credentialDocument, CredentialSnapshot, error) {
	raw := strings.TrimSpace(string(b))
	if raw == "" {
		return credentialDocument{}, CredentialSnapshot{}, fmt.Errorf("credential file is empty")
	}
	if !strings.HasPrefix(raw, "{") {
		return credentialDocument{}, CredentialSnapshot{AccessToken: raw}, nil
	}

	var doc credentialDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		return credentialDocument{}, CredentialSnapshot{}, fmt.Errorf("decode credential JSON: %w", err)
	}
	if err := json.Unmarshal(b, &doc.raw); err != nil {
		return credentialDocument{}, CredentialSnapshot{}, fmt.Errorf("decode credential JSON fields: %w", err)
	}
	token := strings.TrimSpace(doc.AccessToken)
	account := strings.TrimSpace(doc.AccountID)
	if doc.Tokens != nil {
		if token == "" {
			token = strings.TrimSpace(doc.Tokens.AccessToken)
		}
		if account == "" {
			account = strings.TrimSpace(doc.Tokens.AccountID)
		}
	}
	if token == "" {
		return credentialDocument{}, CredentialSnapshot{}, fmt.Errorf("credential JSON has no access_token")
	}
	return doc, CredentialSnapshot{AccessToken: token, AccountID: account}, nil
}

func (d credentialDocument) refreshToken() string {
	if token := strings.TrimSpace(d.RefreshToken); token != "" {
		return token
	}
	if d.Tokens != nil {
		return strings.TrimSpace(d.Tokens.RefreshToken)
	}
	return ""
}

func (s *FileCredentialSource) refreshSkew() time.Duration {
	if s.RefreshSkew > 0 {
		return s.RefreshSkew
	}
	return 5 * time.Minute
}

func tokenNeedsRefresh(token string, now time.Time, skew time.Duration) bool {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Exp json.Number `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == "" {
		return false
	}
	seconds, err := strconv.ParseInt(string(claims.Exp), 10, 64)
	if err != nil {
		return false
	}
	return !now.Add(skew).Before(time.Unix(seconds, 0))
}

type oauthRefreshResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
}

func (s *FileCredentialSource) refresh(ctx context.Context, doc credentialDocument) (CredentialSnapshot, []byte, error) {
	url := strings.TrimSpace(s.RefreshURL)
	if url == "" {
		url = defaultOAuthRefreshURL
	}
	clientID := strings.TrimSpace(s.ClientID)
	if clientID == "" {
		clientID = defaultOAuthClientID
	}
	body, err := json.Marshal(map[string]string{
		"client_id": clientID, "grant_type": "refresh_token", "refresh_token": doc.refreshToken(),
	})
	if err != nil {
		return CredentialSnapshot{}, nil, fmt.Errorf("encode OAuth refresh request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return CredentialSnapshot{}, nil, fmt.Errorf("create OAuth refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := s.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return CredentialSnapshot{}, nil, fmt.Errorf("OAuth token refresh failed: %w", err)
	}
	defer resp.Body.Close()
	limited, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CredentialSnapshot{}, nil, fmt.Errorf("read OAuth refresh response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var detail struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
			Code string `json:"code"`
		}
		_ = json.Unmarshal(limited, &detail)
		code := strings.TrimSpace(detail.Error.Code)
		if code == "" {
			code = strings.TrimSpace(detail.Code)
		}
		if code != "" {
			return CredentialSnapshot{}, nil, fmt.Errorf("OAuth token refresh rejected (HTTP %d, code %s)", resp.StatusCode, code)
		}
		return CredentialSnapshot{}, nil, fmt.Errorf("OAuth token refresh rejected (HTTP %d)", resp.StatusCode)
	}
	var refreshed oauthRefreshResponse
	if err := json.Unmarshal(limited, &refreshed); err != nil {
		return CredentialSnapshot{}, nil, fmt.Errorf("decode OAuth refresh response: %w", err)
	}
	refreshed.AccessToken = strings.TrimSpace(refreshed.AccessToken)
	if refreshed.AccessToken == "" {
		return CredentialSnapshot{}, nil, fmt.Errorf("OAuth refresh response has no access_token")
	}
	if refreshed.RefreshToken == "" {
		refreshed.RefreshToken = doc.refreshToken()
	}
	updated, err := doc.withRefreshedTokens(refreshed)
	if err != nil {
		return CredentialSnapshot{}, nil, err
	}
	account := strings.TrimSpace(doc.AccountID)
	if doc.Tokens != nil && account == "" {
		account = strings.TrimSpace(doc.Tokens.AccountID)
	}
	return CredentialSnapshot{AccessToken: refreshed.AccessToken, AccountID: account}, updated, nil
}

func (d credentialDocument) withRefreshedTokens(tokens oauthRefreshResponse) ([]byte, error) {
	if d.raw == nil {
		return nil, fmt.Errorf("OAuth refresh requires a JSON credential document")
	}
	access, _ := json.Marshal(tokens.AccessToken)
	refresh, _ := json.Marshal(tokens.RefreshToken)
	if d.Tokens != nil {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(d.raw["tokens"], &nested); err != nil {
			return nil, fmt.Errorf("decode nested credential tokens: %w", err)
		}
		nested["access_token"] = access
		nested["refresh_token"] = refresh
		if tokens.IDToken != "" {
			nested["id_token"], _ = json.Marshal(tokens.IDToken)
		}
		encoded, err := json.Marshal(nested)
		if err != nil {
			return nil, fmt.Errorf("encode nested credential tokens: %w", err)
		}
		d.raw["tokens"] = encoded
	} else {
		d.raw["access_token"] = access
		d.raw["refresh_token"] = refresh
		if tokens.IDToken != "" {
			d.raw["id_token"], _ = json.Marshal(tokens.IDToken)
		}
	}
	d.raw["last_refresh"] = mustJSON(time.Now().UTC().Format(time.RFC3339))
	out, err := json.MarshalIndent(d.raw, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode refreshed credential file: %w", err)
	}
	return append(out, '\n'), nil
}

func mustJSON(value string) json.RawMessage { b, _ := json.Marshal(value); return b }

type credentialFileVersion struct {
	info   os.FileInfo
	digest [sha256.Size]byte
}

func newCredentialFileVersion(info os.FileInfo, contents []byte) credentialFileVersion {
	return credentialFileVersion{info: info, digest: sha256.Sum256(contents)}
}

func (v credentialFileVersion) matches(info os.FileInfo, contents []byte) bool {
	if v.info == nil || info == nil {
		return false
	}
	return os.SameFile(v.info, info) &&
		v.info.Size() == info.Size() &&
		v.info.ModTime().Equal(info.ModTime()) &&
		v.info.Mode() == info.Mode() &&
		v.digest == sha256.Sum256(contents)
}

func writeCredentialFile(path string, contents []byte, expected credentialFileVersion) error {
	if expected.info == nil {
		return fmt.Errorf("persist refreshed credential file: missing source file version")
	}
	perm := expected.info.Mode().Perm()

	dir := filepath.Dir(path)
	prefix := "." + filepath.Base(path) + ".tmp-"
	f, err := os.CreateTemp(dir, prefix)
	if err != nil {
		return fmt.Errorf("create temporary credential file for refresh: %w", err)
	}
	tempPath := f.Name()
	tempPresent := true
	defer func() {
		if tempPresent {
			_ = os.Remove(tempPath)
		}
	}()

	if n, err := f.Write(contents); err != nil {
		_ = f.Close()
		return fmt.Errorf("write refreshed credential file: %w", err)
	} else if n != len(contents) {
		_ = f.Close()
		return fmt.Errorf("write refreshed credential file: %w", io.ErrShortWrite)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("set temporary credential file mode: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync refreshed credential file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close refreshed credential file: %w", err)
	}

	currentContents, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &CredentialFileChangedError{Path: path}
		}
		return fmt.Errorf("verify credential file before refresh replace: %w", err)
	}
	currentInfo, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &CredentialFileChangedError{Path: path}
		}
		return fmt.Errorf("stat credential file before refresh replace: %w", err)
	}
	if !expected.matches(currentInfo, currentContents) {
		return &CredentialFileChangedError{Path: path}
	}

	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("atomically replace refreshed credential file: %w", err)
	}
	tempPresent = false
	syncDirectoryBestEffort(dir)
	return nil
}

func syncDirectoryBestEffort(path string) {
	dir, err := os.Open(path)
	if err != nil {
		return
	}
	_ = dir.Sync()
	_ = dir.Close()
}
