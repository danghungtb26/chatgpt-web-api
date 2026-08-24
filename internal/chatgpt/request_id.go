package chatgpt

import (
	"context"
	"strings"
)

type localRequestIDContextKey struct{}

// validLocalRequestID matches ^req_[A-Za-z0-9_-]{1,128}$ without paying for a
// regexp engine on every request and log line.
func validLocalRequestID(s string) bool {
	const prefix = "req_"
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	n := len(s) - len(prefix)
	if n < 1 || n > 128 {
		return false
	}
	for i := len(prefix); i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// WithRequestID carries a credential-free local correlation identifier across
// the gateway/backend boundary. Invalid values are deliberately discarded so
// they can never become a log-injection or unbounded-header primitive.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	requestID = strings.TrimSpace(requestID)
	if !validLocalRequestID(requestID) {
		return ctx
	}
	return context.WithValue(ctx, localRequestIDContextKey{}, requestID)
}

// RequestIDFromContext returns only a validated local correlation identifier.
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	requestID, _ := ctx.Value(localRequestIDContextKey{}).(string)
	if !validLocalRequestID(requestID) {
		return ""
	}
	return requestID
}
