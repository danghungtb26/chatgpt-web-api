package openai

import "testing"

func TestResponseContinuationStoreSynthesizesTextOnlyBrowserConversation(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	response := ResponsesResponse{
		ID: "resp_browser",
		Output: []ResponsesOutputItem{{
			Type: "message",
			Content: []ResponsesOutputContent{{Type: "output_text", Text: "READY"}},
		}},
	}
	input := []ResponsesInputItem{{
		Type: "message",
		Role: "user",
		Content: []ResponsesInputContent{{
			Type: "input_text",
			Text: "remember the token",
		}},
	}}
	if err := store.PutResponse("resp_browser", "", "browser-assistant", response, input); err != nil {
		t.Fatal(err)
	}
	item, ok := store.Get("resp_browser")
	if !ok {
		t.Fatal("text-only browser response was not stored")
	}
	if item.ConversationID != "browser_replay_resp_browser" {
		t.Fatalf("conversation_id=%q", item.ConversationID)
	}
	if item.ParentMessageID != "browser-assistant" {
		t.Fatalf("parent_message_id=%q", item.ParentMessageID)
	}
}

func TestResponseContinuationStoreDoesNotSynthesizeAttachmentBrowserConversation(t *testing.T) {
	store, err := NewResponseContinuationStore("")
	if err != nil {
		t.Fatal(err)
	}
	response := ResponsesResponse{
		ID: "resp_attachment",
		Output: []ResponsesOutputItem{{
			Type: "message",
			Content: []ResponsesOutputContent{{Type: "output_text", Text: "done"}},
		}},
	}
	input := []ResponsesInputItem{{
		Type: "message",
		Role: "user",
		Content: []ResponsesInputContent{{
			Type: "input_image",
			ImageURL: "data:image/png;base64,AA==",
		}},
	}}
	if err := store.PutResponse("resp_attachment", "", "browser-assistant", response, input); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get("resp_attachment"); ok {
		t.Fatal("attachment-bearing browser response must retain the existing Web continuation contract")
	}
}
