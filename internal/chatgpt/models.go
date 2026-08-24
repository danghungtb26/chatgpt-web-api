package chatgpt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const modelCatalogTTL = 2 * time.Minute

// Model is the small stable subset of ChatGPT Web's model-catalog records that
// the OpenAI-compatible surface needs. The upstream catalog contains many
// product/UI fields that we intentionally do not expose as API contract.
type Model struct {
	ID   string
	Name string
}

func (c *Client) Models(ctx context.Context) ([]Model, error) {
	token, cookie, accountID, err := c.session(ctx)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	if len(c.modelCache) != 0 && c.modelCacheAccount == accountID && time.Now().Before(c.modelCacheUntil) {
		cached := cloneModels(c.modelCache)
		c.mu.Unlock()
		return cached, nil
	}
	stale := cloneModels(c.modelCache)
	if c.modelCacheAccount != accountID {
		stale = nil
	}
	if c.modelRefresh != nil {
		waiting := c.modelRefresh
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waiting:
			return c.Models(ctx)
		}
	}
	c.modelRefresh = make(chan struct{})
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.modelRefresh != nil {
			close(c.modelRefresh)
			c.modelRefresh = nil
		}
		c.mu.Unlock()
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/backend-api/models", nil)
	if err != nil {
		return nil, err
	}
	for k, v := range c.webHeaders(c.deviceID, newUUID()) {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if accountID != "" {
		req.Header.Set("ChatGPT-Account-ID", accountID)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if len(stale) != 0 {
			return c.extendStaleModels(accountID, stale), nil
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusUnauthorized {
			c.invalidateToken()
		}
		if len(stale) != 0 && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			return c.extendStaleModels(accountID, stale), nil
		}
		return nil, classifyUpstreamResponse(resp)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	models, err := parseModelCatalog(body)
	if err != nil {
		if len(stale) != 0 {
			return c.extendStaleModels(accountID, stale), nil
		}
		return nil, err
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("chatgpt model catalog contained no selectable models")
	}

	c.mu.Lock()
	c.modelCache = cloneModels(models)
	c.modelCacheAccount = accountID
	c.modelCacheUntil = time.Now().Add(modelCatalogTTL)
	c.mu.Unlock()
	return models, nil
}

func parseModelCatalog(body []byte) ([]Model, error) {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("decode ChatGPT model catalog: %w", err)
	}
	var candidates []any
	switch value := root.(type) {
	case []any:
		candidates = value
	case map[string]any:
		candidates, _ = value["models"].([]any)
	}

	seen := make(map[string]struct{})
	models := make([]Model, 0, len(candidates))
	for _, candidate := range candidates {
		record, ok := candidate.(map[string]any)
		if !ok || modelUnavailable(record) {
			continue
		}
		webSlug := firstString(record, "slug", "id")
		if webSlug == "" {
			continue
		}
		id := publicModelID(webSlug)
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		name := firstString(record, "title", "display_name", "name", "slug", "id")
		if name == "" {
			name = id
		}
		models = append(models, Model{ID: id, Name: name})
	}
	return models, nil
}

func modelUnavailable(record map[string]any) bool {
	for _, key := range []string{"enabled", "available"} {
		if value, ok := record[key].(bool); ok && !value {
			return true
		}
	}
	for _, key := range []string{"disabled", "is_disabled", "hidden", "is_hidden", "internal", "is_internal"} {
		if value, ok := record[key].(bool); ok && value {
			return true
		}
	}
	status := strings.ToLower(firstString(record, "availability", "status"))
	switch status {
	case "disabled", "unavailable", "hidden", "internal":
		return true
	default:
		return false
	}
}

func firstString(record map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := record[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func cloneModels(in []Model) []Model {
	out := make([]Model, len(in))
	copy(out, in)
	return out
}

func (c *Client) extendStaleModels(accountID string, models []Model) []Model {
	c.mu.Lock()
	if c.modelCacheAccount == accountID && len(c.modelCache) != 0 {
		c.modelCacheUntil = time.Now().Add(15 * time.Second)
	}
	c.mu.Unlock()
	return cloneModels(models)
}
