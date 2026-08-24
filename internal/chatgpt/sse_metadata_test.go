package chatgpt

import (
	"strings"
	"testing"
)

func TestV1StreamEmitsContinuationMetadataBeforeText(t *testing.T) {
	input := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"msg-1","author":{"role":"assistant"},"recipient":"all","content":{"content_type":"text","parts":[""]},"metadata":{"model_slug":"requested","resolved_model_slug":"resolved"}},"conversation_id":"conv-1"}}`,
		``,
		`event: delta`,
		`data: {"p":"/message/content/parts/0","o":"append","v":"hello"}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	var events []Event
	if err := parseSSE(strings.NewReader(input), func(ev Event) error {
		events = append(events, ev)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) < 3 {
		t.Fatalf("events=%#v", events)
	}
	meta := events[0]
	if meta.ConversationID != "conv-1" || meta.AssistantMessageID != "msg-1" || meta.ResolvedModel != "resolved" || meta.Text != "" {
		t.Fatalf("metadata event=%#v", meta)
	}
	if events[1].Text != "hello" {
		t.Fatalf("text event=%#v", events[1])
	}
	if !events[len(events)-1].Done {
		t.Fatalf("last event=%#v", events[len(events)-1])
	}
}

func TestV1StreamReportsPythonWithoutLeakingInternalMessages(t *testing.T) {
	input := strings.Join([]string{
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"code-1","author":{"role":"assistant"},"recipient":"python","content":{"content_type":"code","parts":["print('private')"]},"metadata":{}},"conversation_id":"conv-1"}}`,
		``,
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"tool-1","author":{"role":"tool","name":"python"},"recipient":"all","content":{"content_type":"execution_output","parts":["private output"]},"metadata":{}},"conversation_id":"conv-1"}}`,
		``,
		`event: delta`,
		`data: {"p":"","o":"add","v":{"message":{"id":"answer-1","author":{"role":"assistant"},"recipient":"all","content":{"content_type":"text","parts":["visible answer"]},"metadata":{"server_ste_metadata":{"tool_name":"PythonCaasCotTool","tool_invoked":true}}},"conversation_id":"conv-1"}}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var tools []string
	var text strings.Builder
	if err := parseSSE(strings.NewReader(input), func(ev Event) error {
		if ev.ToolUsed != "" {
			tools = append(tools, ev.ToolUsed)
		}
		text.WriteString(ev.Text)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0] != "python" {
		t.Fatalf("tools=%#v", tools)
	}
	if got := text.String(); got != "visible answer" {
		t.Fatalf("visible text=%q", got)
	}
}
