package chatgpt

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
)

// cloudflareJar mirrors the narrow cookie policy used by OpenAI's Codex HTTP
// client: it only persists Cloudflare infrastructure cookies and never stores
// ChatGPT account/session cookies. The jar is scoped to one gptweb2api client.
type cloudflareJar struct {
	inner *cookiejar.Jar
}

func newCloudflareJar() *cloudflareJar {
	jar, _ := cookiejar.New(nil)
	return &cloudflareJar{inner: jar}
}

func (j *cloudflareJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if j == nil || j.inner == nil || !isChatGPTHost(u) {
		return
	}
	filtered := make([]*http.Cookie, 0, len(cookies))
	for _, ck := range cookies {
		if ck != nil && isCloudflareCookieName(ck.Name) {
			filtered = append(filtered, ck)
		}
	}
	if len(filtered) != 0 {
		j.inner.SetCookies(u, filtered)
	}
}

func (j *cloudflareJar) Cookies(u *url.URL) []*http.Cookie {
	if j == nil || j.inner == nil || !isChatGPTHost(u) {
		return nil
	}
	return j.inner.Cookies(u)
}

func isChatGPTHost(u *url.URL) bool {
	if u == nil || u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "chatgpt.com" || host == "chat.openai.com" || host == "chatgpt-staging.com" ||
		strings.HasSuffix(host, ".chatgpt.com") || strings.HasSuffix(host, ".chatgpt-staging.com")
}

func isCloudflareCookieName(name string) bool {
	switch name {
	case "__cf_bm", "__cflb", "__cfruid", "__cfseq", "__cfwaitingroom", "_cfuvid", "cf_clearance", "cf_ob_info", "cf_use_ob":
		return true
	default:
		return strings.HasPrefix(name, "cf_chl_")
	}
}

// splitCloudflareCookies removes CF infrastructure cookies from a manually
// supplied Cookie header so they can be owned by the jar and refreshed from
// Set-Cookie without sending stale duplicates. All non-CF cookies remain in
// the caller-managed header.
func splitCloudflareCookies(header string) (string, []*http.Cookie) {
	header = normalizeCookie(header)
	if header == "" {
		return "", nil
	}
	manual := make([]string, 0)
	infra := make([]*http.Cookie, 0)
	for _, pair := range strings.Split(header, ";") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		parts := strings.SplitN(pair, "=", 2)
		if len(parts) != 2 {
			manual = append(manual, pair)
			continue
		}
		name := strings.TrimSpace(parts[0])
		value := parts[1]
		if isCloudflareCookieName(name) {
			infra = append(infra, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true})
			continue
		}
		manual = append(manual, name+"="+value)
	}
	return strings.Join(manual, "; "), infra
}
