package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"project-yume/internal/metrics"
)

var ErrWriterClosed = errors.New("SQLite writer is closed")

// WriteFunc runs exclusively on the write connection. It must finish its
// transaction before returning and must not submit another writer job or log
// through the database sink. Queries inside a transaction use that transaction.
type WriteFunc func(context.Context, *sql.DB) error

type writeJob struct {
	ctx    context.Context
	write  WriteFunc
	weight int64
	done   chan error
}

// Writer owns the only runtime write connection. Admission is bounded by both
// job count and payload bytes; a full queue waits rather than dropping data.
type Writer struct {
	database *sql.DB
	queue    chan writeJob
	done     chan struct{}
	mu       sync.Mutex
	changed  chan struct{}
	closed   bool
	bytes    int64
	pending  int
	maxBytes int64
	failures int
	lastErr  error
}

func newWriter(database *sql.DB, capacity int, maxBytes int64) *Writer {
	if capacity <= 0 {
		capacity = 256
	}
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	w := &Writer{database: database, queue: make(chan writeJob, capacity), done: make(chan struct{}), changed: make(chan struct{}), maxBytes: maxBytes}
	go w.run()
	return w
}

// Write waits for the actual result, including COMMIT. Once admitted it always
// waits for completion, even if ctx is cancelled, so callers can safely consume
// results and never return while their captured values are still being changed.
func (w *Writer) Write(ctx context.Context, size int64, write WriteFunc) error {
	job := writeJob{ctx: ctx, write: write, done: make(chan error, 1)}
	if err := w.submit(ctx, size, job); err != nil {
		return err
	}
	return <-job.done
}

// Enqueue transfers ownership of a frozen payload to the writer. The admission
// context only limits waiting for queue space. Accepted jobs survive producer
// cancellation and are drained at shutdown, with their own execution timeout.
func (w *Writer) Enqueue(ctx context.Context, size int64, write WriteFunc) error {
	return w.submit(ctx, size, writeJob{write: write})
}

func (w *Writer) submit(ctx context.Context, size int64, job writeJob) error {
	if w == nil {
		return ErrWriterClosed
	}
	if job.write == nil {
		return fmt.Errorf("SQLite write function is nil")
	}
	// A single oversized payload gets the entire byte budget. This allows large
	// imports without permitting several of them to accumulate in the queue.
	job.weight = min(max(size, 1), w.maxBytes)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			return ErrWriterClosed
		}
		if len(w.queue) < cap(w.queue) && w.bytes+job.weight <= w.maxBytes {
			w.bytes += job.weight
			w.pending++
			w.queue <- job // send and close are protected by the same mutex
			w.mu.Unlock()
			return nil
		}
		changed := w.changed
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

func (w *Writer) run() {
	defer close(w.done)
	for job := range w.queue {
		started := time.Now()
		ctx := job.ctx
		cancel := func() {}
		if ctx == nil {
			ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		}
		err := ctx.Err()
		if err == nil {
			err = job.write(ctx, w.database)
		}
		cancel()
		result := "ok"
		if err != nil {
			result = "error"
		}
		metrics.IncCounter("bot_sqlite_write_total", "SQLite writer job results.", map[string]string{"result": result})
		metrics.ObserveDuration("bot_sqlite_write_duration", "SQLite writer execution duration.", time.Since(started), nil)
		w.mu.Lock()
		w.bytes -= job.weight
		w.pending--
		if err != nil && job.done == nil {
			w.failures++
			w.lastErr = err
		}
		close(w.changed)
		w.changed = make(chan struct{})
		w.mu.Unlock()
		if job.done != nil {
			job.done <- err
		} else if err != nil {
			// Logging to the database here would recursively queue behind ourselves.
			fmt.Fprintf(os.Stderr, "SQLite background write failed: %v\n", err)
		}
	}
}

// Barrier waits until all jobs accepted before it have finished.
func (w *Writer) Barrier(ctx context.Context) error {
	return w.Write(ctx, 0, func(context.Context, *sql.DB) error { return nil })
}

// Close rejects new jobs and waits for every accepted job. The database remains
// open until Persistence closes it after draining the queue.
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.queue)
		close(w.changed)
		w.changed = make(chan struct{})
	}
	w.mu.Unlock()
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failures > 0 {
		return fmt.Errorf("%d background SQLite writes failed; last error: %w", w.failures, w.lastErr)
	}
	return nil
}

func (p *Persistence) Write(ctx context.Context, write WriteFunc) error {
	return p.WriteSized(ctx, 0, write)
}

// WriteSized accounts for frozen payloads retained while a transaction waits.
func (p *Persistence) WriteSized(ctx context.Context, size int64, write WriteFunc) error {
	if p == nil {
		return ErrWriterClosed
	}
	return p.writer.Write(ctx, size, write)
}

// ExecWrite preserves synchronous persistence semantics for critical records.
func (p *Persistence) ExecWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if p == nil {
		return nil, ErrWriterClosed
	}
	var result sql.Result
	size := int64(len(query))
	for _, arg := range args {
		switch value := arg.(type) {
		case string:
			size += int64(len(value))
		case []byte:
			size += int64(len(value))
		}
	}
	err := p.WriteSized(ctx, size, func(ctx context.Context, db *sql.DB) error {
		var err error
		result, err = db.ExecContext(ctx, query, args...)
		return err
	})
	return result, err
}

// AppendRuntimeLog is asynchronous after admission. Strings are immutable, so
// queued log records cannot change while waiting for the writer.
func (p *Persistence) AppendRuntimeLog(ctx context.Context, kind, payload string) error {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	return p.writer.Enqueue(ctx, int64(len(payload)), func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, "INSERT INTO runtime_logs(created_at,kind,payload) VALUES(?,?,?)", at, kind, payload)
		return err
	})
}

func (p *Persistence) WaitWrites(ctx context.Context) error {
	return p.writer.Barrier(ctx)
}

func (p *Persistence) CheckReady(ctx context.Context) error {
	if p == nil || !p.Status().Ready || p.writer == nil {
		return fmt.Errorf("SQLite persistence is not ready")
	}
	p.writer.mu.Lock()
	closed := p.writer.closed
	failures, lastErr := p.writer.failures, p.writer.lastErr
	p.writer.mu.Unlock()
	if closed {
		return ErrWriterClosed
	}
	if failures > 0 {
		return fmt.Errorf("%d background writes failed: %w", failures, lastErr)
	}
	return p.database.PingContext(ctx)
}

type WriteQueueStatus struct {
	PendingJobs  int   `json:"pendingJobs"`
	PendingBytes int64 `json:"pendingBytes"`
	Capacity     int   `json:"capacity"`
	ByteLimit    int64 `json:"byteLimit"`
	Failures     int   `json:"failures"`
	Closed       bool  `json:"closed"`
}

func (w *Writer) Status() WriteQueueStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return WriteQueueStatus{PendingJobs: w.pending, PendingBytes: w.bytes, Capacity: cap(w.queue), ByteLimit: w.maxBytes, Failures: w.failures, Closed: w.closed}
}
