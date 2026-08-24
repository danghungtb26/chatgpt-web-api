package chatgpt

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPRequirementsBrokerAllowsObservedShortLivedHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer broker-key" {
			t.Fatalf("unexpected broker authorization: %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"headers": map[string]string{
				"openai-sentinel-chat-requirements-prepare-token": "prepare-value",
				"openai-sentinel-chat-requirements-token":         "requirements-value",
				"openai-sentinel-proof-token":                     "proof-value",
				"openai-sentinel-turnstile-token":                 "turnstile-value",
				"x-conduit-token":                                 "conduit-value",
				"x-oai-is-client-observation":                     "observation-value",
				"x-oai-is-pending-updates":                        "pending-value",
				"x-openai-target-path":                            "target-path-value",
				"x-openai-target-route":                           "target-route-value",
			},
		})
	}))
	defer server.Close()

	broker := HTTPRequirementsBroker{URL: server.URL, APIKey: "broker-key", Client: server.Client()}
	headers, err := broker.Headers(context.Background(), RequirementsInput{
		BaseURL: "https://chatgpt.com",
		Model:   "fixture-model",
		Headers: map[string]string{"OAI-Device-Id": "device", "OAI-Session-Id": "session"},
	})
	if err != nil {
		t.Fatalf("Headers returned error: %v", err)
	}
	if len(headers) != len(allowedRequirementsHeaders) {
		t.Fatalf("unexpected headers: %#v", headers)
	}
	for name := range allowedRequirementsHeaders {
		found := false
		for gotName, value := range headers {
			if strings.EqualFold(gotName, name) {
				found = value != ""
				break
			}
		}
		if !found {
			t.Fatalf("missing allowed header %q in %#v", name, headers)
		}
	}
}

func TestHTTPRequirementsBrokerRejectsCredentialHeaders(t *testing.T) {
	const secret = "should-not-appear-in-error"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"headers": map[string]string{
				"Authorization": "Bearer " + secret,
			},
		})
	}))
	defer server.Close()

	broker := HTTPRequirementsBroker{URL: server.URL, Client: server.Client()}
	_, err := broker.Headers(context.Background(), RequirementsInput{})
	if err == nil {
		t.Fatal("expected unsupported header error")
	}
	if !strings.Contains(err.Error(), "unsupported header") || !strings.Contains(err.Error(), "Authorization") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked header value: %v", err)
	}
}

func TestHTTPRequirementsBrokerDoesNotEchoFailureBody(t *testing.T) {
	const secret = "broker-error-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, secret, http.StatusForbidden)
	}))
	defer server.Close()

	broker := HTTPRequirementsBroker{URL: server.URL, Client: server.Client()}
	_, err := broker.Headers(context.Background(), RequirementsInput{})
	if err == nil {
		t.Fatal("expected broker HTTP error")
	}
	if got := err.Error(); got != "requirements broker HTTP 403" {
		t.Fatalf("unexpected error: %q", got)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked broker response body: %v", err)
	}
}

func TestFilterRequirementsHeadersRejectsHeaderInjection(t *testing.T) {
	_, err := filterRequirementsHeaders(map[string]string{
		"x-conduit-token": "safe\r\ninjected: value",
	})
	if err == nil || !strings.Contains(err.Error(), "contains a newline") {
		t.Fatalf("expected newline rejection, got %v", err)
	}
}
