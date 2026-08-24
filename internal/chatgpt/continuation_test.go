package chatgpt

import "testing"

func TestBuildConversationPayloadContinuationUsesConversationAndParent(t *testing.T) {
	p := buildConversationPayload(Request{
		Model:           "gpt-5-6-thinking",
		ConversationID:  "conv-1",
		ParentMessageID: "msg-parent",
		Turns: []Turn{
			{Role: "system", Text: "old system"},
			{Role: "user", Text: "old question"},
			{Role: "assistant", Text: "old answer"},
			{Role: "user", Text: "new question"},
		},
	}, "UTC", 0)
	if got := p["conversation_id"]; got != "conv-1" {
		t.Fatalf("conversation_id=%v", got)
	}
	if got := p["parent_message_id"]; got != "msg-parent" {
		t.Fatalf("parent_message_id=%v", got)
	}
	if got := p["history_and_training_disabled"]; got != false {
		t.Fatalf("history_and_training_disabled=%v", got)
	}
	messages := p["messages"].([]map[string]any)
	if len(messages) != 1 {
		t.Fatalf("messages=%#v", messages)
	}
	if role := messages[0]["author"].(map[string]any)["role"]; role != "user" {
		t.Fatalf("role=%v", role)
	}
	parts := messages[0]["content"].(map[string]any)["parts"].([]string)
	if len(parts) != 1 || parts[0] != "new question" {
		t.Fatalf("parts=%#v", parts)
	}
}

func TestBuildConversationPayloadFreshDoesNotAddConversationID(t *testing.T) {
	p := buildConversationPayload(Request{Model: "auto", Turns: []Turn{{Role: "user", Text: "hello"}}}, "UTC", 0)
	if _, ok := p["conversation_id"]; ok {
		t.Fatalf("fresh payload unexpectedly has conversation_id: %#v", p)
	}
	if got := p["parent_message_id"]; got != "client-created-root" {
		t.Fatalf("parent_message_id=%v", got)
	}
	if got := p["history_and_training_disabled"]; got != true {
		t.Fatalf("history_and_training_disabled=%v", got)
	}
}
