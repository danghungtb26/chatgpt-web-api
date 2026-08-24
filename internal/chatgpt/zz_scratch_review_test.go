package chatgpt

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func mustSplitOK(t *testing.T, text []byte, budget int) [][]byte {
	t.Helper()
	pieces := splitUTF8SafeBytes(text, budget)
	total := 0
	for i, p := range pieces {
		if !utf8.Valid(p) {
			t.Fatalf("budget=%d piece %d not valid UTF-8: %q", budget, i, p)
		}
		if len(p) > budget && utf8.RuneCount(p) != 1 {
			// Only an unsplittable single rune may exceed the budget.
			t.Fatalf("budget=%d piece %d len=%d exceeds budget", budget, i, len(p))
		}
		if len(p) == 0 {
			t.Fatalf("budget=%d piece %d is empty", budget, i)
		}
		total += len(p)
	}
	if total != len(text) {
		t.Fatalf("budget=%d pieces cover %d bytes, want %d", budget, total, len(text))
	}
	return pieces
}

type joined struct{ bytes.Buffer }

func timeout() <-chan time.Time { return time.After(3 * time.Second) }

func TestScratchSplitRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	for iter := 0; iter < 20000; iter++ {
		n := rng.Intn(300)
		runes := make([]rune, n)
		for i := range runes {
			switch rng.Intn(4) {
			case 0:
				runes[i] = ' '
			case 1:
				runes[i] = '\n'
			case 2:
				runes[i] = rune(rng.Intn(128))
			default:
				runes[i] = rune(0x80 + rng.Intn(0xFF00))
			}
		}
		text := []byte(string(runes))
		budget := 1 + rng.Intn(60)
		pieces := mustSplitOK(t, text, budget)
		if got := strings.Join(mapStrs(pieces), ""); got != string(text) {
			t.Fatalf("round-trip mismatch")
		}
	}
}

func mapStrs(p [][]byte) []string {
	out := make([]string, len(p))
	for i, b := range p {
		out[i] = string(b)
	}
	return out
}

func TestScratchSplitExactBoundaries(t *testing.T) {
	text := []byte("ab€cd") // a,b = 1B each, € = 3B, c,d = 1B => 7 bytes
	if got := splitUTF8SafeBytes(text, 7); len(got) != 1 || string(got[0]) != string(text) {
		t.Fatalf("len==budget should be single piece, got %v", got)
	}
	got := splitUTF8SafeBytes(text, 6)
	var re joined
	for _, p := range got {
		re.Write(p)
	}
	if re.String() != string(text) || len(got) < 2 {
		t.Fatalf("len==budget+1 round trip failed: %v", got)
	}
	mustSplitOK(t, text, 6)
	mustSplitOK(t, nil, 10)
	mustSplitOK(t, []byte(""), 10)
	if p := splitUTF8SafeBytes(nil, 0); p != nil {
		t.Fatalf("nil text budget 0: %v", p)
	}
	// multibyte straddling every offset
	for b := 1; b <= 8; b++ {
		mustSplitOK(t, text, b)
	}
}

func TestLargeContextPlanEdges(t *testing.T) {
	// empty request
	if _, ok := planLargeContextFiles(Request{}, 96<<10, 1<<20); ok {
		t.Fatal("empty request must not plan")
	}
	// assistant-only turns
	if _, ok := planLargeContextFiles(Request{Turns: []Turn{{Role: "assistant", Text: strings.Repeat("x", 200<<10)}}}, 96<<10, 1<<20); ok {
		t.Fatal("no user turn must not plan")
	}
	// Exactly at the estimated wire budget stays inline. The estimator includes
	// JSON escaping and message/payload overhead, so raw text bytes alone are not
	// the boundary anymore.
	atBoundary := Request{Turns: []Turn{{Role: "user", Text: strings.Repeat("x", 64<<10)}}}
	boundary := estimatedConversationWireBytes(atBoundary.Turns)
	if _, ok := planLargeContextFiles(atBoundary, boundary, 1<<20); ok {
		t.Fatal("exactly-at-budget must not plan")
	}
	// One estimated byte over plans an attachment.
	split, ok := planLargeContextFiles(atBoundary, boundary-1, 1<<20)
	if !ok || len(split.parts) != 1 {
		t.Fatalf("one-over-budget should plan 1 part, got ok=%v parts=%d", ok, len(split.parts))
	}
	// Existing attachments no longer disable large context; they consume one of
	// the shared Web attachment slots.
	big := strings.Repeat("y", 300<<10)
	withAttachment, ok := planLargeContextFiles(Request{
		Turns:       []Turn{{Role: "user", Text: big}},
		Attachments: []Attachment{{Name: "a.txt", MIMEType: "text/plain", FileID: "upstream-file", SizeBytes: 12}},
	}, 96<<10, 1<<20)
	if !ok || len(withAttachment.parts) != 1 {
		t.Fatalf("existing attachment should leave room for context: ok=%v parts=%d", ok, len(withAttachment.parts))
	}
	// Exceeding the document ceiling is rejected instead of silently falling
	// back to a giant inline request.
	huge := strings.Repeat("z", 33<<20)
	split2, ok := planLargeContextFiles(Request{Turns: []Turn{{Role: "user", Text: huge}}}, 96<<10, 1<<20)
	if ok {
		t.Fatalf("33MiB should exceed 32 parts, got %d parts", len(split2.parts))
	}
	// multi-part ordering and content preservation (document must exceed the
	// wire budget, or no split is planned by design)
	doc := ""
	for i := 0; i < 30000; i++ {
		doc += strings.Repeat("word ", 3)
	}
	split3, ok := planLargeContextFiles(Request{Turns: []Turn{{Role: "user", Text: doc}}}, 96<<10, 64<<10)
	if !ok {
		t.Fatal("should plan")
	}
	var re joined
	for _, p := range split3.parts {
		re.Write(p)
	}
	want := renderPriorTurnsBytes(nil, []byte(doc))
	if !bytes.Equal(re.Bytes(), want) {
		t.Fatal("parts do not reassemble into document")
	}
}

