package chatgpt

import (
	"context"
	"testing"
)

func TestRequestIDContextAcceptsOnlyBoundedSafeIdentifiers(t *testing.T) {
	ctx := WithRequestID(context.Background(), "req_0123456789abcdef")
	if got := RequestIDFromContext(ctx); got != "req_0123456789abcdef" {
		t.Fatalf("request id=%q", got)
	}
	for _, unsafe := range []string{"external-id", "req_bad\nheader", "req_", "req_" + string(make([]byte, 129))} {
		if got := RequestIDFromContext(WithRequestID(context.Background(), unsafe)); got != "" {
			t.Fatalf("unsafe request id %q survived as %q", unsafe, got)
		}
	}
}
