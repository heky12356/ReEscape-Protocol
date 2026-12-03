package aifunction

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetryableAIErrorClassification(t *testing.T) {
	if !isRetryableAIError(errors.New("upstream returned 503")) {
		t.Fatal("503 should be retryable")
	}
	if isRetryableAIError(context.Canceled) {
		t.Fatal("context cancellation should not be retryable")
	}
}

func TestBackoffDelayIsBounded(t *testing.T) {
	for attempt := 1; attempt < 20; attempt++ {
		delay := backoffDelay(attempt)
		if delay < baseRetryDelay/2 || delay > maxRetryDelay {
			t.Fatalf("attempt %d delay = %s, outside bounds", attempt, delay)
		}
	}
}

func TestTokenBucketWaitHonorsContext(t *testing.T) {
	limiter := &tokenBucketLimiter{tokens: make(chan struct{}, 1)}
	limiter.tokens <- struct{}{}
	if err := limiter.Wait(context.Background()); err != nil {
		t.Fatalf("first token: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := limiter.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait error = %v, want context canceled", err)
	}
}

func TestAIConcurrencyLimiterHonorsCapacityAndContext(t *testing.T) {
	limiter := newAIConcurrencyLimiter(1)
	if limiter == nil || cap(limiter) != 1 {
		t.Fatalf("unexpected limiter: %#v", limiter)
	}
	ResetAIConcurrencyLimiter()
	aiConcurrencyLimiterMu.Lock()
	aiConcurrencyLimiter = limiter
	aiConcurrencyLimiterOnce.Do(func() {})
	aiConcurrencyLimiterMu.Unlock()
	t.Cleanup(ResetAIConcurrencyLimiter)

	release, err := acquireAIConcurrency(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = acquireAIConcurrency(ctx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait error = %v, want context canceled", err)
	}
	release()
	nextRelease, err := acquireAIConcurrency(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	nextRelease()
}
