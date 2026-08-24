package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const maxSmokeResponseBody = 8 << 20

type configuration struct {
	BaseURL string
	APIKey  string
	Model   string
	Timeout time.Duration
}

type smokeReport struct {
	OK         bool          `json:"ok"`
	BaseURL    string        `json:"base_url"`
	Model      string        `json:"model,omitempty"`
	StartedAt  string        `json:"started_at"`
	DurationMS int64         `json:"duration_ms"`
	Checks     []checkResult `json:"checks"`
}

type checkResult struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	Status     int    `json:"status,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	RequestID  string `json:"request_id,omitempty"`
	ErrorType  string `json:"error_type,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
	Message    string `json:"message,omitempty"`
}

type modelList struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
}

type responsesResponse struct {
	ID     string `json:"id"`
	Output []struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
}

type apiErrorResponse struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

type smokeClient struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

func main() {
	cfg, err := loadConfiguration()
	if err != nil {
		writeReport(smokeReport{
			OK:        false,
			StartedAt: time.Now().UTC().Format(time.RFC3339),
			Checks: []checkResult{{
				Name:      "configuration",
				OK:        false,
				ErrorType: "configuration_error",
				Message:   err.Error(),
			}},
		})
		os.Exit(2)
	}

	report := runSmoke(cfg)
	writeReport(report)
	if !report.OK {
		os.Exit(1)
	}
}

func loadConfiguration() (configuration, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("GPTWEB_SMOKE_BASE_URL")), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8787"
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return configuration{}, errors.New("GPTWEB_SMOKE_BASE_URL must be an absolute http(s) URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return configuration{}, errors.New("GPTWEB_SMOKE_BASE_URL must use http or https")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return configuration{}, errors.New("GPTWEB_SMOKE_BASE_URL must not contain userinfo, query, or fragment")
	}

	apiKey := strings.TrimSpace(os.Getenv("GPTWEB_SMOKE_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("GPTWEB_API_KEY"))
	}

	timeout := 120 * time.Second
	if raw := strings.TrimSpace(os.Getenv("GPTWEB_SMOKE_TIMEOUT_SECONDS")); raw != "" {
		var seconds int
		if _, err := fmt.Sscan(raw, &seconds); err != nil || seconds <= 0 {
			return configuration{}, errors.New("GPTWEB_SMOKE_TIMEOUT_SECONDS must be a positive integer")
		}
		timeout = time.Duration(seconds) * time.Second
	}

	return configuration{
		BaseURL: baseURL,
		APIKey:  apiKey,
		Model:   strings.TrimSpace(os.Getenv("GPTWEB_SMOKE_MODEL")),
		Timeout: timeout,
	}, nil
}

