package chatgpt

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestClassifyCloudflareChallenge(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header: http.Header{
			"Cf-Mitigated": []string{"challenge"},
			"Cf-Ray":       []string{"abc123-TPE"},
			"Content-Type": []string{"text/html"},
		},
		Body: io.NopCloser(strings.NewReader("<html>challenge</html>")),
	}
	err := classifyUpstreamResponse(resp)
	if !errors.Is(err, ErrCloudflareChallenge) {
		t.Fatalf("error=%v", err)
	}
	var upstream *UpstreamError
	if !errors.As(err, &upstream) || upstream.CFRay != "abc123-TPE" {
		t.Fatalf("upstream=%#v", upstream)
	}
	if strings.Contains(err.Error(), "<html>") {
		t.Fatalf("HTML body leaked into error: %v", err)
	}
}

func TestClassifyForbiddenWithoutCFHeader(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"detail":"sensitive upstream detail"}`)),
	}
	err := classifyUpstreamResponse(resp)
	if !errors.Is(err, ErrUpstreamForbidden) {
		t.Fatalf("error=%v", err)
	}
	if errors.Is(err, ErrCloudflareChallenge) {
		t.Fatalf("generic 403 misclassified as Cloudflare: %v", err)
	}
}

func TestClassifyRateLimitPreservesRetryMetadata(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"Retry-After":  []string{"12"},
			"X-Request-Id": []string{"req-test"},
		},
		Body: io.NopCloser(strings.NewReader("")),
	}
	err := classifyUpstreamResponse(resp)
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("error=%v", err)
	}
	var upstream *UpstreamError
	if !errors.As(err, &upstream) || upstream.RetryAfter != "12" || upstream.RequestID != "req-test" {
		t.Fatalf("upstream=%#v", upstream)
	}
}

func TestGenericJSONErrorExtractsShortMessageOnly(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusBadGateway,
		Header: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"temporary backend failure"},"token":"do-not-echo"}`)),
	}
	err := classifyUpstreamResponse(resp)
	if !strings.Contains(err.Error(), "temporary backend failure") {
		t.Fatalf("error=%v", err)
	}
	if strings.Contains(err.Error(), "do-not-echo") {
		t.Fatalf("arbitrary JSON leaked: %v", err)
	}
}
