package chatgpt

import (
	"context"
	"crypto/sha3"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSolveSentinelProofProducesValidDigestBound(t *testing.T) {
	seed := "0.4179321043357096"
	difficulty := "061a80"
	proof, ok := solveSentinelProof(seed, difficulty, "Mozilla/5.0 TestAgent", "device-1")
	if !ok {
		t.Fatal("expected proof-of-work to solve")
	}
	if !strings.HasPrefix(proof, "gAAAAAB") {
		t.Fatalf("proof %q lacks the gAAAAAB prefix", proof[:min(len(proof), 16)])
	}
	answer := strings.TrimPrefix(proof, "gAAAAAB")
	decoded, err := base64.StdEncoding.DecodeString(answer)
	if err != nil {
		t.Fatalf("answer is not valid base64: %v", err)
	}
	sum := sha3.Sum512([]byte(seed + answer))
	digest := hex.EncodeToString(sum[:])
	if digest[:len(difficulty)] > difficulty {
		t.Fatalf("digest prefix %s does not satisfy difficulty %s (decoded %d bytes)", digest[:len(difficulty)], difficulty, len(decoded))
	}
}

func TestSolveSentinelProofRejectsEmptyChallenge(t *testing.T) {
	if _, ok := solveSentinelProof("", "061a80", "ua", "device"); ok {
		t.Fatal("empty seed must not solve")
	}
	if _, ok := solveSentinelProof("seed", "  ", "ua", "device"); ok {
		t.Fatal("blank difficulty must not solve")
	}
}

func TestBootstrapProofIsCached(t *testing.T) {
	sentinel := NewLocalSentinel(SentinelConfig{})
	first := sentinel.bootstrapProof("ua", "device")
	second := sentinel.bootstrapProof("ua", "device")
	if first == "" || !strings.HasPrefix(first, "gAAAAAC") {
		t.Fatalf("bootstrap proof %q has the wrong shape", first)
	}
	if first != second {
		t.Fatal("bootstrap proof should be cached between calls")
	}
}

func TestShouldFallBackToBrowserClassification(t *testing.T) {
	challenge := &UpstreamError{StatusCode: 403, Cause: ErrCloudflareChallenge}
	forbidden := &UpstreamError{StatusCode: 403, Cause: ErrUpstreamForbidden}
	rateLimited := &UpstreamError{StatusCode: 429}
	notFound := &UpstreamError{StatusCode: 404}
	serverError := &UpstreamError{StatusCode: 502}

	cases := []struct {
		err  error
		want bool
	}{
		{challenge, true},
		{forbidden, true},
		{ErrCloudflareChallenge, true},
		{rateLimited, false},
		{notFound, false},
		{serverError, false},
		{errors.New("requirements: broker unreachable"), true},
		{errors.New("sentinel: no credential source configured"), true},
		{fmtWrap(errors.New("sentinel credentials: file missing")), true},
		{errors.New("context canceled"), false},
		{nil, false},
	}
	for _, tc := range cases {
		if got := shouldFallBackToBrowser(tc.err); got != tc.want {
			t.Errorf("shouldFallBackToBrowser(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func fmtWrap(err error) error { return &wrappedTestError{err} }

type wrappedTestError struct{ inner error }

func (w *wrappedTestError) Error() string { return "outer: " + w.inner.Error() }
func (w *wrappedTestError) Unwrap() error { return w.inner }

type staticStreamBackend struct {
	err      error
	requests int
}

func (b *staticStreamBackend) Stream(context.Context, Request, func(Event) error) error {
	b.requests++
	return b.err
}

func TestFallbackBackendPrimarySuccess(t *testing.T) {
	primary := &staticStreamBackend{}
	secondary := &staticStreamBackend{}
	fallback := &FallbackBackend{Primary: primary, Secondary: secondary}
	if err := fallback.Stream(context.Background(), Request{}, func(Event) error { return nil }); err != nil {
		t.Fatalf("primary success returned %v", err)
	}
	if secondary.requests != 0 {
		t.Fatal("secondary must not run when the primary succeeds")
	}
}

func TestFallbackBackendSwitchesOnChallenge(t *testing.T) {
	primary := &staticStreamBackend{err: &UpstreamError{StatusCode: 403, Cause: ErrCloudflareChallenge}}
	secondary := &staticStreamBackend{}
	fallback := &FallbackBackend{Primary: primary, Secondary: secondary}
	emit := func(Event) error { return nil }
	if err := fallback.Stream(context.Background(), Request{}, emit); err != nil {
		t.Fatalf("fallback turn failed: %v", err)
	}
	if secondary.requests != 1 {
		t.Fatalf("secondary ran %d times, want 1", secondary.requests)
	}
	// The second consecutive block engages the breaker; that turn still tried
	// the primary once more, and the next call skips it entirely.
	if err := fallback.Stream(context.Background(), Request{}, emit); err != nil {
		t.Fatalf("second turn failed: %v", err)
	}
	if primary.requests != 2 || secondary.requests != 2 {
		t.Fatalf("after two blocked turns: primary=%d secondary=%d, want 2/2", primary.requests, secondary.requests)
	}
	if err := fallback.Stream(context.Background(), Request{}, emit); err != nil {
		t.Fatalf("breaker-held turn failed: %v", err)
	}
	if primary.requests != 2 {
		t.Fatalf("primary ran %d times after the breaker engaged, want 2", primary.requests)
	}
}

func TestFallbackBackendBreakerExpires(t *testing.T) {
	now := time.Unix(1700000000, 0)
	primary := &staticStreamBackend{err: &UpstreamError{StatusCode: 403}}
	secondary := &staticStreamBackend{}
	fallback := &FallbackBackend{
		Primary:   primary,
		Secondary: secondary,
		Cooldown:  time.Minute,
		Now:       func() time.Time { return now },
	}
	emit := func(Event) error { return nil }
	for i := 0; i < 2; i++ {
		if err := fallback.Stream(context.Background(), Request{}, emit); err != nil {
			t.Fatalf("turn %d failed: %v", i+1, err)
		}
	}
	if primary.requests != 2 {
		t.Fatalf("primary ran %d times before the breaker engaged, want 2", primary.requests)
	}
	now = now.Add(2 * time.Minute)
	if err := fallback.Stream(context.Background(), Request{}, emit); err != nil {
		t.Fatalf("post-cooldown turn failed: %v", err)
	}
	if primary.requests != 3 {
		t.Fatalf("primary did not resume after cooldown (runs=%d)", primary.requests)
	}
}
