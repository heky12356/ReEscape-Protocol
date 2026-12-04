package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSQLiteReadPoolDuringUncommittedWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, err := OpenPersistence(PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir(), ReadConnections: 3, BusyTimeout: 173 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if p.Database() == p.writeDB || p.Database().Stats().MaxOpenConnections != 3 || p.writeDB.Stats().MaxOpenConnections != 1 {
		t.Fatal("read pool and single write connection were not separated")
	}
	if _, err := p.ExecWrite(ctx, "INSERT INTO runtime_markers(name,value) VALUES('test','before')"); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	written := make(chan error, 1)
	go func() {
		written <- p.Write(ctx, func(ctx context.Context, db *sql.DB) error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "UPDATE runtime_markers SET value='after' WHERE name='test'"); err != nil {
				return err
			}
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return tx.Commit()
		})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var readers []*sql.Conn
	defer func() {
		for _, conn := range readers {
			conn.Close()
		}
	}()
	for i := 0; i < 3; i++ {
		conn, err := p.Database().Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readers = append(readers, conn)
		var value string
		if err := conn.QueryRowContext(ctx, "SELECT value FROM runtime_markers WHERE name='test'").Scan(&value); err != nil || value != "before" {
			t.Fatalf("read blocked or exposed uncommitted data: %q %v", value, err)
		}
		for pragma, want := range map[string]int{"query_only": 1, "foreign_keys": 1, "busy_timeout": 173} {
			var got int
			if err := conn.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
				t.Fatalf("connection %d pragma %s=%d: %v", i, pragma, got, err)
			}
		}
		if _, err := conn.ExecContext(ctx, "UPDATE runtime_markers SET value='bypass'"); err == nil {
			t.Fatal("reader accepted a write")
		}
	}
	unblock()
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	var value string
	if err := readers[0].QueryRowContext(ctx, "SELECT value FROM runtime_markers WHERE name='test'").Scan(&value); err != nil || value != "after" {
		t.Fatalf("committed result: %q %v", value, err)
	}
	for _, conn := range readers {
		conn.Close()
	}
	readers = nil
	// Force new physical connections, rather than only testing the first one.
	p.Database().SetMaxIdleConns(0)
	for i := 0; i < 2; i++ {
		var queryOnly int
		if err := p.Database().QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly); err != nil || queryOnly != 1 {
			t.Fatalf("replacement reader not configured: %d %v", queryOnly, err)
		}
	}
}

func TestWriterBackpressureAndCloseWakeBlockedProducers(t *testing.T) {
	w := newWriter(nil, 1, 4)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { unblock(); w.Close() })
	if err := w.Enqueue(context.Background(), 4, func(context.Context, *sql.DB) error { close(started); <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := w.Enqueue(ctx, 1, func(context.Context, *sql.DB) error { t.Error("rejected job executed"); return nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("backpressure: %v", err)
	}
	producer := make(chan error, 1)
	go func() {
		producer <- w.Enqueue(context.Background(), 1, func(context.Context, *sql.DB) error { return nil })
	}()
	closed := make(chan error, 1)
	go func() { closed <- w.Close() }()
	select {
	case err := <-producer:
		if !errors.Is(err, ErrWriterClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked producer was not woken by Close")
	}
	select {
	case <-closed:
		t.Fatal("Close returned before the accepted write finished")
	default:
	}
	unblock()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
}

func TestCriticalWriteWaitsForCompletionAfterCancellation(t *testing.T) {
	w := newWriter(nil, 2, 1024)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { unblock(); w.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	want := errors.New("transaction outcome")
	done := make(chan error, 1)
	go func() {
		done <- w.Write(ctx, 0, func(context.Context, *sql.DB) error { close(started); <-release; return want })
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		t.Fatalf("returned before transaction outcome: %v", err)
	default:
	}
	unblock()
	if err := <-done; !errors.Is(err, want) {
		t.Fatalf("lost final outcome: %v", err)
	}
}

func TestMixedPrivateGroupWritesAndCancelledAsyncLogsSurviveClose(t *testing.T) {
	options := PersistenceOptions{Backend: "sqlite", DataDir: t.TempDir(), SQLitePath: filepath.Join(t.TempDir(), "runtime # test.sqlite"), WriteQueueSize: 4, WriteQueueBytes: 4096}
	p, err := OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	var wg sync.WaitGroup
	failures := make(chan error, 24)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := fmt.Sprintf("message-%d", i)
			event := GroupEvent{GroupID: 42, MessageID: int64(i + 1), Role: "user", Text: key, At: time.Now()}
			stored, inserted, err := p.AppendGroupEvent(context.Background(), key, event)
			if err != nil || !inserted || stored.Sequence == 0 {
				failures <- fmt.Errorf("append %s: %v", key, err)
				return
			}
			if _, inserted, err := p.AppendGroupEvent(context.Background(), key, event); err != nil || inserted {
				failures <- fmt.Errorf("dedupe %s: %v", key, err)
				return
			}
			ctx, cancel := context.WithCancel(context.Background())
			if err := p.AppendRuntimeLog(ctx, "application", key); err != nil {
				failures <- err
			}
			cancel() // accepted asynchronous writes must outlive producer contexts
		}(i)
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	private := []byte(`{"sessions":{"private:7":{"user_id":7,"conversation":[{"role":"user","content":"hello"},{"role":"assistant","content":"first\nsecond"}]}}}`)
	if err := p.Snapshots.Save("memory/conversation_history.json", private); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenPersistence(options)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	events, err := reopened.GroupEvents(context.Background(), 42, 0, 0)
	if err != nil || len(events) != 12 {
		t.Fatalf("group restore: %d %v", len(events), err)
	}
	page, err := NewSQLiteQueryStore(reopened.Database()).Messages(context.Background(), "private:7", 10, "")
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("private restore: %+v %v", page, err)
	}
	var logs int
	if err := reopened.Database().QueryRow("SELECT COUNT(*) FROM runtime_logs").Scan(&logs); err != nil || logs != 12 {
		t.Fatalf("async logs not drained: %d %v", logs, err)
	}
}

func TestBackgroundWriteFailureIsReportedWithoutRecursiveLogging(t *testing.T) {
	p := queryTestPersistence(t)
	want := errors.New("disk unavailable")
	if err := p.writer.Enqueue(context.Background(), 1, func(context.Context, *sql.DB) error { return want }); err != nil {
		t.Fatal(err)
	}
	if err := p.WaitWrites(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckReady(context.Background()); !errors.Is(err, want) {
		t.Fatalf("failed async write hidden by readiness: %v", err)
	}
	if err := p.Close(); !errors.Is(err, want) {
		t.Fatalf("failed async write hidden by close: %v", err)
	}
}
