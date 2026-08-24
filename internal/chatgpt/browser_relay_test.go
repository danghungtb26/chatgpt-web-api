package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type relayCatalog struct{}

func (relayCatalog) Models(context.Context) ([]Model, error) { return []Model{{ID: "model-1"}}, nil }

type relayCountingCatalog struct{ calls int }

func (c *relayCountingCatalog) Models(context.Context) ([]Model, error) {
	c.calls++
	return []Model{{ID: "model-1"}}, nil
}

type relayCredentialSource struct{ calls int }

func (s *relayCredentialSource) Current(context.Context) (CredentialSnapshot, error) {
	s.calls++
	return CredentialSnapshot{AccessToken: "test-token"}, nil
}

func TestBrowserRelayBackendStreamAndCatalog(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer relay-key" {
			t.Fatalf("unexpected relay request path=%s auth-present=%v", r.URL.Path, r.Header.Get("Authorization") != "")
		}
		if r.URL.Path == "/models" {
			_, _ = io.WriteString(w, `{"models":[{"slug":"model-1","title":"Model One"}]}`)
			return
		}
		if r.URL.Path != "/chat" {
			t.Fatalf("unexpected relay request path=%s", r.URL.Path)
		}
		if got := r.Header.Get("X-Request-ID"); got != "req_browser_relay_test" {
			t.Fatalf("request id=%q", got)
		}
		if got := r.Header.Get("Accept"); !strings.Contains(got, "application/x-ndjson") {
			t.Fatalf("accept=%q", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var input struct {
			Model       string              `json:"model"`
			Messages    []map[string]string `json:"messages"`
			Attachments []Attachment        `json:"attachments"`
		}
		if err := json.Unmarshal(body, &input); err != nil {
			t.Fatal(err)
		}
		if input.Model != "auto" || len(input.Messages) != 1 || input.Messages[0]["content"] != "hello" || len(input.Attachments) != 1 || input.Attachments[0].MIMEType != "image/png" {
			t.Fatalf("input=%+v", input)
		}
		_, _ = io.WriteString(w, `{"text":"relay answer","conversation_id":"conv-browser"}`)
	}))
	defer server.Close()

	backend := BrowserRelayBackend{URL: server.URL, APIKey: "relay-key", Client: server.Client(), Catalog: relayCatalog{}}
	models, err := backend.Models(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "model-1" {
		t.Fatalf("models=%+v err=%v", models, err)
	}
	var events []Event
	ctx := WithRequestID(context.Background(), "req_browser_relay_test")
	err = backend.Stream(ctx, Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hello"}}, Attachments: []Attachment{{Name: "image.png", MIMEType: "image/png", DataBase64: "AA=="}}}, func(event Event) error { events = append(events, event); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Text != "relay answer" || events[0].ConversationID != "conv-browser" || events[0].AssistantMessageID == "" || !events[1].Done {
		t.Fatalf("events=%+v", events)
	}
}

