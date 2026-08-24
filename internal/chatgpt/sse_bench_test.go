package chatgpt

import (
	"fmt"
	"strings"
	"testing"
)

func buildPatchStream(tokens int, token string) string {
	var b strings.Builder
	b.Grow(64 + tokens*(48+len(token)))
	b.WriteString("event: delta\n")
	b.WriteString(`data: {"p":"","o":"add","v":{"message":{"id":"msg-1","author":{"role":"assistant"},"recipient":"all","content":{"content_type":"text","parts":[""]},"metadata":{"model_slug":"auto","resolved_model_slug":"gpt-bench"}},"conversation_id":"conv-1"}}` + "\n\n")
	for i := 0; i < tokens; i++ {
		fmt.Fprintf(&b, "event: delta\n"+`data: {"p":"/message/content/parts/0","o":"append","v":%q}`+"\n\n", token)
	}
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func benchParseWebSSE(b *testing.B, stream string) {
	var sink int
	b.ReportAllocs()
	b.SetBytes(int64(len(stream)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := parseWebSSE(strings.NewReader(stream), func(ev Event) error {
			sink += len(ev.Text)
			return nil
		}); err != nil {
			b.Fatal(err)
		}
	}
	if sink == 0 {
		b.Fatal("no text decoded")
	}
}

// BenchmarkSSEDecodeShort models a typical short reply (~500 tokens).
func BenchmarkSSEDecodeShort(b *testing.B) {
	benchParseWebSSE(b, buildPatchStream(500, "word "))
}

// BenchmarkSSEDecodeLong models a long reply (~20k tokens, ~120 KB of text).
// Per-token cost must stay flat as the message grows; quadratic behavior
// shows up here.
func BenchmarkSSEDecodeLong(b *testing.B) {
	benchParseWebSSE(b, buildPatchStream(20000, "word "))
}

func BenchmarkSSEDecodeSnapshotRoot(b *testing.B) {
	stream := "event: delta\n" +
		`data: {"p":"","o":"add","v":{"message":{"id":"msg-1","author":{"role":"assistant"},"recipient":"all","content":{"content_type":"text","parts":["hello world"]},"metadata":{"model_slug":"auto","resolved_model_slug":"gpt-bench","is_visually_hidden_from_conversation":false}},"conversation_id":"conv-1"}}` + "\n\n" +
		"data: [DONE]\n\n"
	benchParseWebSSE(b, stream)
}
