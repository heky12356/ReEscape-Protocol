package connect

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestCancelledQueuedWriteNeverReachesWebSocket(t *testing.T) {
	// Hold the writer before it consumes the queue, reproducing congestion
	// deterministically without depending on OS socket buffer sizes.
	conn := &websocket.Conn{}
	writer := newOutboundWriter()
	outboundWriters.Store(conn, writer)
	t.Cleanup(func() { outboundWriters.Delete(conn) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- WriteMessageContext(ctx, conn, websocket.TextMessage, []byte("stale"), nil) }()
	var queued queuedMessage
	select {
	case queued = <-writer.queue:
	case <-time.After(time.Second):
		t.Fatal("message was not queued")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("queued cancellation blocked on writer")
	}
	written := false
	err := queued.write(func() error { written = true; return nil })
	if !errors.Is(err, context.Canceled) || written {
		t.Fatal("cancelled queue entry was written")
	}
}

func TestQueuedWriteChecksGuardAtDequeue(t *testing.T) {
	current := true
	message := queuedMessage{
		ctx: context.Background(), phase: &atomic.Int32{},
		guard: func(write func() error) error {
			if !current {
				return context.Canceled
			}
			return write()
		},
	}
	current = false
	written := false
	err := message.write(func() error { written = true; return nil })
	if !errors.Is(err, context.Canceled) || written {
		t.Fatal("outdated entry passed its final guard")
	}
}

func TestWriterStopReleasesQueuedCallWithoutReportingItWritten(t *testing.T) {
	conn := &websocket.Conn{}
	writer := newOutboundWriter()
	outboundWriters.Store(conn, writer)
	t.Cleanup(func() { outboundWriters.Delete(conn) })
	done := make(chan error, 1)
	go func() { done <- WriteMessage(conn, websocket.TextMessage, []byte("queued")) }()
	var queued queuedMessage
	select {
	case queued = <-writer.queue:
	case <-time.After(time.Second):
		t.Fatal("message was not queued")
	}
	writer.stop()
	select {
	case err := <-done:
		if !errors.Is(err, errOutboundClosed) {
			t.Fatalf("error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("writer shutdown left a caller blocked")
	}
	written := false
	if err := queued.write(func() error { written = true; return nil }); err == nil || written {
		t.Fatal("abandoned queue entry was reported written")
	}
}
