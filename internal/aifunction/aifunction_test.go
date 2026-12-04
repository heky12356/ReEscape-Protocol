package aifunction

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	openai "github.com/sashabaranov/go-openai"
	"project-yume/internal/config"
)

func TestRetryableAIErrorClassification(t *testing.T) {
	if !isRetryableAIError(errors.New("upstream returned 503")) {
		t.Fatal("503 should be retryable")
	}
	if isRetryableAIError(context.Canceled) {
		t.Fatal("context cancellation should not be retryable")
	}
	for _, status := range []int{400, 401, 403, 404, 422, 408, 429, 500, 503} {
		want := status == 408 || status == 429 || status >= 500
		for _, err := range []error{
			&openai.APIError{HTTPStatusCode: status, Message: "image 500x500 timeout is not supported"},
			&openai.RequestError{HTTPStatusCode: status, Err: errors.New("image 500x500 timeout is not supported")},
		} {
			if got := isRetryableAIError(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("HTTP %d retry=%t, want %t", status, got, want)
			}
		}
	}
}

func TestCompletionFailureReportsActualAttempts(t *testing.T) {
	for _, test := range []struct {
		name     string
		retries  int
		statuses []int
		want     int
	}{
		{"bad-request", 3, []int{400}, 1},
		{"transient-then-bad-request", 3, []int{503, 400}, 2},
		{"exhausted", 1, []int{503}, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				index := min(int(calls.Add(1))-1, len(test.statuses)-1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.statuses[index])
				// Match the gateway's non-OpenAI error envelope and misleading digits.
				fmt.Fprint(w, `{"code":20015,"message":"Animated GIF 500x500 images are not supported","data":null}`)
			}))
			defer server.Close()
			cfg := config.GetConfig()
			previous := *cfg
			previousClient := getClient()
			t.Cleanup(func() {
				*cfg = previous
				clientMu.Lock()
				client = previousClient
				clientMu.Unlock()
				ResetRateLimiter()
				ResetAIConcurrencyLimiter()
			})
			cfg.AiBaseUrl, cfg.AiKEY, cfg.AiRetryCount, cfg.AiTimeout = server.URL, "test", test.retries, 3
			cfg.AiRateLimit, cfg.AiMaxConcurrency = 20, 1
			ReloadClient()
			ResetRateLimiter()
			ResetAIConcurrencyLimiter()
			_, err := createChatCompletionWithPolicy(context.Background(), openai.ChatCompletionRequest{Model: "test", Messages: []openai.ChatCompletionMessage{{Role: "user", Content: "test"}}}, aiTraceMeta{})
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("after %d attempts", test.want)) || int(calls.Load()) != test.want {
				t.Fatalf("calls=%d err=%v, want %d", calls.Load(), err, test.want)
			}
		})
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
	gate := newConcurrencyGate(1, 1)
	release, err := gate.acquire(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = gate.acquire(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	release()
	release, err = gate.acquire(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release() // Releases are idempotent.
}

func TestAIAttemptDeadlineIncludesConcurrencyQueueWait(t *testing.T) {
	releaseServer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		<-releaseServer
	}))
	defer server.Close()
	defer close(releaseServer)

	cfg := config.GetConfig()
	previous := *cfg
	previousClient := getClient()
	t.Cleanup(func() {
		*cfg = previous
		clientMu.Lock()
		client = previousClient
		clientMu.Unlock()
		ResetRateLimiter()
		ResetAIConcurrencyLimiter()
	})
	cfg.AiBaseUrl, cfg.AiKEY = server.URL, "test"
	cfg.AiRetryCount, cfg.AiTimeout = 0, 2
	cfg.AiRateLimit, cfg.AiMaxConcurrency, cfg.AiBackgroundMaxConcurrency = 6000, 1, 0
	ReloadClient()
	ResetRateLimiter()
	ResetAIConcurrencyLimiter()

	releaseHeld, err := getAIConcurrencyLimiter().acquire(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(800 * time.Millisecond)
		releaseHeld()
	}()

	started := time.Now()
	_, err = createChatCompletionWithPolicy(
		context.Background(),
		openai.ChatCompletionRequest{Model: "test", Messages: []openai.ChatCompletionMessage{{Role: "user", Content: "test"}}},
		aiTraceMeta{Kind: "attempt-deadline"},
	)
	elapsed := time.Since(started)
	releaseHeld()
	if err == nil {
		t.Fatal("expected the shared attempt deadline to cancel the provider call")
	}
	if elapsed < 1700*time.Millisecond || elapsed > 2400*time.Millisecond {
		t.Fatalf("queue wait escaped the attempt deadline: elapsed=%v", elapsed)
	}
}

func TestRateLimitWaitFailureReleasesConcurrencySlot(t *testing.T) {
	cfg := config.GetConfig()
	previous := *cfg
	t.Cleanup(func() {
		*cfg = previous
		ResetRateLimiter()
		ResetAIConcurrencyLimiter()
	})
	cfg.AiTimeout, cfg.AiRetryCount = 1, 0
	cfg.AiRateLimit, cfg.AiMaxConcurrency = 1, 1
	ResetRateLimiter()
	ResetAIConcurrencyLimiter()
	limiter := getAILimiter()
	<-limiter.tokens

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := createChatCompletionWithPolicy(
		ctx,
		openai.ChatCompletionRequest{Model: "test", Messages: []openai.ChatCompletionMessage{{Role: "user", Content: "test"}}},
		aiTraceMeta{Kind: "rate-release"},
	)
	if err == nil || !strings.Contains(err.Error(), "wait rate limiter failed") {
		t.Fatalf("expected rate wait failure, got %v", err)
	}
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer checkCancel()
	release, err := getAIConcurrencyLimiter().acquire(checkCtx, false)
	if err != nil {
		t.Fatalf("rate wait failure leaked the concurrency slot: %v", err)
	}
	release()
}
