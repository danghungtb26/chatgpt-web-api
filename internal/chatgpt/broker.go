package chatgpt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	maxRequirementsBrokerResponse = 128 << 10
	maxRequirementsHeaderValue    = 64 << 10
	maxRequirementsHeaders        = 16
)

var allowedRequirementsHeaders = map[string]struct{}{
	"openai-sentinel-chat-requirements-prepare-token": {},
	"openai-sentinel-chat-requirements-token":         {},
	"openai-sentinel-proof-token":                     {},
	"openai-sentinel-turnstile-token":                 {},
	"x-conduit-token":                                 {},
	"x-oai-is-client-observation":                     {},
	"x-oai-is-pending-updates":                        {},
	"x-openai-target-path":                            {},
	"x-openai-target-route":                           {},
}

var allowedRequirementsInputHeaders = map[string]struct{}{
	"oai-client-build-number": {},
	"oai-client-version":      {},
	"oai-device-id":           {},
	"oai-language":            {},
	"oai-session-id":          {},
	"x-oai-turn-trace-id":     {},
}

type HTTPRequirementsBroker struct {
	URL    string
	APIKey string
	Client *http.Client
}

// defaultRequirementsBrokerClient shares one connection pool across broker
// calls; a fresh http.Client per call would churn connections instead of
// reusing keep-alive sockets.
var defaultRequirementsBrokerClient = &http.Client{Timeout: 30 * time.Second}

func (b HTTPRequirementsBroker) Headers(ctx context.Context, in RequirementsInput) (map[string]string, error) {
	if strings.TrimSpace(b.URL) == "" {
		return map[string]string{}, nil
	}
	in.Headers = filterRequirementsInputHeaders(in.Headers)
	payload, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.URL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	client := b.Client
	if client == nil {
		client = defaultRequirementsBrokerClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRequirementsBrokerResponse))
		return nil, fmt.Errorf("requirements broker HTTP %d", resp.StatusCode)
	}
	var out struct {
		Headers map[string]string `json:"headers"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxRequirementsBrokerResponse))
	if err := decoder.Decode(&out); err != nil {
		return nil, fmt.Errorf("decode requirements broker response: %w", err)
	}
	return filterRequirementsHeaders(out.Headers)
}

func filterRequirementsInputHeaders(headers map[string]string) map[string]string {
	out := make(map[string]string)
	for rawName, value := range headers {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if _, ok := allowedRequirementsInputHeaders[name]; !ok || value == "" {
			continue
		}
		out[http.CanonicalHeaderKey(name)] = value
	}
	return out
}

func filterRequirementsHeaders(headers map[string]string) (map[string]string, error) {
	if len(headers) == 0 {
		return map[string]string{}, nil
	}
	if len(headers) > maxRequirementsHeaders {
		return nil, fmt.Errorf("requirements broker returned too many headers")
	}

	out := make(map[string]string, len(headers))
	for rawName, value := range headers {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if _, ok := allowedRequirementsHeaders[name]; !ok {
			return nil, fmt.Errorf("requirements broker returned unsupported header %q", rawName)
		}
		if len(value) > maxRequirementsHeaderValue {
			return nil, fmt.Errorf("requirements broker header %q is too large", rawName)
		}
		if strings.ContainsAny(value, "\r\n") {
			return nil, fmt.Errorf("requirements broker header %q contains a newline", rawName)
		}
		if value == "" {
			continue
		}
		out[http.CanonicalHeaderKey(name)] = value
	}
	return out, nil
}
