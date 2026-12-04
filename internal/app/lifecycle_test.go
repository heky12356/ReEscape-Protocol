package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"project-yume/internal/eventlog"
	"project-yume/internal/storage"
)

func TestStopWaitsForProducersAndHooksBeforeFinalFlush(t *testing.T) {
	options := storage.PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir()}
	p, err := storage.OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Components{Persistence: p, ctx: ctx, cancel: cancel, FlushWorker: storage.NewFlushWorker(time.Hour), EventHooks: eventlog.NewDispatcher(eventlog.HookOptions{})}
	finalizing, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { unblock(); c.Stop() })
	var finished atomic.Bool
	c.FlushWorker.Register("test-state", func() error {
		if !finished.Load() {
			t.Error("snapshot taken before the observer finished")
		}
		return p.Snapshots.Save("state.json", []byte(`{"finished":true}`))
	})
	go c.FlushWorker.Run(context.Background())
	c.EventHooks.AddObserve(func(context.Context, eventlog.Event) error {
		close(finalizing)
		<-release
		finished.Store(true)
		c.FlushWorker.MarkDirty("test-state")
		return p.AppendRuntimeLog(context.Background(), "application", "final hook")
	})
	c.workers.Go(func() {
		<-ctx.Done()
		c.EventHooks.After([]eventlog.Event{{Type: "shutdown bookkeeping"}})
	})
	done := make(chan error, 1)
	go func() { done <- c.Stop() }()
	select {
	case <-finalizing:
	case <-time.After(time.Second):
		t.Fatal("producer did not finish cancellation")
	}
	select {
	case err := <-done:
		t.Fatalf("Stop returned before final bookkeeping: %v", err)
	default:
	}
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not drain")
	}
	if c.workers.Go(func() { t.Error("new work admitted after Stop") }) {
		t.Fatal("worker admission stayed open")
	}
	reopened, err := storage.OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	data, err := reopened.Snapshots.Load("state.json")
	if err != nil || string(data) != `{"finished":true}` {
		t.Fatalf("final state missing after restart: %s %v", data, err)
	}
	var count int
	if err := reopened.Database().QueryRow("SELECT COUNT(*) FROM runtime_logs").Scan(&count); err != nil || count != 1 {
		t.Fatalf("final queued log missing: %d %v", count, err)
	}
}
