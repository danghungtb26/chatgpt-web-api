package chatgpt

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

var ErrAuthRequired = errors.New("chatgpt web session is missing or expired")

type Config struct {
	BaseURL            string
	Cookie             string
	AccessToken        string
	AccountID          string
	DeviceID           string
	UserAgent          string
	Language           string
	ClientVersion      string
	ClientBuildNumber  string
	Timezone           string
	TimezoneOffsetMin  int
	Timeout            time.Duration
	UpstreamMaxRetries int
	// StreamMaxHandoffs bounds resumed-stream segments per turn. Zero selects
	// the default; modern Web streams segment often, so the default is generous.
	StreamMaxHandoffs int
	Requirements      RequirementsProvider
	Credentials       CredentialSource
}

type Client struct {
	baseURL            string
	userAgent          string
	language           string
	clientVersion      string
	clientBuildNumber  string
	timezone           string
	timezoneOffsetMin  int
	http               *http.Client
	requirements       RequirementsProvider
	credentials        CredentialSource
	upstreamMaxRetries int
	streamMaxHandoffs  int

	mu                sync.Mutex
	cookie            string
	accessToken       string
	tokenExpiry       time.Time
	staticAccessToken string
	accountID         string
	deviceID          string
	modelCache        []Model
	modelCacheAccount string
	modelCacheUntil   time.Time
	sessionExchange   chan struct{}
	modelRefresh      chan struct{}
}

type RequirementsProvider interface {
	Headers(ctx context.Context, in RequirementsInput) (map[string]string, error)
}

type RequirementsInput struct {
	ContractVersion string            `json:"contract_version"`
	BaseURL         string            `json:"base_url"`
	Model           string            `json:"model"`
	Headers         map[string]string `json:"headers"`
	PrepareContext  PrepareContext    `json:"prepare_context"`
}

type NoopRequirements struct{}

func (NoopRequirements) Headers(context.Context, RequirementsInput) (map[string]string, error) {
	return map[string]string{}, nil
}

