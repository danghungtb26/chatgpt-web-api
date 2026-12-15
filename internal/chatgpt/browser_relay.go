package chatgpt

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxBrowserRelayResponse = 4 << 20
const maxBrowserRelayImageResponse = 64 << 20
const maxBrowserRelayErrorResponse = 64 << 10

var browserRelayBearerPattern = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/=-]+`)
var browserRelayCredentialHeaderPattern = regexp.MustCompile(`(?i)((?:openai-sentinel-(?:chat-requirements|proof|turnstile)-token|x-conduit-token|authorization|cookie|set-cookie|chatgpt-account-id|oai-device-id|oai-session-id)\s*:\s*)[^\r\n]+`)
var browserRelayJWTTokenPattern = regexp.MustCompile(`[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}`)
var browserRelayErrorCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)

// BrowserRelayError is a sanitized failure returned by the local browser
// transport. It preserves safe backpressure/timeout metadata without exposing
// browser headers or response bodies.
type BrowserRelayError struct {
	StatusCode int
	Code       string
	Message    string
	RetryAfter string
}

func (e *BrowserRelayError) Error() string {
	if e == nil {
		return "browser relay error"
	}
	if e.Code != "" && e.Message != "" {
		return fmt.Sprintf("browser relay HTTP %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("browser relay HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("browser relay HTTP %d", e.StatusCode)
}

// BrowserRelayBackend delegates generation and model discovery to an
// operator-controlled, persistent ChatGPT browser profile. The direct Web
// client remains an optional catalog fallback for older relay deployments.
type BrowserRelayBackend struct {
	URL         string
	APIKey      string
	Client      *http.Client
	Credentials CredentialSource
	Catalog     interface {
		Models(context.Context) ([]Model, error)
	}
}

func (b BrowserRelayBackend) Ready(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.URL, "/")+"/healthz", nil)
	if err != nil {
		return false
	}
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	setBrowserRelayRequestID(req, ctx)
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var health struct {
		OK            bool  `json:"ok"`
		Authenticated bool  `json:"authenticated"`
		FrontendReady *bool `json:"frontend_ready"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health); err != nil {
		return false
	}
	return health.OK && health.Authenticated && (health.FrontendReady == nil || *health.FrontendReady)
}

func (b BrowserRelayBackend) Models(ctx context.Context) ([]Model, error) {
	models, relayErr := b.relayModels(ctx)
	if relayErr == nil {
		return models, nil
	}
	if b.Catalog != nil {
		if fallback, err := b.Catalog.Models(ctx); err == nil {
			return fallback, nil
		}
	}
	return nil, relayErr
}

func (b BrowserRelayBackend) relayModels(ctx context.Context) ([]Model, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(b.URL, "/")+"/models", nil)
	if err != nil {
		return nil, fmt.Errorf("create browser relay model request: %w", err)
	}
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	setBrowserRelayRequestID(req, ctx)
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("browser relay model request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, browserRelayHTTPError(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBrowserRelayResponse+1))
	if err != nil {
		return nil, fmt.Errorf("read browser relay model response: %w", err)
	}
	if len(body) > maxBrowserRelayResponse {
		return nil, fmt.Errorf("browser relay model response exceeded the response limit")
	}
	models, err := parseModelCatalog(body)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("browser relay model catalog contained no selectable models")
	}
	return models, nil
}

func (b BrowserRelayBackend) refreshCredentials(ctx context.Context) error {
	if b.Credentials == nil {
		return nil
	}
	if _, err := b.Credentials.Current(ctx); err != nil {
		return fmt.Errorf("refresh browser relay credentials: %w", err)
	}
	return nil
}

