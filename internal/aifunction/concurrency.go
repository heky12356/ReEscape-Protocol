package aifunction

import (
	"context"
	"sync"
	"time"

	"project-yume/internal/config"
	"project-yume/internal/modelqueue"
)

type modelWaiter struct {
	background bool
	ready      chan struct{}
	granted    bool
}

// Background work is bounded separately so that it cannot occupy every reply slot.
// Already running HTTP calls are never preempted. Zero disables the total limit.
type concurrencyGate struct {
	mu                                         sync.Mutex
	limit, backgroundLimit, active, background int
	waiters                                    []*modelWaiter
}

func newConcurrencyGate(limit, background int) *concurrencyGate {
	return &concurrencyGate{limit: limit, backgroundLimit: background}
}

func (g *concurrencyGate) dispatchLocked() {
	for g.limit == 0 || g.active < g.limit {
		chosen := -1
		for i, w := range g.waiters {
			if !w.background {
				chosen = i
				break
			}
			if chosen < 0 && (g.backgroundLimit == 0 || g.background < g.backgroundLimit) {
				chosen = i
			}
		}
		if chosen < 0 {
			return
		}
		w := g.waiters[chosen]
		g.waiters = append(g.waiters[:chosen], g.waiters[chosen+1:]...)
		g.active++
		if w.background {
			g.background++
		}
		w.granted = true
		close(w.ready)
	}
}

func (g *concurrencyGate) acquire(ctx context.Context, background bool) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w := &modelWaiter{background: background, ready: make(chan struct{})}
	g.mu.Lock()
	g.waiters = append(g.waiters, w)
	g.dispatchLocked()
	g.mu.Unlock()
	select {
	case <-w.ready:
	case <-ctx.Done():
	}
	g.mu.Lock()
	if err := ctx.Err(); err != nil {
		if w.granted {
			g.active--
			if background {
				g.background--
			}
		} else {
			for i, queued := range g.waiters {
				if queued == w {
					g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
					break
				}
			}
		}
		g.dispatchLocked()
		g.mu.Unlock()
		return nil, err
	}
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.active--
			if background {
				g.background--
			}
			g.dispatchLocked()
		})
	}, nil
}

func getAIConcurrencyLimiter() *concurrencyGate {
	aiConcurrencyLimiterMu.Lock()
	defer aiConcurrencyLimiterMu.Unlock()
	aiConcurrencyLimiterOnce.Do(func() {
		cfg := config.GetConfig()
		limit := cfg.AiMaxConcurrency
		if limit < 0 {
			limit = defaultMaxConcurrency
		}
		background := cfg.AiBackgroundMaxConcurrency
		if background < 0 {
			background = 1
		}
		if limit > 1 && (background == 0 || background >= limit) {
			background = limit - 1
		}
		aiConcurrencyLimiter = newConcurrencyGate(limit, background)
	})
	return aiConcurrencyLimiter
}

func ResetAIConcurrencyLimiter() {
	aiConcurrencyLimiterMu.Lock()
	defer aiConcurrencyLimiterMu.Unlock()
	aiConcurrencyLimiter = nil
	aiConcurrencyLimiterOnce = sync.Once{}
}

func acquireAIConcurrency(ctx context.Context, timeout time.Duration) (func(), error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return getAIConcurrencyLimiter().acquire(waitCtx, modelqueue.IsBackground(ctx))
}
