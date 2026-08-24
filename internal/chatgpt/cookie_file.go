package chatgpt

import (
	"encoding/json"
	"fmt"
	"strings"
)

type exportedCookie struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Value  string `json:"value"`
}

// ParseCookieFile accepts either an ordinary Cookie header/token or a browser
// cookie-export JSON array. JSON exports are reduced to chatgpt.com cookies and
// converted in memory; callers never need a second conversion file.
func ParseCookieFile(b []byte) (string, error) {
	raw := strings.TrimSpace(string(b))
	if raw == "" {
		return "", fmt.Errorf("cookie file is empty")
	}
	if !strings.HasPrefix(raw, "[") {
		return raw, nil
	}
	var cookies []exportedCookie
	if err := json.Unmarshal(b, &cookies); err != nil {
		return "", fmt.Errorf("decode browser cookie export: %w", err)
	}
	parts := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookie.Domain)), ".")
		name := strings.TrimSpace(cookie.Name)
		if (domain != "chatgpt.com" && !strings.HasSuffix(domain, ".chatgpt.com")) || name == "" || strings.ContainsAny(name, "=;\r\n") || strings.ContainsAny(cookie.Value, ";\r\n") {
			continue
		}
		parts = append(parts, name+"="+cookie.Value)
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("browser cookie export contains no usable chatgpt.com cookies")
	}
	return strings.Join(parts, "; "), nil
}
