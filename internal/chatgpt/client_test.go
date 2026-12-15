package chatgpt

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestConversationPayloadThinkingEffort(t *testing.T) {
	p := buildConversationPayload(Request{Model: "gpt-6-2-thinking", ThinkingEffort: "extended", Turns: []Turn{{Role: "user", Text: "hi"}}}, "UTC", 0)
	if p["thinking_effort"] != "extended" { t.Fatalf("unexpected effort: %v", p["thinking_effort"]) }
}

func TestParseSSECumulativeToDelta(t *testing.T) {
	input := strings.Join([]string{
		`data: {"message":{"author":{"role":"assistant"},"content":{"parts":["Hello"]},"status":"in_progress"}}`,
		``,
		`data: {"message":{"author":{"role":"assistant"},"content":{"parts":["Hello world"]},"status":"finished_successfully"}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var got strings.Builder
	done := false
	err := parseSSE(strings.NewReader(input), func(ev Event) error {
		got.WriteString(ev.Text)
		done = done || ev.Done
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "Hello world" {
		t.Fatalf("got %q", got.String())
	}
	if !done {
		t.Fatal("expected done event")
	}
}

func TestNormalizeCookie(t *testing.T) {
	if got := normalizeCookie("abc"); got != "__Secure-next-auth.session-token=abc" {
		t.Fatalf("unexpected %q", got)
	}
	if got := normalizeCookie("Cookie: a=b; c=d"); got != "a=b; c=d" {
		t.Fatalf("unexpected %q", got)
	}
}

func TestBuildConversationPayloadUsesModernFreshChatEnvelope(t *testing.T) {
	p := buildConversationPayload(Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hi"}}}, "Asia/Taipei", -480)
	if got := p["parent_message_id"]; got != "client-created-root" {
		t.Fatalf("parent_message_id=%v", got)
	}
	if got := p["client_prepare_state"]; got != "none" {
		t.Fatalf("client_prepare_state=%v", got)
	}
	if got := p["timezone"]; got != "Asia/Taipei" {
		t.Fatalf("timezone=%v", got)
	}
	if got := p["timezone_offset_min"]; got != -480 {
		t.Fatalf("timezone_offset_min=%v", got)
	}
	enc, ok := p["supported_encodings"].([]string)
	if !ok || len(enc) != 1 || enc[0] != "v1" {
		t.Fatalf("supported_encodings=%#v", p["supported_encodings"])
	}
	if got := p["supports_buffering"]; got != true {
		t.Fatalf("supports_buffering=%v", got)
	}
	contextual := p["client_contextual_info"].(map[string]any)
	if got := contextual["app_name"]; got != "chatgpt.com" {
		t.Fatalf("client_contextual_info.app_name=%v", got)
	}
	messages := p["messages"].([]map[string]any)
	metadata := messages[0]["metadata"].(map[string]any)
	if got := metadata["selected_all_github_repos"]; got != false {
		t.Fatalf("selected_all_github_repos=%v", got)
	}
}

func TestWebHeadersAddsOnlyConfiguredClientIdentity(t *testing.T) {
	c := New(Config{
		BaseURL:           "https://chatgpt.com",
		Language:          "zh-TW",
		ClientVersion:     "prod-test",
		ClientBuildNumber: "123",
		Timeout:           time.Second,
	})
	h := c.webHeaders("device-1", "session-1")
	if h["OAI-Device-Id"] != "device-1" || h["OAI-Session-Id"] != "session-1" {
		t.Fatalf("device/session headers=%v", h)
	}
	if h["OAI-Client-Version"] != "prod-test" || h["OAI-Client-Build-Number"] != "123" {
		t.Fatalf("client headers=%v", h)
	}
	if _, ok := h["originator"]; ok {
		t.Fatalf("originator must not be synthesized: %v", h)
	}
}

func TestStaticOAuthBearerSkipsSessionExchangeAndUsesModernPayload(t *testing.T) {
	var sessionCalls int
	var conversationCalls int
	var gotBody map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/auth/session":
			sessionCalls++
			http.Error(w, "should not be called", http.StatusInternalServerError)
		case "/backend-api/f/conversation":
			conversationCalls++
			if got := r.Header.Get("Authorization"); got != "Bearer oauth-access" {
				t.Fatalf("authorization=%q", got)
			}
			if got := r.Header.Get("ChatGPT-Account-ID"); got != "acct-123" {
				t.Fatalf("account id=%q", got)
			}
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Fatal(err)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"message\":{\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]},\"status\":\"finished_successfully\"}}\n\ndata: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	c := New(Config{BaseURL: ts.URL, AccessToken: "oauth-access", AccountID: "acct-123", Timeout: 5 * time.Second})
	var got strings.Builder
	if err := c.Stream(context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hi"}}}, func(ev Event) error {
		got.WriteString(ev.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if sessionCalls != 0 {
		t.Fatalf("session endpoint called %d times", sessionCalls)
	}
	if conversationCalls != 1 {
		t.Fatalf("conversation calls=%d", conversationCalls)
	}
	if got.String() != "ok" {
		t.Fatalf("response=%q", got.String())
	}
	if gotBody["parent_message_id"] != "client-created-root" {
		t.Fatalf("payload=%#v", gotBody)
	}
}

func TestStreamRetriesTransientServiceUnavailable(t *testing.T) {
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/f/conversation" {
			http.NotFound(w, r)
			return
		}
		calls++
		if calls < 3 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"temporary overload"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"message\":{\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]},\"status\":\"finished_successfully\"}}\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()

	c := New(Config{BaseURL: ts.URL, AccessToken: "oauth-access", Timeout: 5 * time.Second, UpstreamMaxRetries: 2})
	var got strings.Builder
	err := c.Stream(context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hi"}}}, func(ev Event) error {
		got.WriteString(ev.Text)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || got.String() != "ok" {
		t.Fatalf("calls=%d response=%q", calls, got.String())
	}
}

func TestStreamDoesNotRetryRateLimit(t *testing.T) {
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ts.Close()

	c := New(Config{BaseURL: ts.URL, AccessToken: "oauth-access", Timeout: 5 * time.Second, UpstreamMaxRetries: 2})
	err := c.Stream(context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hi"}}}, func(Event) error { return nil })
	if err == nil || calls != 1 {
		t.Fatalf("calls=%d error=%v", calls, err)
	}
}

type countingRequirements struct{ calls int }

func (b *countingRequirements) Headers(context.Context, RequirementsInput) (map[string]string, error) {
	b.calls++
	return map[string]string{"OpenAI-Sentinel-Chat-Requirements-Token": "fresh"}, nil
}

func TestStreamRefreshesRequirementsWhenChallengeIsRetried(t *testing.T) {
	var calls int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"message\":{\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]},\"status\":\"finished_successfully\"}}\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()

	requirements := &countingRequirements{}
	c := New(Config{BaseURL: ts.URL, AccessToken: "oauth-access", Timeout: 5 * time.Second, UpstreamMaxRetries: 1, Requirements: requirements})
	if err := c.Stream(context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hi"}}}, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || requirements.calls != 2 {
		t.Fatalf("conversation calls=%d requirements calls=%d", calls, requirements.calls)
	}
}

func TestParseSSEV1PatchStream(t *testing.T) {
	input := strings.Join([]string{
		`event: delta_encoding`,
		`data: "v1"`,
		``,
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"author":{"role":"assistant"},"content":{"content_type":"text","text":""}}}}`,
		``,
		`event: delta`,
		`data: {"p":"/message/content/text","o":"append","v":"Hel"}`,
		``,
		`event: delta`,
		`data: {"v":"lo"}`,
		``,
		`data: {"type":"message_stream_complete"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var got strings.Builder
	done := false
	if err := parseSSE(strings.NewReader(input), func(ev Event) error {
		got.WriteString(ev.Text)
		done = done || ev.Done
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.String() != "Hello" {
		t.Fatalf("got %q", got.String())
	}
	if !done {
		t.Fatal("expected done event")
	}
}

func TestParseSSEV1PatchStreamParts(t *testing.T) {
	input := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"author":{"role":"assistant"},"content":{"content_type":"text","parts":[""]}}}}`,
		``,
		`event: delta`,
		`data: {"p":"/message/content/parts/0","o":"append","v":"A"}`,
		``,
		`event: delta`,
		`data: {"v":"B"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var got strings.Builder
	if err := parseSSE(strings.NewReader(input), func(ev Event) error {
		got.WriteString(ev.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.String() != "AB" {
		t.Fatalf("got %q", got.String())
	}
}

func TestParseSSESkipsInternalAssistantToolTraffic(t *testing.T) {
	input := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"author":{"role":"assistant"},"recipient":"web.run","content":{"content_type":"code","text":""},"metadata":{}}}}`,
		``,
		`event: delta`,
		`data: {"p":"/message/content/text","o":"append","v":"{\"search_query\":[{\"q\":\"secret internal tool call\"}]}"}`,
		``,
		`event: delta`,
		`data: {"o":"add","v":{"message":{"author":{"role":"tool"},"recipient":"assistant","content":{"content_type":"text","parts":["tool result"]},"metadata":{"is_visually_hidden_from_conversation":true}}}}`,
		``,
		`event: delta`,
		`data: {"v":{"message":{"author":{"role":"assistant"},"recipient":"all","content":{"content_type":"text","parts":[""]},"metadata":{}}}}`,
		``,
		`event: delta`,
		`data: {"p":"/message/content/parts/0","o":"append","v":"Visible"}`,
		``,
		`event: delta`,
		`data: {"v":" answer"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var got strings.Builder
	if err := parseSSE(strings.NewReader(input), func(ev Event) error {
		got.WriteString(ev.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got.String() != "Visible answer" {
		t.Fatalf("got %q", got.String())
	}
}

func TestAppendPatchValueMergesMaps(t *testing.T) {
	existing := map[string]any{"request_id": "r1", "nested": map[string]any{"keep": true}}
	patch := map[string]any{"is_complete": true, "finish_details": map[string]any{"type": "stop"}}
	got, ok := appendPatchValue(existing, patch).(map[string]any)
	if !ok {
		t.Fatalf("got %T", got)
	}
	if got["request_id"] != "r1" || got["is_complete"] != true {
		t.Fatalf("merged=%#v", got)
	}
	if _, ok := got["nested"].(map[string]any); !ok {
		t.Fatalf("nested metadata was lost: %#v", got)
	}
}
