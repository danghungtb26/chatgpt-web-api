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

func TestClientSendsCredentialFreePrepareContextToBroker(t *testing.T) {
	const (
		secretPrompt = "prompt-must-not-reach-broker"
		secretOAuth  = "oauth-must-not-reach-broker"
		secretCookie = "cookie-must-not-reach-broker"
		secretAcct   = "account-must-not-reach-broker"
	)

	brokerBody := make(chan []byte, 1)
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		brokerBody <- body
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"headers": map[string]string{"x-conduit-token": "fixture-conduit"},
		})
	}))
	defer broker.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/f/conversation" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("X-Conduit-Token"); got != "fixture-conduit" {
			t.Errorf("conversation conduit header=%q", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"message\":{\"author\":{\"role\":\"assistant\"},\"content\":{\"parts\":[\"ok\"]},\"status\":\"finished_successfully\"}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	client := New(Config{
		BaseURL:           upstream.URL,
		Cookie:            "session_cookie=" + secretCookie,
		AccessToken:       secretOAuth,
		AccountID:         secretAcct,
		DeviceID:          "device-123",
		UserAgent:         "secret-user-agent",
		Language:          "zh-TW",
		ClientVersion:     "client-version",
		ClientBuildNumber: "client-build",
		Timezone:          "Asia/Taipei",
		TimezoneOffsetMin: -480,
		Timeout:           5 * time.Second,
		Requirements: HTTPRequirementsBroker{
			URL:    broker.URL,
			Client: broker.Client(),
		},
	})

	if err := client.Stream(context.Background(), Request{
		Model: "gpt-5.5-wm",
		Turns: []Turn{{Role: "user", Text: secretPrompt}},
	}, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}

	raw := <-brokerBody
	lower := strings.ToLower(string(raw))
	for _, forbidden := range []string{
		strings.ToLower(secretPrompt),
		strings.ToLower(secretOAuth),
		strings.ToLower(secretCookie),
		strings.ToLower(secretAcct),
		"authorization",
		"cookie",
		"account_id",
		"user-agent",
		"origin",
		"referer",
	} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("broker request leaked %q: %s", forbidden, raw)
		}
	}

	var got RequirementsInput
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.ContractVersion != requirementsContractVersion {
		t.Fatalf("contract_version=%q", got.ContractVersion)
	}
	if got.PrepareContext.Model != "gpt-5.5-wm" || got.PrepareContext.ParentMessageID != "client-created-root" {
		t.Fatalf("prepare_context=%#v", got.PrepareContext)
	}
	if got.PrepareContext.Timezone != "Asia/Taipei" || got.PrepareContext.TimezoneOffsetMin != -480 {
		t.Fatalf("prepare timezone=%#v", got.PrepareContext)
	}
	for name := range got.Headers {
		if _, ok := allowedRequirementsInputHeaders[strings.ToLower(name)]; !ok {
			t.Fatalf("unexpected broker input header %q in %#v", name, got.Headers)
		}
	}
}