func TestLargeContextPreservesSystemRoleAndContinuation(t *testing.T) {
	in := Request{
		Model:           "gpt-5.6",
		ConversationID:  "conversation-1",
		ParentMessageID: "message-1",
		Turns: []Turn{
			{Role: "system", Text: "Return JSON only."},
			{Role: "user", Text: strings.Repeat("bulk ", 30<<10) + "FINAL-QUESTION"},
		},
	}
	plan, ok, err := planLargeContextRequest(in, 32<<10, 1<<20, 4<<20, 4)
	if err != nil || !ok {
		t.Fatalf("plan failed: ok=%v err=%v", ok, err)
	}
	if len(plan.wireTurns) != 2 || plan.wireTurns[0] != in.Turns[0] || plan.wireTurns[1].Role != "user" {
		t.Fatalf("wire turns did not preserve system role: %#v", plan.wireTurns)
	}
	if !strings.Contains(plan.wireText, "FINAL-QUESTION") {
		t.Fatalf("wire query lacks the real final question: %q", plan.wireText)
	}
}

func TestLargeContextExcerptKeepsUTF8HeadAndTail(t *testing.T) {
	text := "開頭-" + strings.Repeat("資料", 200) + "-結尾"
	excerpt, complete := contextQueryExcerpt(text, 80)
	if complete {
		t.Fatal("expected an excerpt")
	}
	if !utf8.ValidString(excerpt) || !strings.HasPrefix(excerpt, "開頭-") || !strings.HasSuffix(excerpt, "-結尾") {
		t.Fatalf("bad UTF-8 excerpt: %q", excerpt)
	}
}

func TestLargeContextRejectsSemanticAndAttachmentOverflow(t *testing.T) {
	_, _, err := planLargeContextRequest(Request{Turns: []Turn{
		{Role: "user", Text: strings.Repeat("x", 40<<10)},
		{Role: "assistant", Text: "already answered"},
	}}, 16<<10, 1<<20, 2<<20, 2)
	if !errors.Is(err, ErrRequestTooLarge) {
		t.Fatalf("last assistant turn error=%v", err)
	}

	attachments := make([]Attachment, largeContextMaxAttachments)
	for index := range attachments {
		attachments[index] = Attachment{Name: fmt.Sprintf("f-%d.txt", index), MIMEType: "text/plain", FileID: fmt.Sprintf("file-%d-value", index), SizeBytes: 1}
	}
	_, _, err = planLargeContextRequest(Request{
		Turns:       []Turn{{Role: "user", Text: strings.Repeat("x", 40<<10)}},
		Attachments: attachments,
	}, 16<<10, 1<<20, 2<<20, 2)
	if !errors.Is(err, ErrRequestTooLarge) || !strings.Contains(err.Error(), "attachment limit") {
		t.Fatalf("attachment overflow error=%v", err)
	}
}

func TestScratchInvalidUTF8Hang(t *testing.T) {
	done := make(chan [][]byte, 1)
	go func() {
		done <- splitUTF8SafeBytes(bytes.Repeat([]byte{0x80}, 64), 8)
	}()
	select {
	case p := <-done:
		t.Logf("returned %d pieces", len(p))
	case <-timeout():
		t.Fatal("infinite loop confirmed: invalid UTF-8 longer than budget hangs splitUTF8SafeBytes")
	}
}
