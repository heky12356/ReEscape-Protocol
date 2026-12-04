package app

import (
	"context"
	"sync"
	"time"

	"project-yume/internal/model"
)

type forwardJob struct {
	response model.Response
	message  model.Msg
	result   chan model.Msg
}

type orderedMessageItem struct {
	result <-chan model.Msg
}

type forwardExpander interface {
	Expand(context.Context, model.Response) []model.MessagePart
}

type forwardDispatcher struct {
	ctx         context.Context
	expander    forwardExpander
	concurrency int
	timeout     time.Duration
	deliver     func(context.Context, model.Msg) error
	onError     func(error)

	jobs    *unboundedQueue[forwardJob]
	ordered *unboundedQueue[orderedMessageItem]

	closeOnce sync.Once
	workers   sync.WaitGroup
	dispatch  sync.WaitGroup

	errMu sync.Mutex
	err   error
}

func newForwardDispatcher(
	ctx context.Context,
	expander forwardExpander,
	concurrency int,
	timeout time.Duration,
	deliver func(context.Context, model.Msg) error,
	onError func(error),
) *forwardDispatcher {
	if concurrency <= 0 {
		concurrency = 1
	}
	d := &forwardDispatcher{
		ctx:         ctx,
		expander:    expander,
		concurrency: concurrency,
		timeout:     timeout,
		deliver:     deliver,
		onError:     onError,
		jobs:        newUnboundedQueue[forwardJob](),
		ordered:     newUnboundedQueue[orderedMessageItem](),
	}
	d.start()
	return d
}

func (d *forwardDispatcher) start() {
	for i := 0; i < d.concurrency; i++ {
		d.workers.Add(1)
		go func() {
			defer d.workers.Done()
			d.runWorker()
		}()
	}
	d.dispatch.Add(1)
	go func() {
		defer d.dispatch.Done()
		d.runDispatch()
	}()
}

func (d *forwardDispatcher) Submit(response model.Response, message model.Msg) bool {
	if d == nil || d.Err() != nil {
		return false
	}
	result := make(chan model.Msg, 1)
	if hasForwardSegment(response.Message) {
		if !d.jobs.Enqueue(forwardJob{
			response: response,
			message:  message,
			result:   result,
		}) {
			return false
		}
	} else {
		message.Parts = buildIncomingMessageParts(response)
		result <- message
	}
	return d.ordered.Enqueue(orderedMessageItem{result: result})
}

func (d *forwardDispatcher) runWorker() {
	for {
		job, ok := d.jobs.Wait(context.Background())
		if !ok {
			return
		}

		jobCtx := d.ctx
		cancel := func() {}
		if d.timeout > 0 {
			jobCtx, cancel = context.WithTimeout(d.ctx, d.timeout)
		}
		parts := buildIncomingMessageParts(job.response)
		if d.expander != nil {
			if expanded := d.expander.Expand(jobCtx, job.response); expanded != nil {
				parts = expanded
			}
		}
		cancel()
		job.message.Parts = parts
		job.result <- job.message
	}
}

func (d *forwardDispatcher) runDispatch() {
	for {
		item, ok := d.ordered.Wait(d.ctx)
		if !ok {
			return
		}
		var message model.Msg
		select {
		case message = <-item.result:
		case <-d.ctx.Done():
			return
		}
		if d.deliver == nil {
			continue
		}
		if err := d.deliver(d.ctx, message); err != nil {
			d.fail(err)
			return
		}
	}
}

func (d *forwardDispatcher) fail(err error) {
	if err == nil {
		return
	}
	d.errMu.Lock()
	if d.err == nil {
		d.err = err
	}
	d.errMu.Unlock()
	if d.onError != nil {
		d.onError(err)
	}
}

func (d *forwardDispatcher) Err() error {
	if d == nil {
		return nil
	}
	d.errMu.Lock()
	defer d.errMu.Unlock()
	return d.err
}

func (d *forwardDispatcher) Close() {
	if d == nil {
		return
	}
	d.closeOnce.Do(func() {
		d.jobs.Close()
		d.ordered.Close()
		d.workers.Wait()
		d.dispatch.Wait()
	})
}

func hasForwardSegment(segments []model.ReMessage) bool {
	for _, segment := range segments {
		if segment.Type == "forward" {
			return true
		}
	}
	return false
}

// unboundedQueue keeps the WebSocket receiver independent from forward-call
// latency. Excess work waits here instead of blocking frame reads or dropping
// messages when all forward workers are busy.
type unboundedQueue[T any] struct {
	mu     sync.Mutex
	items  []T
	head   int
	closed bool
	wake   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newUnboundedQueue[T any]() *unboundedQueue[T] {
	return &unboundedQueue[T]{
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}
}

func (q *unboundedQueue[T]) Enqueue(item T) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return false
	}
	q.items = append(q.items, item)
	q.mu.Unlock()
	q.signal()
	return true
}

func (q *unboundedQueue[T]) Wait(ctx context.Context) (T, bool) {
	var zero T
	if q == nil {
		return zero, false
	}
	for {
		wakeAnother := false
		q.mu.Lock()
		if q.head < len(q.items) {
			item := q.items[q.head]
			q.head++
			if q.head >= 64 && q.head*2 >= len(q.items) {
				q.items = append([]T(nil), q.items[q.head:]...)
				q.head = 0
			}
			wakeAnother = q.head < len(q.items)
			q.mu.Unlock()
			if wakeAnother {
				q.signal()
			}
			return item, true
		}
		if q.closed {
			q.items = nil
			q.head = 0
			q.mu.Unlock()
			return zero, false
		}
		q.mu.Unlock()

		select {
		case <-ctx.Done():
			return zero, false
		case <-q.done:
		case <-q.wake:
		}
	}
}

func (q *unboundedQueue[T]) Close() {
	if q == nil {
		return
	}
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.once.Do(func() { close(q.done) })
}

func (q *unboundedQueue[T]) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *unboundedQueue[T]) Len() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) - q.head
}