func runSmoke(cfg configuration) smokeReport {
	started := time.Now()
	report := smokeReport{
		OK:        true,
		BaseURL:   safeBaseURL(cfg.BaseURL),
		StartedAt: started.UTC().Format(time.RFC3339),
		Checks:    make([]checkResult, 0, 8),
	}
	client := &smokeClient{
		baseURL: cfg.BaseURL,
		apiKey:  cfg.APIKey,
		http:    &http.Client{Timeout: cfg.Timeout},
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
	defer cancel()

	health := client.simpleGET(ctx, "liveness", "/healthz", http.StatusOK)
	report.add(health)
	if !health.OK {
		return report.finish(started)
	}

	ready := client.simpleGET(ctx, "readiness", "/readyz", http.StatusOK)
	report.add(ready)
	if !ready.OK {
		return report.finish(started)
	}

	modelsCheck, models := client.models(ctx)
	report.add(modelsCheck)
	if !modelsCheck.OK {
		return report.finish(started)
	}
	model, err := selectModel(cfg.Model, models)
	if err != nil {
		report.add(checkResult{
			Name:      "model_selection",
			OK:        false,
			ErrorType: "model_selection_error",
			Message:   err.Error(),
		})
		return report.finish(started)
	}
	report.Model = model

	chatToken := "chat-" + randomToken()
	report.add(client.chat(ctx, model, chatToken, false))

	chatStreamToken := "chat-stream-" + randomToken()
	report.add(client.chat(ctx, model, chatStreamToken, true))

	responsesToken := "responses-stream-" + randomToken()
	report.add(client.responsesStream(ctx, model, responsesToken))

	memoryToken := "memory-" + randomToken()
	firstCheck, responseID := client.responsesRemember(ctx, model, memoryToken)
	report.add(firstCheck)
	if firstCheck.OK {
		report.add(client.responsesRecall(ctx, model, responseID, memoryToken))
	}

	return report.finish(started)
}

func (r *smokeReport) add(check checkResult) {
	r.Checks = append(r.Checks, check)
	if !check.OK {
		r.OK = false
	}
}

func (r smokeReport) finish(started time.Time) smokeReport {
	r.DurationMS = time.Since(started).Milliseconds()
	return r
}

func (c *smokeClient) simpleGET(ctx context.Context, name, path string, expectedStatus int) checkResult {
	started := time.Now()
	status, headers, body, err := c.request(ctx, http.MethodGet, path, nil)
	check := baseCheck(name, started, status, headers)
	if err != nil {
		return failedCheck(check, "transport_error", "", err.Error())
	}
	if status != expectedStatus {
		return apiFailure(check, body, fmt.Sprintf("expected HTTP %d", expectedStatus))
	}
	check.OK = true
	return check
}

func (c *smokeClient) models(ctx context.Context) (checkResult, []string) {
	started := time.Now()
	status, headers, body, err := c.request(ctx, http.MethodGet, "/v1/models", nil)
	check := baseCheck("models", started, status, headers)
	if err != nil {
		return failedCheck(check, "transport_error", "", err.Error()), nil
	}
	if status != http.StatusOK {
		return apiFailure(check, body, "model catalog request failed"), nil
	}
	var response modelList
	if err := json.Unmarshal(body, &response); err != nil {
		return failedCheck(check, "invalid_response", "", "model catalog was not valid JSON"), nil
	}
	models := make([]string, 0, len(response.Data))
	for _, model := range response.Data {
		if id := strings.TrimSpace(model.ID); id != "" {
			models = append(models, id)
		}
	}
	if len(models) == 0 {
		return failedCheck(check, "invalid_response", "", "model catalog contained no models"), nil
	}
	check.OK = true
	return check, models
}

func selectModel(requested string, models []string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested != "" {
		for _, model := range models {
			if model == requested {
				return requested, nil
			}
		}
		return "", fmt.Errorf("requested model %q is not present in the authenticated account catalog", requested)
	}
	for _, model := range models {
		if model != "auto" {
			return model, nil
		}
	}
	for _, model := range models {
		if model == "auto" {
			return model, nil
		}
	}
	return "", errors.New("no selectable model was found")
}

func (c *smokeClient) chat(ctx context.Context, model, token string, stream bool) checkResult {
	name := "chat_non_streaming"
	if stream {
		name = "chat_streaming"
	}
	started := time.Now()
	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{{
			"role":    "user",
			"content": "Reply with exactly this token and nothing else: " + token,
		}},
		"stream": stream,
	}
	status, headers, body, err := c.request(ctx, http.MethodPost, "/v1/chat/completions", payload)
	check := baseCheck(name, started, status, headers)
	if err != nil {
		return failedCheck(check, "transport_error", "", err.Error())
	}
	if status != http.StatusOK {
		return apiFailure(check, body, "chat request failed")
	}

	var output string
	if stream {
		output, err = parseChatStream(body)
	} else {
		var response chatResponse
		if err = json.Unmarshal(body, &response); err == nil && len(response.Choices) != 0 {
			output = response.Choices[0].Message.Content
		}
	}
	if err != nil {
		return failedCheck(check, "invalid_response", "", "chat response could not be decoded")
	}
	if strings.TrimSpace(output) != token {
		return failedCheck(check, "semantic_mismatch", "", "chat response did not exactly match the requested smoke token")
	}
	check.OK = true
	return check
}

func (c *smokeClient) responsesStream(ctx context.Context, model, token string) checkResult {
	started := time.Now()
	payload := map[string]any{
		"model":  model,
		"input":  "Reply with exactly this token and nothing else: " + token,
		"stream": true,
	}
	status, headers, body, err := c.request(ctx, http.MethodPost, "/v1/responses", payload)
	check := baseCheck("responses_streaming", started, status, headers)
	if err != nil {
		return failedCheck(check, "transport_error", "", err.Error())
	}
	if status != http.StatusOK {
		return apiFailure(check, body, "Responses streaming request failed")
	}
	output, err := parseResponsesStream(body)
	if err != nil {
		return failedCheck(check, "invalid_response", "", "Responses stream could not be decoded")
	}
	if strings.TrimSpace(output) != token {
		return failedCheck(check, "semantic_mismatch", "", "Responses stream did not exactly match the requested smoke token")
	}
	check.OK = true
	return check
}