func TestBrowserRelayBackendResolvesPublicModelAlias(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		if input.Model != "gpt-5.6-sol-wm" {
			t.Fatalf("relay model=%q", input.Model)
		}
		_, _ = io.WriteString(w, `{"text":"ok","conversation_id":"conv-model-alias"}`)
	}))
	defer server.Close()

	err := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Stream(
		context.Background(),
		Request{Model: "gpt-5.6", Turns: []Turn{{Role: "user", Text: "hello"}}},
		func(Event) error { return nil },
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestBrowserRelayBackendEmitsCanonicalToolsFromJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"text":"relay answer","conversation_id":"conv-tools","tools_used":["python","python","../../private/path","web_search"]}`)
	}))
	defer server.Close()

	var events []Event
	err := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Stream(
		context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hello"}}},
		func(event Event) error { events = append(events, event); return nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].ToolUsed != "python" || events[1].ToolUsed != "web_search" || events[2].Text != "relay answer" || !events[3].Done {
		t.Fatalf("events=%+v", events)
	}
}

func TestBrowserRelayBackendConsumesIncrementalNDJSON(t *testing.T) {
	firstWritten := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		_, _ = io.WriteString(w, `{"type":"text_delta","text":"hello "}`+"\n")
		w.(http.Flusher).Flush()
		close(firstWritten)
		<-release
		_, _ = io.WriteString(w, `{"type":"text_delta","text":"world"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"done","conversation_id":"conv_12345678","tools_used":["python","python","unsafe/path"]}`+"\n")
	}))
	defer server.Close()

	events := make(chan Event, 4)
	errorsCh := make(chan error, 1)
	go func() {
		errorsCh <- (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Stream(
			context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hi"}}},
			func(event Event) error { events <- event; return nil },
		)
	}()
	<-firstWritten
	select {
	case event := <-events:
		if event.Text != "hello " || event.AssistantMessageID == "" {
			t.Fatalf("first event=%+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("first relay delta was buffered until completion")
	}
	close(release)
	if err := <-errorsCh; err != nil {
		t.Fatal(err)
	}
	var remaining []Event
	for len(events) > 0 {
		remaining = append(remaining, <-events)
	}
	if len(remaining) != 4 || remaining[0].Text != "world" || remaining[1].ToolUsed != "python" || remaining[2].ConversationID != "conv_12345678" || !remaining[3].Done {
		t.Fatalf("remaining events=%+v", remaining)
	}
}

func TestBrowserRelayBackendSurfacesNDJSONErrorAfterDelta(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"text_delta","text":"partial"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"error","status":503,"code":"upstream_frontend_unavailable","message":"temporary upstream failure","retry_after":2}`+"\n")
	}))
	defer server.Close()
	var events []Event
	err := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Stream(context.Background(), Request{Model: "auto"}, func(event Event) error {
		events = append(events, event)
		return nil
	})
	var relayErr *BrowserRelayError
	if len(events) != 1 || events[0].Text != "partial" || !errors.As(err, &relayErr) {
		t.Fatalf("events=%+v err=%v", events, err)
	}
	if relayErr.StatusCode != 503 || relayErr.Code != "upstream_frontend_unavailable" || relayErr.RetryAfter != "2" {
		t.Fatalf("relay error=%+v", relayErr)
	}
}

func TestBrowserRelayBackendRefreshesCredentialsWithoutModelPreflight(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat":
			_, _ = io.WriteString(w, `{"text":"relay answer"}`)
		case "/models":
			_, _ = io.WriteString(w, `{"models":[{"slug":"relay-model"}]}`)
		default:
			t.Fatalf("path=%s", r.URL.Path)
		}
	}))
	defer server.Close()

	credentials := &relayCredentialSource{}
	catalog := &relayCountingCatalog{}
	backend := BrowserRelayBackend{
		URL:         server.URL,
		Client:      server.Client(),
		Credentials: credentials,
		Catalog:     catalog,
	}
	if err := backend.Stream(context.Background(), Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hello"}}}, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if credentials.calls != 1 {
		t.Fatalf("credential refresh calls=%d want=1", credentials.calls)
	}
	if catalog.calls != 0 {
		t.Fatalf("generation made %d model-catalog preflights; want 0", catalog.calls)
	}
	if _, err := backend.Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	if catalog.calls != 0 {
		t.Fatalf("relay model catalog unexpectedly used OAuth fallback %d times", catalog.calls)
	}
}

func TestBrowserRelayBackendFallsBackToDirectCatalogForLegacyRelay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}))
	defer server.Close()
	catalog := &relayCountingCatalog{}
	models, err := (BrowserRelayBackend{URL: server.URL, Client: server.Client(), Catalog: catalog}).Models(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "model-1" || catalog.calls != 1 {
		t.Fatalf("models=%+v calls=%d err=%v", models, catalog.calls, err)
	}
}

