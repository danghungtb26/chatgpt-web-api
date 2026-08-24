package chatgpt

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestTraceSSEDump(t *testing.T) {
	raw, err := os.ReadFile(envOr("GPTWEB_DEBUG_SSE_FILE", "sse-dump.txt"))
	if err != nil {
		t.Skip("no dump")
	}
	var out strings.Builder
	err = parseWebSSE(strings.NewReader(string(raw)), func(ev Event) error {
		if ev.Text != "" {
			out.WriteString("[T]" + ev.Text)
			fmt.Printf("TEXT %q\n", ev.Text)
		}
		if ev.ConversationID != "" {
			fmt.Println("CONV", ev.ConversationID)
		}
		if ev.Done {
			fmt.Println("DONE")
		}
		return nil
	})
	fmt.Println("err:", err, "total:", out.String())
}


func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
