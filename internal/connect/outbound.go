package connect

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"project-yume/internal/utils"
)

const (
	outboundQueueSize    = 256
	outboundEnqueueLimit = 200 * time.Millisecond
	outboundWriteLimit   = 5 * time.Second
)

var errOutboundClosed = errors.New("outbound writer is closed")

type queuedMessage struct {
	ctx         context.Context
	guard       func(func() error) error
	phase       *atomic.Int32 // 0 queued, 1 writing, 2 cancelled before writing
	messageType int
	payload     []byte
	result      chan error
}

type outboundWriter struct {
	queue    chan queuedMessage
	stopCh   chan struct{}
	doneCh   chan struct{}
	closedCh chan struct{}
	stopOnce sync.Once
}

func newOutboundWriter() *outboundWriter {
	return &outboundWriter{
		queue:    make(chan queuedMessage, outboundQueueSize),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
		closedCh: make(chan struct{}),
	}
}

func (w *outboundWriter) stop() {
	w.stopOnce.Do(func() {
		close(w.stopCh)
		close(w.closedCh)
	})
}

func ConnectionDone(conn *websocket.Conn) <-chan struct{} {
	if conn != nil {
		if value, ok := outboundWriters.Load(conn); ok {
			return value.(*outboundWriter).closedCh
		}
	}
	ch := make(chan struct{})
	close(ch)
	return ch
}

func (w *outboundWriter) run(conn *websocket.Conn) {
	defer close(w.doneCh)

	for {
		select {
		case msg := <-w.queue:
			err := msg.write(func() error {
				if err := conn.SetWriteDeadline(time.Now().Add(outboundWriteLimit)); err != nil {
					return err
				}
				return conn.WriteMessage(msg.messageType, msg.payload)
			})
			msg.result <- err
			close(msg.result)
		case <-w.stopCh:
			for {
				select {
				case msg := <-w.queue:
					msg.result <- errOutboundClosed
					close(msg.result)
				default:
					return
				}
			}
		}
	}
}

func (msg queuedMessage) write(write func() error) error {
	if !msg.phase.CompareAndSwap(0, 1) {
		if err := msg.ctx.Err(); err != nil {
			return err
		}
		return errOutboundClosed
	}
	if err := msg.ctx.Err(); err != nil {
		return err
	}
	if msg.guard != nil {
		return msg.guard(write)
	}
	return write()
}

// 按连接维护对应的单写协程实例。
var outboundWriters sync.Map // map[*websocket.Conn]*outboundWriter

func ensureOutboundWriter(conn *websocket.Conn) *outboundWriter {
	if conn == nil {
		return nil
	}

	if value, ok := outboundWriters.Load(conn); ok {
		return value.(*outboundWriter)
	}

	writer := newOutboundWriter()
	actual, loaded := outboundWriters.LoadOrStore(conn, writer)
	if loaded {
		return actual.(*outboundWriter)
	}

	go writer.run(conn)
	return writer
}

// WriteMessage 将消息放入队列，并由连接对应的单写协程串行写出。
func WriteMessage(conn *websocket.Conn, messageType int, payload []byte) error {
	return WriteMessageContext(context.Background(), conn, messageType, payload, nil)
}

// Cancellation removes a queued message logically. Once the writer has taken
// ownership, wait for its result so a successful write is never called unsent.
func WriteMessageContext(ctx context.Context, conn *websocket.Conn, messageType int, payload []byte, guard func(func() error) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	writer := ensureOutboundWriter(conn)
	if writer == nil {
		return errors.New("websocket connection is nil")
	}

	select {
	case <-writer.stopCh:
		return errOutboundClosed
	default:
	}

	req := queuedMessage{
		ctx:         ctx,
		guard:       guard,
		phase:       &atomic.Int32{},
		messageType: messageType,
		payload:     append([]byte(nil), payload...),
		result:      make(chan error, 1),
	}

	select {
	case writer.queue <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(outboundEnqueueLimit):
		return fmt.Errorf("outbound queue is full")
	case <-writer.stopCh:
		return errOutboundClosed
	}

	select {
	case err := <-req.result:
		return err
	case <-writer.stopCh:
		if req.phase.CompareAndSwap(0, 2) {
			return errOutboundClosed
		}
		return <-req.result
	case <-ctx.Done():
		if req.phase.CompareAndSwap(0, 2) {
			return ctx.Err()
		}
		// A write is in progress: its result decides whether it committed.
		return <-req.result
	}
}

// Close 先停止该连接的单写协程，再关闭底层 websocket 连接。
func Close(conn *websocket.Conn) error {
	if conn == nil {
		return nil
	}

	if value, ok := outboundWriters.Load(conn); ok {
		writer := value.(*outboundWriter)
		writer.stop()
		<-writer.doneCh
		outboundWriters.Delete(conn)
	}

	err := conn.Close()
	if err != nil && !errors.Is(err, websocket.ErrCloseSent) {
		utils.Warn("close websocket failed: %v", err)
		return err
	}

	return nil
}