func (b BrowserRelayBackend) Stream(ctx context.Context, in Request, emit func(Event) error) error {
	if in.ProjectID != "" {
		return fmt.Errorf("browser relay does not support verified ChatGPT project conversations")
	}
	if err := b.refreshCredentials(ctx); err != nil {
		return err
	}
	messages := make([]map[string]string, 0, len(in.Turns))
	for _, turn := range in.Turns {
		messages = append(messages, map[string]string{"role": turn.Role, "content": turn.Text})
	}
	// Match the direct transport's public-ID resolution before the relay
	// rewrites the official frontend request. In particular, public gpt-5.6
	// must select the explicit Sol catalog route in either transport.
	relayModel := resolveWebModelSlug(in.Model)
	payload, err := json.Marshal(map[string]any{"model": relayModel, "thinking_effort": in.ThinkingEffort, "messages": messages, "conversation_id": in.ConversationID, "attachments": in.Attachments})
	if err != nil {
		return fmt.Errorf("encode browser relay request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.URL, "/")+"/chat", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create browser relay request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/x-ndjson, application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	setBrowserRelayRequestID(req, ctx)
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("browser relay request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return browserRelayHTTPError(resp)
	}
	if mediaType, _, parseErr := mime.ParseMediaType(resp.Header.Get("Content-Type")); parseErr == nil && mediaType == "application/x-ndjson" {
		return consumeBrowserRelayStream(resp.Body, in, emit)
	}
	var output struct {
		Text           string   `json:"text"`
		ConversationID string   `json:"conversation_id"`
		ToolsUsed      []string `json:"tools_used"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxBrowserRelayResponse))
	if err := decoder.Decode(&output); err != nil {
		return fmt.Errorf("decode browser relay response: %w", err)
	}
	if strings.TrimSpace(output.Text) == "" {
		return fmt.Errorf("browser relay returned an empty assistant response")
	}
	for _, tool := range canonicalBrowserRelayTools(output.ToolsUsed) {
		if err := emit(Event{ToolUsed: tool}); err != nil {
			return err
		}
	}
	if err := emit(Event{Text: output.Text, ConversationID: output.ConversationID, AssistantMessageID: "browser-" + newUUID(), ResolvedModel: in.Model}); err != nil {
		return err
	}
	return emit(Event{Done: true, ResolvedModel: in.Model})
}

func consumeBrowserRelayStream(body io.Reader, in Request, emit func(Event) error) error {
	if emit == nil {
		return fmt.Errorf("browser relay stream has no event consumer")
	}
	type relayStreamEvent struct {
		Type           string   `json:"type"`
		Text           string   `json:"text"`
		ConversationID string   `json:"conversation_id"`
		ToolsUsed      []string `json:"tools_used"`
		Status         int      `json:"status"`
		Code           string   `json:"code"`
		Message        string   `json:"message"`
		RetryAfter     int      `json:"retry_after"`
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64<<10), maxBrowserRelayResponse)
	consumed := 0
	emittedText := false
	done := false
	assistantMessageID := "browser-" + newUUID()
	emittedTools := make(map[string]struct{})
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		consumed += len(scanner.Bytes()) + 1
		if consumed > maxBrowserRelayResponse {
			return fmt.Errorf("browser relay stream exceeded the response limit")
		}
		if len(line) == 0 {
			continue
		}
		var event relayStreamEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return fmt.Errorf("decode browser relay stream event: %w", err)
		}
		switch event.Type {
		case "text_delta":
			if done {
				return fmt.Errorf("browser relay stream emitted text after completion")
			}
			if event.Text == "" {
				continue
			}
			emittedText = true
			if err := emit(Event{Text: event.Text, AssistantMessageID: assistantMessageID, ResolvedModel: in.Model}); err != nil {
				return err
			}
		case "done":
			if done {
				return fmt.Errorf("browser relay stream completed more than once")
			}
			done = true
			if !emittedText {
				return fmt.Errorf("browser relay returned an empty assistant response")
			}
			for _, tool := range canonicalBrowserRelayTools(event.ToolsUsed) {
				if _, exists := emittedTools[tool]; exists {
					continue
				}
				emittedTools[tool] = struct{}{}
				if err := emit(Event{ToolUsed: tool}); err != nil {
					return err
				}
			}
			if err := emit(Event{ConversationID: event.ConversationID, AssistantMessageID: assistantMessageID, ResolvedModel: in.Model}); err != nil {
				return err
			}
			if err := emit(Event{Done: true, ResolvedModel: in.Model}); err != nil {
				return err
			}
		case "error":
			status := event.Status
			if status < 400 || status > 599 {
				status = http.StatusBadGateway
			}
			code := strings.TrimSpace(event.Code)
			if !browserRelayErrorCodePattern.MatchString(code) {
				code = ""
			}
			message := safeBrowserRelayErrorMessage(event.Message)
			var retryAfter string
			if event.RetryAfter > 0 && event.RetryAfter <= 3600 {
				retryAfter = strconv.Itoa(event.RetryAfter)
			}
			return &BrowserRelayError{StatusCode: status, Code: code, Message: message, RetryAfter: retryAfter}
		default:
			return fmt.Errorf("browser relay stream returned unknown event type %q", event.Type)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read browser relay stream: %w", err)
	}
	if !done {
		return fmt.Errorf("browser relay stream ended before completion")
	}
	return nil
}

func canonicalBrowserRelayTools(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		name := strings.ToLower(strings.TrimSpace(value))
		switch name {
		case "python", "file_search", "web_search":
		default:
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out
}

func (b BrowserRelayBackend) GenerateImage(ctx context.Context, in ImageGenerationRequest) (ImageGenerationResult, error) {
	if err := b.refreshCredentials(ctx); err != nil {
		return ImageGenerationResult{}, err
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return ImageGenerationResult{}, fmt.Errorf("encode browser relay image request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.URL, "/")+"/image", bytes.NewReader(payload))
	if err != nil {
		return ImageGenerationResult{}, fmt.Errorf("create browser relay image request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	setBrowserRelayRequestID(req, ctx)
	client := b.Client
	if client == nil {
		client = &http.Client{Timeout: 6 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return ImageGenerationResult{}, fmt.Errorf("browser relay image request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ImageGenerationResult{}, browserRelayHTTPError(resp)
	}
	var result ImageGenerationResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBrowserRelayImageResponse)).Decode(&result); err != nil {
		return ImageGenerationResult{}, fmt.Errorf("decode browser relay image response: %w", err)
	}
	if len(result.Images) != 1 || strings.TrimSpace(result.Images[0].DataBase64) == "" {
		return ImageGenerationResult{}, fmt.Errorf("browser relay returned no generated image")
	}
	return result, nil
}

func setBrowserRelayRequestID(req *http.Request, ctx context.Context) {
	if req == nil {
		return
	}
	if requestID := RequestIDFromContext(ctx); requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
}

func browserRelayHTTPError(resp *http.Response) error {
	fallback := &BrowserRelayError{StatusCode: resp.StatusCode, RetryAfter: safeBrowserRelayRetryAfter(resp.Header.Get("Retry-After"))}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBrowserRelayErrorResponse+1))
	if err != nil || len(body) == 0 || len(body) > maxBrowserRelayErrorResponse {
		return fallback
	}
	var document struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		return fallback
	}
	message := safeBrowserRelayErrorMessage(document.Error)
	if message == "" {
		return fallback
	}
	code := strings.TrimSpace(document.Code)
	if browserRelayErrorCodePattern.MatchString(code) {
		return &BrowserRelayError{StatusCode: resp.StatusCode, Code: code, Message: message, RetryAfter: fallback.RetryAfter}
	}
	return &BrowserRelayError{StatusCode: resp.StatusCode, Message: message, RetryAfter: fallback.RetryAfter}
}

func safeBrowserRelayRetryAfter(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 128 {
		return ""
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds >= 0 && seconds <= 3600 {
			return value
		}
		return ""
	}
	if _, err := http.ParseTime(value); err == nil {
		return value
	}
	return ""
}

func safeBrowserRelayErrorMessage(message string) string {
	message = browserRelayCredentialHeaderPattern.ReplaceAllString(message, "$1[redacted]")
	message = browserRelayBearerPattern.ReplaceAllString(message, "Bearer [redacted]")
	message = browserRelayJWTTokenPattern.ReplaceAllString(message, "[redacted-token]")
	if line, _, found := strings.Cut(message, "\n"); found {
		message = line
	}
	message = strings.TrimSpace(strings.ReplaceAll(message, "\r", ""))
	if len(message) > 1000 {
		message = message[:1000]
	}
	return message
}
