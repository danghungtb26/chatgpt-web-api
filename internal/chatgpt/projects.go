package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var projectConversationID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (c *Client) verifyProjectConversation(ctx context.Context, id, project string) error {
	if !projectConversationID.MatchString(id) || !strings.HasPrefix(project, "g-p-") || !projectConversationID.MatchString(project) {
		return errors.New("invalid project conversation identity")
	}
	token, cookie, account, err := c.session(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/backend-api/conversation/"+id, nil)
	if err != nil {
		return err
	}
	for k, v := range c.webHeaders(c.deviceID, newUUID()) {
		req.Header.Set(k, v)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if account != "" {
		req.Header.Set("ChatGPT-Account-ID", account)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return classifyUpstreamResponse(resp)
	}
	var detail struct {
		ConversationID string `json:"conversation_id"`
		GizmoID        string `json:"gizmo_id"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&detail); err != nil || detail.GizmoID != project || (detail.ConversationID != "" && detail.ConversationID != id) {
		return errors.New("ChatGPT project conversation scope could not be verified")
	}
	return nil
}

// Project is a project visible to the configured ChatGPT account.
type Project struct {
	ID   string `json:"project_id"`
	Name string `json:"project_name"`
}

func (c *Client) Projects(ctx context.Context) ([]Project, error) {
	token, cookie, account, err := c.session(ctx)
	if err != nil {
		return nil, err
	}
	projects := []Project{}
	seen := map[string]bool{}
	cursors := map[string]bool{}
	cursor := ""
	for page := 0; page < 100; page++ {
		query := url.Values{"conversations_per_gizmo": {"0"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/backend-api/gizmos/snorlax/sidebar?"+query.Encode(), nil)
		if err != nil {
			return nil, err
		}
		for k, v := range c.webHeaders(c.deviceID, newUUID()) {
			req.Header.Set(k, v)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if account != "" {
			req.Header.Set("ChatGPT-Account-ID", account)
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			if resp.StatusCode == http.StatusUnauthorized {
				c.invalidateToken()
			}
			err = classifyUpstreamResponse(resp)
			resp.Body.Close()
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		resp.Body.Close()
		if err != nil || len(data) > 8<<20 {
			return nil, errors.New("invalid project catalog")
		}
		var result struct {
			Items *[]struct {
				Gizmo struct {
					Gizmo struct {
						ID      string `json:"id"`
						Display struct {
							Name string `json:"name"`
						} `json:"display"`
					} `json:"gizmo"`
				} `json:"gizmo"`
			} `json:"items"`
			Cursor *string `json:"cursor"`
		}
		if json.Unmarshal(data, &result) != nil || result.Items == nil {
			return nil, errors.New("invalid project catalog")
		}
		for _, item := range *result.Items {
			id, name := item.Gizmo.Gizmo.ID, strings.TrimSpace(item.Gizmo.Gizmo.Display.Name)
			if !strings.HasPrefix(id, "g-p-") || name == "" || len(id) > 128 {
				return nil, errors.New("invalid project catalog")
			}
			if !seen[id] {
				projects = append(projects, Project{ID: id, Name: name})
				seen[id] = true
			}
		}
		if result.Cursor == nil || *result.Cursor == "" {
			return projects, nil
		}
		cursor = *result.Cursor
		if cursors[cursor] {
			return nil, errors.New("invalid project cursor")
		}
		cursors[cursor] = true
	}
	return nil, errors.New("project catalog page limit exceeded")
}