func New(cfg Config) *Client {
	req := cfg.Requirements
	if req == nil {
		req = NoopRequirements{}
	}
	retries := cfg.UpstreamMaxRetries
	if retries < 0 {
		retries = 0
	}
	if retries > 5 {
		retries = 5
	}
	streamMaxHandoffs := cfg.StreamMaxHandoffs
	if streamMaxHandoffs <= 0 {
		streamMaxHandoffs = defaultMaxStreamHandoffs
	}
	if streamMaxHandoffs > 512 {
		streamMaxHandoffs = 512
	}
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	manualCookie, infraCookies := splitCloudflareCookies(cfg.Cookie)
	jar := newCloudflareJar()
	if u, err := http.NewRequest(http.MethodGet, baseURL, nil); err == nil {
		jar.SetCookies(u.URL, infraCookies)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 128
	transport.MaxIdleConnsPerHost = 32
	transport.IdleConnTimeout = 90 * time.Second
	transport.ForceAttemptHTTP2 = true
	headerTimeout := cfg.Timeout
	if headerTimeout <= 0 {
		headerTimeout = 3 * time.Minute
	}
	connectTimeout := headerTimeout
	if connectTimeout > 30*time.Second {
		connectTimeout = 30 * time.Second
	}
	transport.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = connectTimeout
	transport.ResponseHeaderTimeout = headerTimeout

	language := strings.TrimSpace(cfg.Language)
	if language == "" {
		language = "en-US"
	}
	tz := strings.TrimSpace(cfg.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	device := strings.TrimSpace(cfg.DeviceID)
	if device == "" {
		seed := normalizeCookie(cfg.Cookie)
		if seed != "" {
			device = deviceID(seed)
		}
	}
	if device == "" {
		// OAuth-only deployments have no cookie to derive a stable device from.
		// ChatGPT Web integrity state is device-scoped, so every turn must still
		// present the same identifier: generate one per process.
		device = newUUID()
	}

	return &Client{
		baseURL:            baseURL,
		userAgent:          strings.TrimSpace(cfg.UserAgent),
		language:           language,
		clientVersion:      strings.TrimSpace(cfg.ClientVersion),
		clientBuildNumber:  strings.TrimSpace(cfg.ClientBuildNumber),
		timezone:           tz,
		timezoneOffsetMin:  cfg.TimezoneOffsetMin,
		http:               &http.Client{Transport: transport, Jar: jar},
		requirements:       req,
		credentials:        cfg.Credentials,
		upstreamMaxRetries: retries,
		streamMaxHandoffs:  streamMaxHandoffs,
		cookie:             manualCookie,
		staticAccessToken:  strings.TrimSpace(cfg.AccessToken),
		accountID:          strings.TrimSpace(cfg.AccountID),
		deviceID:           device,
	}
}

func (c *Client) Stream(ctx context.Context, in Request, emit func(Event) error) error {
	if in.ProjectID != "" && in.ConversationID != "" {
		if err := c.verifyProjectConversation(ctx, in.ConversationID, in.ProjectID); err != nil {
			return err
		}
	}
	if len(in.Attachments) > maxDirectAttachments {
		return fmt.Errorf("at most %d attachments are supported per turn, got %d", maxDirectAttachments, len(in.Attachments))
	}
	uploaded, err := c.prepareDocumentAttachments(ctx, in.Attachments)
	if err != nil {
		return err
	}
	images, err := c.prepareImageAttachments(ctx, in.Attachments)
	if err != nil {
		return err
	}
	if strings.TrimSpace(in.Model) == "" {
		in.Model = "auto"
	}
	in.Model = resolveWebModelSlug(in.Model)
	body := buildConversationPayload(in, c.timezone, c.timezoneOffsetMin)
	if len(uploaded) != 0 || len(images) != 0 {
		messages, _ := body["messages"].([]map[string]any)
		if len(messages) != 0 {
			last := messages[len(messages)-1]
			metadata, _ := last["metadata"].(map[string]any)
			if metadata == nil {
				metadata = map[string]any{}
			}
			existing, _ := metadata["attachments"].([]any)
			for _, doc := range uploaded {
				existing = append(existing, map[string]any{
					"id":        doc.fileID,
					"name":      doc.name,
					"size":      doc.size,
					"mime_type": doc.mimeType,
				})
			}
			for _, img := range images {
				existing = append(existing, map[string]any{
					"id":        img.fileID,
					"name":      img.name,
					"size":      img.size,
					"mime_type": img.mimeType,
				})
			}
			metadata["attachments"] = existing
			last["metadata"] = metadata

			// Images ride in the content parts as asset pointers so the model
			// receives them as visual input, exactly like the composer does.
			// Mixed text+image parts use the multimodal_text content type.
			if len(images) != 0 {
				content, _ := last["content"].(map[string]any)
				if content == nil {
					content = map[string]any{}
					last["content"] = content
				}
				parts := anySlice(content["parts"])
				content["content_type"] = "multimodal_text"
				for _, img := range images {
					pointer := map[string]any{
						"content_type":  "image_asset_pointer",
						"asset_pointer": "file-service://" + img.fileID,
						"size_bytes":    img.size,
						"fovea":         nil,
						"metadata":      map[string]any{"dalle": nil, "gizmo": nil},
					}
					if img.width > 0 {
						pointer["width"] = img.width
						pointer["height"] = img.height
					}
					parts = append(parts, pointer)
				}
				content["parts"] = parts
			}
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if dump := os.Getenv("GPTWEB_DEBUG_PAYLOAD_FILE"); dump != "" && len(images) != 0 {
		_ = os.WriteFile(dump, payload, 0o600)
	}

	endpoint := c.baseURL + "/backend-api/f/conversation"
	var lastErr error
	retriedAuth := false
	for attempt := 0; attempt <= c.upstreamMaxRetries; attempt++ {
		if attempt > 0 {
			delay, ok := upstreamRetryDelay(lastErr, attempt)
			if !ok {
				return lastErr
			}
			if err := waitForRetry(ctx, delay); err != nil {
				return err
			}
		}

		token, cookie, accountID, err := c.session(ctx)
		if err != nil {
			return err
		}
		sessionID := newUUID()
		turnTraceID := newUUID()
		baseHeaders := c.webHeaders(c.deviceID, sessionID)
		baseHeaders["X-OAI-Turn-Trace-Id"] = turnTraceID
		reqHeaders, err := c.requirements.Headers(ctx, RequirementsInput{
			ContractVersion: requirementsContractVersion,
			BaseURL:         c.baseURL,
			Model:           in.Model,
			Headers:         cloneHeaders(baseHeaders),
			PrepareContext:  buildPrepareContext(in, c.timezone, c.timezoneOffsetMin),
		})
		if err != nil {
			return fmt.Errorf("requirements: %w", err)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		for k, v := range baseHeaders {
			req.Header.Set(k, v)
		}
		for k, v := range reqHeaders {
			req.Header.Set(k, v)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if accountID != "" {
			req.Header.Set("ChatGPT-Account-ID", accountID)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")

		resp, err := c.http.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if in.ProjectID != "" {
				var events []Event
				var conversationID string
				buffered := 0
				collect := func(event Event) error {
					buffered += len(event.Text)
					if buffered > 8<<20 || len(events) >= 100000 {
						return errors.New("project conversation response too large")
					}
					if event.ConversationID != "" {
						conversationID = event.ConversationID
					}
					events = append(events, event)
					return nil
				}
				err = c.consumeConversationStream(ctx, resp.Body, token, cookie, accountID, baseHeaders, turnTraceID, collect)
				_ = resp.Body.Close()
				if err != nil {
					return err
				}
				if conversationID == "" || (in.ConversationID != "" && conversationID != in.ConversationID) {
					return errors.New("project conversation ID could not be verified")
				}
				if err = c.verifyProjectConversation(ctx, conversationID, in.ProjectID); err != nil {
					return err
				}
				for _, event := range events {
					if err = emit(event); err != nil {
						return err
					}
				}
				return nil
			}
			if os.Getenv("GPTWEB_DEBUG_WIRE") == "1" {
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				dump := os.Getenv("GPTWEB_DEBUG_SSE_FILE")
				if dump == "" {
					dump = "sse-dump.txt"
				}
				_ = os.WriteFile(dump, raw, 0o600)
				return c.consumeConversationStream(ctx, bytes.NewReader(raw), token, cookie, accountID, baseHeaders, turnTraceID, emit)
			}
			err = c.consumeConversationStream(ctx, resp.Body, token, cookie, accountID, baseHeaders, turnTraceID, emit)
			_ = resp.Body.Close()
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized {
			c.invalidateToken()
		}
		lastErr = classifyUpstreamResponse(resp)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && !retriedAuth {
			// Codex Desktop refreshes once after an authenticated 401; a rotated
			// credential file should not surface as a failed request.
			retriedAuth = true
			continue
		}
		if attempt >= c.upstreamMaxRetries || !c.retryableUpstreamError(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

func (c *Client) retryableUpstreamError(err error) bool {
	var upstream *UpstreamError
	if !errors.As(err, &upstream) {
		return false
	}
	switch upstream.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusForbidden:
		_, noRequirements := c.requirements.(NoopRequirements)
		return !noRequirements && (errors.Is(err, ErrCloudflareChallenge) || errors.Is(err, ErrUpstreamForbidden))
	default:
		return false
	}
}

func upstreamRetryDelay(err error, retryNumber int) (time.Duration, bool) {
	const maxRetryAfter = 2 * time.Second
	var upstream *UpstreamError
	if errors.As(err, &upstream) && strings.TrimSpace(upstream.RetryAfter) != "" {
		raw := strings.TrimSpace(upstream.RetryAfter)
		if seconds, parseErr := strconv.Atoi(raw); parseErr == nil {
			if seconds > int(maxRetryAfter/time.Second) {
				return 0, false
			}
			if seconds > 0 {
				return time.Duration(seconds) * time.Second, true
			}
		} else if when, parseErr := http.ParseTime(raw); parseErr == nil {
			delay := time.Until(when)
			if delay > maxRetryAfter {
				return 0, false
			}
			if delay > 0 {
				return delay, true
			}
		}
	}
	delay := 100 * time.Millisecond
	for n := 1; n < retryNumber; n++ {
		delay *= 2
	}
	if delay > 500*time.Millisecond {
		delay = 500 * time.Millisecond
	}
	return delay, true
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// anySlice normalizes a JSON parts array that may have been built as []string
// or []any into a uniform []any for mixed text/asset content.
func anySlice(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []string:
		out := make([]any, len(typed))
		for i, s := range typed {
			out[i] = s
		}
		return out
	default:
		return []any{}
	}
}

func (c *Client) session(ctx context.Context) (token, cookie, accountID string, err error) {
	if c.credentials != nil {
		snapshot, err := c.credentials.Current(ctx)
		if err != nil {
			return "", "", "", err
		}
		if strings.TrimSpace(snapshot.AccessToken) == "" {
			return "", "", "", ErrAuthRequired
		}
		c.mu.Lock()
		cookie = c.cookie
		c.mu.Unlock()
		return snapshot.AccessToken, cookie, snapshot.AccountID, nil
	}
	if c.staticAccessToken != "" {
		c.mu.Lock()
		cookie = c.cookie
		c.mu.Unlock()
		return c.staticAccessToken, cookie, c.accountID, nil
	}
	c.mu.Lock()
	if c.accessToken != "" && time.Now().Before(c.tokenExpiry) {
		token, cookie = c.accessToken, c.cookie
		c.mu.Unlock()
		return token, cookie, c.accountID, nil
	}
	cookie = c.cookie
	if c.sessionExchange != nil {
		waiting := c.sessionExchange
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", "", "", ctx.Err()
		case <-waiting:
			return c.session(ctx)
		}
	}
	c.sessionExchange = make(chan struct{})
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.sessionExchange != nil {
			close(c.sessionExchange)
			c.sessionExchange = nil
		}
		c.mu.Unlock()
	}()
	if cookie == "" {
		return "", "", "", ErrAuthRequired
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/auth/session", nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Accept", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	req.Header.Set("Referer", c.baseURL+"/")

	var resp *http.Response
	for attempt := 0; attempt < 3; attempt++ {
		resp, err = c.http.Do(req)
		if err == nil && resp.StatusCode != http.StatusBadGateway && resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusGatewayTimeout {
			break
		}
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
			resp.Body.Close()
		}
		if attempt == 2 {
			if err != nil {
				return "", "", "", err
			}
			return "", "", "", fmt.Errorf("session exchange HTTP %d", resp.StatusCode)
		}
		if err := waitForRetry(ctx, time.Duration(75*(attempt+1)+int(time.Now().UnixNano()%50))*time.Millisecond); err != nil {
			return "", "", "", err
		}
	}
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", "", "", ErrAuthRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		return "", "", "", fmt.Errorf("session exchange HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var data struct {
		AccessToken string `json:"accessToken"`
		Expires     string `json:"expires"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return "", "", "", fmt.Errorf("decode session: %w", err)
	}
	if data.AccessToken == "" {
		return "", "", "", ErrAuthRequired
	}

	expires := time.Now().Add(5 * time.Minute)
	if t, e := time.Parse(time.RFC3339, data.Expires); e == nil && t.Before(expires) {
		expires = t
	}
	updatedCookie := mergeSetCookies(cookie, resp.Cookies())

	c.mu.Lock()
	c.accessToken = data.AccessToken
	c.tokenExpiry = expires
	c.cookie = updatedCookie
	c.mu.Unlock()
	return data.AccessToken, updatedCookie, c.accountID, nil
}

func (c *Client) invalidateToken() {
	if invalidator, ok := c.credentials.(credentialInvalidator); ok {
		invalidator.Invalidate()
	}
	c.mu.Lock()
	c.accessToken = ""
	c.tokenExpiry = time.Time{}
	c.mu.Unlock()
}

func (c *Client) webHeaders(deviceID, sessionID string) map[string]string {
	headers := map[string]string{
		"Accept-Language": c.language + ",en;q=0.9",
		"Cache-Control":   "no-cache",
		"Origin":          c.baseURL,
		"Pragma":          "no-cache",
		"Referer":         c.baseURL + "/",
		"OAI-Language":    c.language,
		"OAI-Session-Id":  sessionID,
	}
	if c.userAgent != "" {
		headers["User-Agent"] = c.userAgent
	}
	if deviceID != "" {
		headers["OAI-Device-Id"] = deviceID
	}
	if c.clientVersion != "" {
		headers["OAI-Client-Version"] = c.clientVersion
	}
	if c.clientBuildNumber != "" {
		headers["OAI-Client-Build-Number"] = c.clientBuildNumber
	}
	return headers
}

func cloneHeaders(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func buildConversationPayload(in Request, timezone string, timezoneOffsetMin int) map[string]any {
	continuing := strings.TrimSpace(in.ConversationID) != "" && strings.TrimSpace(in.ParentMessageID) != ""
	webTurns := freshConversationTurns(in.Turns)
	if continuing {
		webTurns = continuationTurns(in.Turns)
	}
	messages := make([]map[string]any, 0, len(webTurns))
	for _, t := range webTurns {
		messages = append(messages, map[string]any{
			"id":      newUUID(),
			"author":  map[string]any{"role": t.Role},
			"content": map[string]any{"content_type": "text", "parts": []string{t.Text}},
			"metadata": map[string]any{
				"selected_github_repos":     []any{},
				"selected_all_github_repos": false,
				"serialization_metadata":    map[string]any{"custom_symbol_offsets": []any{}},
			},
			"create_time": float64(time.Now().UnixMilli()) / 1000,
		})
	}
	if strings.TrimSpace(timezone) == "" {
		timezone = "UTC"
	}
	parentMessageID := "client-created-root"
	historyDisabled := true
	if continuing {
		parentMessageID = strings.TrimSpace(in.ParentMessageID)
		historyDisabled = false
	}
	if in.HistoryDisabled != nil {
		historyDisabled = *in.HistoryDisabled
	}
	payload := map[string]any{
		"action":                               "next",
		"messages":                             messages,
		"parent_message_id":                    parentMessageID,
		"model":                                in.Model,
		"client_prepare_state":                 "none",
		"timezone_offset_min":                  timezoneOffsetMin,
		"timezone":                             timezone,
		"history_and_training_disabled":        historyDisabled,
		"conversation_mode":                    map[string]any{"kind": "primary_assistant"},
		"enable_message_followups":             true,
		"system_hints":                         []any{},
		"supports_buffering":                   true,
		"supported_encodings":                  []string{"v1"},
		"client_contextual_info":               map[string]any{"app_name": "chatgpt.com"},
		"paragen_cot_summary_display_override": "allow",
		"force_parallel_switch":                "auto",
	}
	if continuing {
		payload["conversation_id"] = strings.TrimSpace(in.ConversationID)
	}
	if in.ProjectID != "" {
		payload["gizmo_id"] = in.ProjectID
		payload["conversation_mode"] = map[string]any{"kind": "gizmo_interaction", "gizmo_id": in.ProjectID}
	}
	if in.ThinkingEffort != "" {
		payload["thinking_effort"] = in.ThinkingEffort
	}
	return payload
}

func continuationTurns(turns []Turn) []Turn {
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == "user" && strings.TrimSpace(turns[i].Text) != "" {
			return []Turn{{Role: "user", Text: turns[i].Text}}
		}
	}
	return nil
}

func freshConversationTurns(turns []Turn) []Turn {
	if len(turns) == 0 {
		return nil
	}

	lastMeaningful := -1
	for i, turn := range turns {
		if strings.TrimSpace(turn.Text) != "" && turn.Role != "system" {
			lastMeaningful = i
		}
	}
	if lastMeaningful < 0 || turns[lastMeaningful].Role != "user" {
		out := make([]Turn, len(turns))
		copy(out, turns)
		return out
	}

	currentUser := turns[lastMeaningful]
	systemParts := make([]string, 0)
	history := make([]string, 0)
	for i, turn := range turns {
		text := strings.TrimSpace(turn.Text)
		if text == "" {
			continue
		}
		switch turn.Role {
		case "system":
			systemParts = append(systemParts, text)
		case "user", "assistant":
			if i >= lastMeaningful {
				continue
			}
			label := "User"
			if turn.Role == "assistant" {
				label = "Assistant"
			}
			history = append(history, label+": "+text)
		}
	}
	if len(history) != 0 {
		systemParts = append(systemParts, "Prior conversation (for context — answer only the new user message below):\n\n"+strings.Join(history, "\n\n"))
	}

	out := make([]Turn, 0, 2)
	if len(systemParts) != 0 {
		out = append(out, Turn{Role: "system", Text: strings.Join(systemParts, "\n\n")})
	}
	out = append(out, Turn{Role: "user", Text: currentUser.Text})
	return out
}

func parseSSE(r io.Reader, emit func(Event) error) error {
	return parseWebSSE(r, emit)
}

func normalizeCookie(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 7 && strings.EqualFold(s[:7], "cookie:") {
		s = strings.TrimSpace(s[7:])
	}
	if s == "" || strings.Contains(s, "=") {
		return s
	}
	return "__Secure-next-auth.session-token=" + s
}

func mergeSetCookies(original string, set []*http.Cookie) string {
	if len(set) == 0 {
		return original
	}
	m := make(map[string]string)
	order := make([]string, 0)
	for _, pair := range strings.Split(original, ";") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		parts := strings.SplitN(pair, "=", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if _, ok := m[name]; !ok {
			order = append(order, name)
		}
		m[name] = parts[1]
	}
	for _, ck := range set {
		if ck.Name == "" || isCloudflareCookieName(ck.Name) {
			continue
		}
		if _, ok := m[ck.Name]; !ok {
			order = append(order, ck.Name)
		}
		if ck.MaxAge < 0 {
			delete(m, ck.Name)
			continue
		}
		m[ck.Name] = ck.Value
	}
	out := make([]string, 0, len(m))
	for _, name := range order {
		if v, ok := m[name]; ok {
			out = append(out, name+"="+v)
		}
	}
	return strings.Join(out, "; ")
}

func deviceID(cookie string) string {
	h := sha256.Sum256([]byte(cookie))
	x := hex.EncodeToString(h[:16])
	return fmt.Sprintf("%s-%s-4%s-8%s-%s", x[:8], x[8:12], x[13:16], x[17:20], x[20:32])
}

func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
