package chatgpt

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// FallbackBackend serves generation through a fast primary transport and
// transparently switches to an operator-owned secondary transport only while
// the primary is blocked by upstream bot-defense. Partial streams are never
// replayed: once a turn has emitted output on the primary, its result is
// final even if the stream later fails.
type FallbackBackend struct {
	Primary interface {
		Stream(ctx context.Context, in Request, emit func(Event) error) error
	}
	Secondary interface {
		Stream(ctx context.Context, in Request, emit func(Event) error) error
	}
	// Cooldown keeps traffic on the secondary after repeated primary blocks so
	// ordinary turns do not pay the failed-direct round trip every time.
	Cooldown time.Duration
	// Now is overridable for tests.
	Now func() time.Time

	mu                sync.Mutex
	consecutiveBlocks int
	blockedUntil      time.Time
}

func (f *FallbackBackend) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *FallbackBackend) cooldown() time.Duration {
	if f.Cooldown > 0 {
		return f.Cooldown
	}
	return 5 * time.Minute
}

// preferSecondary reports whether the circuit breaker currently holds traffic
// on the secondary transport.
func (f *FallbackBackend) preferSecondary() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now().Before(f.blockedUntil)
}

func (f *FallbackBackend) recordPrimaryBlocked() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consecutiveBlocks++
	if f.consecutiveBlocks >= 2 {
		f.blockedUntil = f.now().Add(f.cooldown())
	}
}

func (f *FallbackBackend) recordPrimarySuccess() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.consecutiveBlocks = 0
	f.blockedUntil = time.Time{}
}

func (f *FallbackBackend) Stream(ctx context.Context, in Request, emit func(Event) error) error {
	if f.Primary == nil {
		return errors.New("no chat transport is configured")
	}
	if f.Secondary != nil && f.preferSecondary() {
		return f.Secondary.Stream(ctx, in, emit)
	}

	var emitted bool
	wrapped := func(event Event) error {
		if event.Text != "" || event.Done {
			emitted = true
		}
		return emit(event)
	}
	err := f.Primary.Stream(ctx, in, wrapped)
	if err == nil {
		f.recordPrimarySuccess()
		return nil
	}
	if emitted || !shouldFallBackToBrowser(err) || f.Secondary == nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.recordPrimaryBlocked()
	secondaryErr := f.Secondary.Stream(ctx, in, emit)
	if secondaryErr == nil {
		return nil
	}
	// The blocked-direct reason is the actionable diagnosis; a fallback
	// transport that is itself down must not bury it.
	return fmt.Errorf("%w (browser fallback unavailable: %v)", err, secondaryErr)
}

// shouldFallBackToBrowser reports whether an error means the direct Web
// transport was blocked by bot-defense rather than experiencing an ordinary
// failure that would also affect the browser path.
func shouldFallBackToBrowser(err error) bool {
	var upstream *UpstreamError
	if errors.As(err, &upstream) && upstream.StatusCode == 403 {
		return true
	}
	if errors.Is(err, ErrCloudflareChallenge) {
		return true
	}
	return isSentinelFailure(err)
}

type fallbackCatalog interface {
	Models(context.Context) ([]Model, error)
}

type fallbackImageGenerator interface {
	GenerateImage(context.Context, ImageGenerationRequest) (ImageGenerationResult, error)
}

// Models serves the catalog from the primary transport and falls back to the
// secondary when the primary is challenged or unavailable.
func (f *FallbackBackend) Models(ctx context.Context) ([]Model, error) {
	if f.Primary != nil {
		if catalog, ok := f.Primary.(fallbackCatalog); ok {
			models, err := catalog.Models(ctx)
			if err == nil && len(models) > 0 {
				return models, nil
			}
		}
	}
	if f.Secondary != nil {
		if catalog, ok := f.Secondary.(fallbackCatalog); ok {
			if models, err := catalog.Models(ctx); err == nil {
				return models, nil
			}
		}
	}
	return nil, &UpstreamError{StatusCode: 503, Message: "no transport could serve the model catalog"}
}

// GenerateImage serves generation from the direct transport when it can and
// keeps the browser relay as the blocked-path fallback.
func (f *FallbackBackend) GenerateImage(ctx context.Context, in ImageGenerationRequest) (ImageGenerationResult, error) {
	var primaryErr error
	if generator, ok := any(f.Primary).(fallbackImageGenerator); ok {
		result, err := generator.GenerateImage(ctx, in)
		if err == nil {
			return result, nil
		}
		primaryErr = err
	}
	if generator, ok := any(f.Secondary).(fallbackImageGenerator); ok {
		result, err := generator.GenerateImage(ctx, in)
		if err == nil {
			return result, nil
		}
		if primaryErr != nil {
			return ImageGenerationResult{}, fmt.Errorf("%v (browser fallback also failed: %v)", primaryErr, err)
		}
		return result, err
	}
	if primaryErr != nil {
		return ImageGenerationResult{}, primaryErr
	}
	return ImageGenerationResult{}, errors.New("no configured transport supports image generation")
}

// isSentinelFailure detects local requirements/preparation failures, which
// mean the direct transport could not establish integrity state at all. These
// surface wrapped from Client.Stream ("requirements: ...") or LocalSentinel
// ("sentinel: ...").
func isSentinelFailure(err error) bool {
	for current := err; current != nil; current = errors.Unwrap(current) {
		text := current.Error()
		if strings.HasPrefix(text, "requirements: ") || strings.HasPrefix(text, "sentinel ") || strings.HasPrefix(text, "sentinel: ") {
			return true
		}
	}
	return false
}
