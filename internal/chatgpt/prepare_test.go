package chatgpt

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildPrepareContextFreshIsCredentialAndPromptFree(t *testing.T) {
	ctx := buildPrepareContext(Request{
		Model: "gpt-5.5-wm",
		Turns: []Turn{{Role: "user", Text: "super-secret-prompt"}},
	}, "Asia/Taipei", -480)

	if ctx.ParentMessageID != "client-created-root" || ctx.ConversationID != "" {
		t.Fatalf("unexpected fresh context: %#v", ctx)
	}
	if ctx.Model != "gpt-5.5-wm" || ctx.ClientPrepareState != "none" {
		t.Fatalf("unexpected model/state: %#v", ctx)
	}
	if ctx.Timezone != "Asia/Taipei" || ctx.TimezoneOffsetMin != -480 {
		t.Fatalf("unexpected timezone: %#v", ctx)
	}

	encoded, err := json.Marshal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for _, forbidden := range []string{"super-secret-prompt", "messages", "cookie", "authorization", "access_token", "account_id", "sentinel", "turnstile", "conduit_token"} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Fatalf("prepare context contains forbidden material %q: %s", forbidden, text)
		}
	}
}

func TestBuildPrepareContextContinuationCarriesOnlyIdentifiers(t *testing.T) {
	ctx := buildPrepareContext(Request{
		Model:           "gpt-5.6-thinking",
		ConversationID:  "conversation-123",
		ParentMessageID: "message-456",
		Turns:           []Turn{{Role: "user", Text: "next secret prompt"}},
	}, "", 0)

	if ctx.ConversationID != "conversation-123" || ctx.ParentMessageID != "message-456" {
		t.Fatalf("unexpected continuation context: %#v", ctx)
	}
	if ctx.Timezone != "UTC" {
		t.Fatalf("timezone=%q", ctx.Timezone)
	}
}
