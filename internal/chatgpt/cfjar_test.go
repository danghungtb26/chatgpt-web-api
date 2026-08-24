package chatgpt

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestSplitCloudflareCookies(t *testing.T) {
	manual, infra := splitCloudflareCookies("Cookie: __Secure-next-auth.session-token=secret; cf_clearance=clear; _cfuvid=v; foo=bar")
	if strings.Contains(manual, "cf_clearance") || strings.Contains(manual, "_cfuvid") {
		t.Fatalf("CF cookies leaked into manual header: %q", manual)
	}
	if manual != "__Secure-next-auth.session-token=secret; foo=bar" {
		t.Fatalf("unexpected manual header %q", manual)
	}
	if len(infra) != 2 {
		t.Fatalf("infra cookies=%d", len(infra))
	}
}

func TestCloudflareJarDoesNotPersistAccountCookies(t *testing.T) {
	j := newCloudflareJar()
	u, _ := url.Parse("https://chatgpt.com/backend-api/f/conversation")
	j.SetCookies(u, []*http.Cookie{
		{Name: "cf_clearance", Value: "ok", Path: "/", Secure: true},
		{Name: "__Secure-next-auth.session-token", Value: "secret", Path: "/", Secure: true},
	})
	cookies := j.Cookies(u)
	if len(cookies) != 1 || cookies[0].Name != "cf_clearance" {
		t.Fatalf("unexpected jar cookies: %#v", cookies)
	}
}
