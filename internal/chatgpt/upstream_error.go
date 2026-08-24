package chatgpt

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

var (
	ErrCloudflareChallenge = errors.New("cloudflare challenge page returned by chatgpt upstream")
	ErrUpstreamForbidden   = errors.New("chatgpt upstream rejected the request")
	ErrRateLimited         = errors.New("chatgpt upstream rate limited the request")
	ErrRequestTooLarge     = errors.New("chatgpt upstream rejected an oversized request")
	ErrUpstreamNotFound    = errors.New("chatgpt upstream resource was not found")
)

// UpstreamError is a credential-safe diagnostic for a non-2xx ChatGPT Web
// response. It intentionally keeps only status and selected response metadata;
// request credentials and arbitrary response bodies are never included.
type UpstreamError struct {
	Cause       error
	StatusCode  int
	Message     string
	CFRay       string
	RequestID   string
	RetryAfter  string
	ContentType string
}

func (e *UpstreamError) Error() string {
	if e == nil {
		return "chatgpt upstream error"
	}
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	parts := []string{fmt.Sprintf("chatgpt upstream HTTP %d: %s", e.StatusCode, msg)}
	if e.CFRay != "" {
		parts = append(parts, "cf-ray="+e.CFRay)
	}
	if e.RequestID != "" {
		parts = append(parts, "request-id="+e.RequestID)
	}
	return strings.Join(parts, " ")
}

func (e *UpstreamError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func classifyUpstreamResponse(resp *http.Response) error {
	if resp == nil {
		return &UpstreamError{Message: "empty upstream response"}
	}

	cause := error(nil)
	message := "request failed"
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		cause = ErrAuthRequired
		message = "authentication was rejected"
	case http.StatusForbidden:
		if strings.EqualFold(strings.TrimSpace(resp.Header.Get("cf-mitigated")), "challenge") {
			cause = ErrCloudflareChallenge
			message = "Cloudflare returned a challenge page"
		} else {
			cause = ErrUpstreamForbidden
			message = "request was forbidden by the upstream service"
		}
	case http.StatusNotFound:
		cause = ErrUpstreamNotFound
		message = "endpoint, model, or short-lived upstream state was not found"
	case http.StatusRequestEntityTooLarge:
		cause = ErrRequestTooLarge
		message = "request payload is too large"
	case http.StatusTooManyRequests:
		cause = ErrRateLimited
		message = "rate limit reached"
	default:
		if detail := safeUpstreamMessage(resp.Body, resp.Header.Get("Content-Type")); detail != "" {
			message = detail
		}
	}

	return &UpstreamError{
		Cause:       cause,
		StatusCode:  resp.StatusCode,
		Message:     message,
		CFRay:       strings.TrimSpace(resp.Header.Get("cf-ray")),
		RequestID:   firstHeader(resp.Header, "x-request-id", "request-id", "openai-request-id"),
		RetryAfter:  strings.TrimSpace(resp.Header.Get("retry-after")),
		ContentType: strings.TrimSpace(resp.Header.Get("content-type")),
	}
}

func safeUpstreamMessage(r io.Reader, contentType string) string {
	if r == nil {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(r, 8<<10))
	if err != nil || len(b) == 0 {
		return ""
	}
	if !strings.Contains(strings.ToLower(contentType), "json") {
		return ""
	}
	var value any
	if json.Unmarshal(b, &value) != nil {
		return ""
	}
	var candidate string
	if obj, ok := value.(map[string]any); ok {
		candidate = stringField(obj, "message", "detail", "error")
		if nested, ok := obj["error"].(map[string]any); ok {
			if v := stringField(nested, "message", "detail", "code"); v != "" {
				candidate = v
			}
		}
	}
	candidate = strings.Join(strings.Fields(candidate), " ")
	if len(candidate) > 512 {
		candidate = candidate[:512] + "..."
	}
	return candidate
}

func stringField(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := obj[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstHeader(h http.Header, keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(h.Get(key)); v != "" {
			return v
		}
	}
	return ""
}
