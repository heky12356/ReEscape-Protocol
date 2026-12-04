package aifunction

import (
	"context"
	"testing"
	"time"
)

func waitGateQueue(t *testing.T, g *concurrencyGate, n int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		count := len(g.waiters)
		g.mu.Unlock()
		if count == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("waiter did not enter scheduling queue")
}

func TestConcurrencyGatePrioritizesReplyAndReservesCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	g := newConcurrencyGate(2, 1)
	bg, err := g.acquire(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	backgroundReady := make(chan func(), 1)
	go func() {
		release, err := g.acquire(ctx, true)
		if err == nil {
			backgroundReady <- release
		}
	}()
	waitGateQueue(t, g, 1)
	reply, err := g.acquire(ctx, false)
	if err != nil {
		t.Fatal("background blocked reserved reply slot", err)
	}
	select {
	case release := <-backgroundReady:
		release()
		t.Fatal("background exceeded its cap")
	default:
	}
	reply()
	bg()
	select {
	case release := <-backgroundReady:
		release()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// At capacity one, already running work finishes, then foreground wins even
	// if background queued first.
	g = newConcurrencyGate(1, 1)
	held, _ := g.acquire(ctx, false)
	order := make(chan string, 2)
	unblock := make(chan struct{})
	go func() {
		r, e := g.acquire(ctx, true)
		if e == nil {
			order <- "background"
			r()
		}
	}()
	waitGateQueue(t, g, 1)
	go func() {
		r, e := g.acquire(ctx, false)
		if e == nil {
			order <- "reply"
			<-unblock
			r()
		}
	}()
	waitGateQueue(t, g, 2)
	held()
	if got := <-order; got != "reply" {
		t.Fatal(got)
	}
	close(unblock)
	if got := <-order; got != "background" {
		t.Fatal(got)
	}
}

func TestConcurrencyGateZeroUnlimitedAndCancellation(t *testing.T) {
	g := newConcurrencyGate(0, 0)
	var releases []func()
	for range 30 {
		r, e := g.acquire(context.Background(), false)
		if e != nil {
			t.Fatal(e)
		}
		releases = append(releases, r)
	}
	for _, r := range releases {
		r()
	}
	g = newConcurrencyGate(1, 1)
	held, _ := g.acquire(context.Background(), false)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, e := g.acquire(ctx, false); done <- e }()
	waitGateQueue(t, g, 1)
	cancel()
	if e := <-done; e == nil {
		t.Fatal("cancel ignored")
	}
	held()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active != 0 || len(g.waiters) != 0 {
		t.Fatal("cancel leaked capacity")
	}
}