func TestBrowserRelayBackendGeneratesImage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/image" || r.Header.Get("Authorization") != "Bearer relay-key" {
			t.Fatalf("unexpected relay request path=%s auth-present=%v", r.URL.Path, r.Header.Get("Authorization") != "")
		}
		var input ImageGenerationRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Fatal(err)
		}
		if input.Model != "auto" || input.Prompt != "draw a circle" || input.N != 1 || len(input.Attachments) != 1 {
			t.Fatalf("input=%+v", input)
		}
		_, _ = io.WriteString(w, `{"created":123,"images":[{"mime_type":"image/png","data_base64":"iVBORw0KGgo="}]}`)
	}))
	defer server.Close()

	result, err := (BrowserRelayBackend{URL: server.URL, APIKey: "relay-key", Client: server.Client(), Catalog: relayCatalog{}}).GenerateImage(
		context.Background(), ImageGenerationRequest{Model: "auto", Prompt: "draw a circle", N: 1, Attachments: []Attachment{{Name: "image.png", MIMEType: "image/png", DataBase64: "iVBORw0KGgo="}}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Created != 123 || len(result.Images) != 1 || result.Images[0].MIMEType != "image/png" {
		t.Fatalf("result=%+v", result)
	}
}

func TestBrowserRelayBackendSurfacesRedactedJSONFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":"route fetch failed authorization: Bearer abc.def.ghi\nrequest details must not be returned","code":"browser_relay_operation_failed"}`)
	}))
	defer server.Close()
	err := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Stream(context.Background(), Request{}, func(Event) error { return nil })
	if err == nil {
		t.Fatal("expected relay error")
	}
	if got, want := err.Error(), "browser relay HTTP 502 (browser_relay_operation_failed): route fetch failed authorization: [redacted]"; got != want {
		t.Fatalf("error=%q want=%q", got, want)
	}
	if strings.Contains(err.Error(), "abc.def.ghi") || strings.Contains(err.Error(), "request details") {
		t.Fatalf("relay error leaked sensitive or multiline content: %q", err)
	}
}

func TestSafeBrowserRelayErrorMessageRedactsBrowserIdentityHeaders(t *testing.T) {
	for _, input := range []string{
		"cookie: session=secret",
		"set-cookie: session=secret",
		"chatgpt-account-id: account-secret",
		"oai-device-id: device-secret",
		"oai-session-id: session-secret",
	} {
		got := safeBrowserRelayErrorMessage(input)
		if !strings.HasSuffix(got, ": [redacted]") || strings.Contains(got, "secret") {
			t.Fatalf("input=%q sanitized=%q", input, got)
		}
	}
}

func TestBrowserRelayBackendDoesNotEchoNonJSONFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `<html>secret browser state</html>`)
	}))
	defer server.Close()
	err := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Stream(context.Background(), Request{}, func(Event) error { return nil })
	if err == nil || err.Error() != "browser relay HTTP 502" {
		t.Fatalf("error=%v", err)
	}
}

func TestBrowserRelayBackendImageFailureUsesSafeRelayError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"browser context unavailable","code":"browser_session_unavailable"}`)
	}))
	defer server.Close()
	_, err := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).GenerateImage(context.Background(), ImageGenerationRequest{})
	if err == nil || err.Error() != "browser relay HTTP 503 (browser_session_unavailable): browser context unavailable" {
		t.Fatalf("error=%v", err)
	}
	var relayErr *BrowserRelayError
	if !errors.As(err, &relayErr) || relayErr.StatusCode != http.StatusServiceUnavailable || relayErr.Code != "browser_session_unavailable" || relayErr.RetryAfter != "2" {
		t.Fatalf("relay error=%#v", relayErr)
	}
}

func TestBrowserRelayBackendReadyRequiresAuthenticatedHealth(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{name: "legacy ready", body: `{"ok":true,"authenticated":true}`, want: true},
		{name: "frontend ready", body: `{"ok":true,"authenticated":true,"frontend_ready":true}`, want: true},
		{name: "frontend unavailable", body: `{"ok":true,"authenticated":true,"frontend_ready":false}`, want: false},
		{name: "not authenticated", body: `{"ok":true,"authenticated":false}`, want: false},
		{name: "not healthy", body: `{"ok":false,"authenticated":true}`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/healthz" {
					t.Fatalf("path=%s", r.URL.Path)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			if got := (BrowserRelayBackend{URL: server.URL, Client: server.Client()}).Ready(context.Background()); got != tc.want {
				t.Fatalf("ready=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestBrowserRelayBackendReadyAuthenticatesHealthProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer relay-secret" {
			t.Fatalf("authorization=%q", got)
		}
		_, _ = io.WriteString(w, `{"ok":true,"authenticated":true,"frontend_ready":true}`)
	}))
	defer server.Close()
	if !(BrowserRelayBackend{URL: server.URL, APIKey: "relay-secret", Client: server.Client()}).Ready(context.Background()) {
		t.Fatal("authenticated health probe was not ready")
	}
}