func (c *smokeClient) responsesRemember(ctx context.Context, model, token string) (checkResult, string) {
	started := time.Now()
	payload := map[string]any{
		"model": model,
		"input": "Remember this token for the next message: " + token + ". Reply with exactly READY.",
	}
	status, headers, body, err := c.request(ctx, http.MethodPost, "/v1/responses", payload)
	check := baseCheck("responses_continuation_create", started, status, headers)
	if err != nil {
		return failedCheck(check, "transport_error", "", err.Error()), ""
	}
	if status != http.StatusOK {
		return apiFailure(check, body, "initial Responses continuation request failed"), ""
	}
	var response responsesResponse
	if err := json.Unmarshal(body, &response); err != nil || strings.TrimSpace(response.ID) == "" {
		return failedCheck(check, "invalid_response", "", "initial Responses object did not contain a response ID"), ""
	}
	check.OK = true
	return check, response.ID
}

func (c *smokeClient) responsesRecall(ctx context.Context, model, responseID, token string) checkResult {
	started := time.Now()
	payload := map[string]any{
		"model":                model,
		"input":                "Return only the token I asked you to remember.",
		"previous_response_id": responseID,
	}
	status, headers, body, err := c.request(ctx, http.MethodPost, "/v1/responses", payload)
	check := baseCheck("responses_continuation_recall", started, status, headers)
	if err != nil {
		return failedCheck(check, "transport_error", "", err.Error())
	}
	if status != http.StatusOK {
		return apiFailure(check, body, "continued Responses request failed")
	}
	var response responsesResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return failedCheck(check, "invalid_response", "", "continued Responses object was not valid JSON")
	}
	if !strings.Contains(responseOutputText(response), token) {
		return failedCheck(check, "semantic_mismatch", "", "continued response did not recall the smoke token")
	}
	check.OK = true
	return check
}

func (c *smokeClient) request(ctx context.Context, method, path string, payload any) (int, http.Header, []byte, error) {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, nil, err
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxSmokeResponseBody+1))
	if err != nil {
		return resp.StatusCode, resp.Header.Clone(), nil, err
	}
	if len(responseBody) > maxSmokeResponseBody {
		return resp.StatusCode, resp.Header.Clone(), nil, errors.New("response exceeded smoke-client size limit")
	}
	return resp.StatusCode, resp.Header.Clone(), responseBody, nil
}

func parseChatStream(body []byte) (string, error) {
	var output strings.Builder
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64<<10), maxSmokeResponseBody)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			continue
		}
		var chunk chatResponse
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return "", err
		}
		if len(chunk.Choices) != 0 {
			output.WriteString(chunk.Choices[0].Delta.Content)
		}
	}
	return output.String(), scanner.Err()
}

func parseResponsesStream(body []byte) (string, error) {
	var output strings.Builder
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 64<<10), maxSmokeResponseBody)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			continue
		}
		var event struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return "", err
		}
		if event.Type == "response.output_text.delta" {
			output.WriteString(event.Delta)
		}
	}
	return output.String(), scanner.Err()
}

func responseOutputText(response responsesResponse) string {
	var output strings.Builder
	for _, item := range response.Output {
		for _, content := range item.Content {
			if content.Type == "output_text" {
				output.WriteString(content.Text)
			}
		}
	}
	return output.String()
}

func baseCheck(name string, started time.Time, status int, headers http.Header) checkResult {
	return checkResult{
		Name:       name,
		Status:     status,
		DurationMS: time.Since(started).Milliseconds(),
		RequestID:  strings.TrimSpace(headers.Get("X-Request-ID")),
	}
}

func failedCheck(check checkResult, errorType, code, message string) checkResult {
	check.OK = false
	check.ErrorType = errorType
	check.ErrorCode = code
	check.Message = message
	return check
}

func apiFailure(check checkResult, body []byte, fallback string) checkResult {
	var response apiErrorResponse
	if json.Unmarshal(body, &response) == nil {
		message := fallback
		if strings.TrimSpace(response.Error.Message) != "" {
			message = boundedMessage(response.Error.Message)
		}
		return failedCheck(check, response.Error.Type, response.Error.Code, message)
	}
	return failedCheck(check, "http_error", "", fallback)
}

func boundedMessage(message string) string {
	message = strings.TrimSpace(message)
	if len(message) > 240 {
		return message[:240] + "..."
	}
	return message
}

func randomToken() string {
	var entropy [8]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(entropy[:])
}

func safeBaseURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + strings.TrimRight(parsed.EscapedPath(), "/")
}

func writeReport(report smokeReport) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(report)
}
