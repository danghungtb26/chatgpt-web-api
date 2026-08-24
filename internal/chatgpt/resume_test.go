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

func TestParseWebSSESegmentPreservesPatchStateAcrossHandoff(t *testing.T) {
	initial := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"assistant-1","author":{"role":"assistant"},"content":{"content_type":"text","parts":[""]},"metadata":{"resolved_model_slug":"gpt-5-6-thinking"},"recipient":"all"},"conversation_id":"conv-1"}}`,
		``,
		`data: {"type":"resume_conversation_token","token":"resume-token","conversation_id":"conv-1"}`,
		``,
		`data: {"type":"stream_handoff","conversation_id":"conv-1"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	resumed := strings.Join([]string{
		`data: {"o":"patch","v":[{"p":"/message/content/parts/0","o":"append","v":"O"},{"p":"/message/content/parts/0","o":"append","v":"K"}]}`,
		``,
		`data: {"type":"message_stream_complete"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var text strings.Builder
	decoder := &webSSEDecoder{emit: func(ev Event) error {
		text.WriteString(ev.Text)
		return nil
	}}
	first, err := parseWebSSESegment(strings.NewReader(initial), decoder)
	if err != nil {
		t.Fatal(err)
	}
	if first.Handoff == nil || first.Handoff.Token != "resume-token" || first.Handoff.ConversationID != "conv-1" {
		t.Fatalf("handoff=%#v", first.Handoff)
	}
	if text.Len() != 0 {
		t.Fatalf("initial text=%q", text.String())
	}
	second, err := parseWebSSESegment(strings.NewReader(resumed), decoder)
	if err != nil {
		t.Fatal(err)
	}
	if second.Handoff != nil {
		t.Fatalf("unexpected second handoff=%#v", second.Handoff)
	}
	if got := text.String(); got != "OK" {
		t.Fatalf("text=%q", got)
	}
}

func TestTypedSSEMetadataWithVIsNotTreatedAsPatch(t *testing.T) {
	input := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"assistant-1","author":{"role":"assistant"},"content":{"content_type":"text","parts":[""]},"metadata":{},"recipient":"all"},"conversation_id":"conv-1"}}`,
		``,
		`data: {"type":"server_metadata","v":"must-not-append"}`,
		``,
		`event: delta`,
		`data: {"p":"/message/content/parts/0","o":"append","v":"OK"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var text strings.Builder
	decoder := &webSSEDecoder{emit: func(ev Event) error {
		text.WriteString(ev.Text)
		return nil
	}}
	if _, err := parseWebSSESegment(strings.NewReader(input), decoder); err != nil {
		t.Fatal(err)
	}
	if got := text.String(); got != "OK" {
		t.Fatalf("text=%q", got)
	}
}

func TestConsumeConversationStreamResumesOffsetsAndEmitsDoneOnce(t *testing.T) {
	var offsets []int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/backend-api/f/conversation/resume" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer oauth-token" {
			t.Fatalf("authorization=%q", got)
		}
		if got := r.Header.Get("ChatGPT-Account-ID"); got != "acct-1" {
			t.Fatalf("account=%q", got)
		}
		if got := r.Header.Get("X-Conduit-Token"); got != "resume-token" {
			t.Fatalf("conduit=%q", got)
		}
		if got := r.Header.Get("X-OAI-Turn-Trace-Id"); got != "trace-1" {
			t.Fatalf("trace=%q", got)
		}
		var body struct {
			ConversationID string `json:"conversation_id"`
			Offset         int    `json:"offset"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		offsets = append(offsets, body.Offset)
		if body.Offset == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"o\":\"patch\",\"v\":[{\"p\":\"/message/content/parts/0\",\"o\":\"append\",\"v\":\"OK\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer ts.Close()

	client := New(Config{BaseURL: ts.URL, Timeout: 5 * time.Second})
	initial := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"assistant-1","author":{"role":"assistant"},"content":{"content_type":"text","parts":[""]},"metadata":{},"recipient":"all"},"conversation_id":"conv-1"}}`,
		``,
		`data: {"type":"resume_conversation_token","token":"resume-token","conversation_id":"conv-1"}`,
		``,
		`data: {"type":"stream_handoff","conversation_id":"conv-1"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var text strings.Builder
	doneCount := 0
	err := client.consumeConversationStream(
		context.Background(),
		strings.NewReader(initial),
		"oauth-token",
		"session=value",
		"acct-1",
		map[string]string{"OAI-Session-Id": "session-1"},
		"trace-1",
		func(ev Event) error {
			text.WriteString(ev.Text)
			if ev.Done {
				doneCount++
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := text.String(); got != "OK" {
		t.Fatalf("text=%q", got)
	}
	if doneCount != 1 {
		t.Fatalf("done count=%d", doneCount)
	}
	if len(offsets) != 2 || offsets[0] != 0 || offsets[1] != 1 {
		t.Fatalf("offsets=%v", offsets)
	}
}
