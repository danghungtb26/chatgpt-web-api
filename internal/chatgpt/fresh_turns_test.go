package chatgpt

import (
	"strings"
	"testing"
)

func TestFreshConversationTurnsFoldsReplayHistoryIntoSystemContext(t *testing.T) {
	got := freshConversationTurns([]Turn{
		{Role: "system", Text: "Be concise."},
		{Role: "user", Text: "first question"},
		{Role: "assistant", Text: "first answer"},
		{Role: "user", Text: "follow up"},
	})
	if len(got) != 2 {
		t.Fatalf("turns=%#v", got)
	}
	if got[0].Role != "system" || !strings.Contains(got[0].Text, "Be concise.") || !strings.Contains(got[0].Text, "User: first question") || !strings.Contains(got[0].Text, "Assistant: first answer") {
		t.Fatalf("system context=%#v", got[0])
	}
	if got[1] != (Turn{Role: "user", Text: "follow up"}) {
		t.Fatalf("current user=%#v", got[1])
	}
}

func TestFreshConversationTurnsKeepsSingleUserSimple(t *testing.T) {
	got := freshConversationTurns([]Turn{{Role: "user", Text: "hello"}})
	if len(got) != 1 || got[0].Role != "user" || got[0].Text != "hello" {
		t.Fatalf("turns=%#v", got)
	}
}

func TestFreshConversationTurnsFallsBackWhenLastMeaningfulTurnIsAssistant(t *testing.T) {
	in := []Turn{{Role: "user", Text: "hello"}, {Role: "assistant", Text: "continue me"}}
	got := freshConversationTurns(in)
	if len(got) != len(in) || got[1].Role != "assistant" || got[1].Text != "continue me" {
		t.Fatalf("turns=%#v", got)
	}
}
