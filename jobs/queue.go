package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// ErrQueueClosed is returned when Enqueue is called after Shutdown has begun.
var ErrQueueClosed = errors.New("jobs: queue is closed")

// JobHandler processes a single queued job payload.
type JobHandler func(ctx context.Context, payload []byte) error

type jobConfig struct {
	maxRetries int
	backoff    time.Duration
}

// JobOption configures per-job retry and backoff behavior.
type JobOption func(*jobConfig)

// WithMaxRetries sets the maximum number of retry attempts after the initial failure.
func WithMaxRetries(n int) JobOption {
	return func(c *jobConfig) {
		if n >= 0 {
			c.maxRetries = n
		}
	}
}

// WithBackoff sets the base duration for exponential retry backoff.
func WithBackoff(base time.Duration) JobOption {
	return func(c *jobConfig) {
		if base > 0 {
			c.backoff = base
		}
	}
}

// DeadLetter records a job that exhausted all retry attempts.
type DeadLetter struct {
	ID        string
	Name      string
	Payload   []byte
	Attempts  int
	LastError string
	FailedAt  time.Time
}

type jobItem struct {
	id         string
	name       string
	payload    []byte
	maxRetries int
	backoff    time.Duration
}

// Queue is an embedded worker-pool job queue with exponential backoff retries
// and a dead-letter queue (DLQ).
type Queue struct {
	workers int

	mu       sync.RWMutex
	handlers map[string]JobHandler
	dlq      []DeadLetter
	closed   bool
	started  bool

	jobsCh  chan jobItem
	wg      sync.WaitGroup
	seq     atomic.Uint64
	stopMu  sync.Mutex
	cancel  context.CancelFunc
	workCtx context.Context
}

// NewQueue creates a Queue with the given number of concurrent workers.
func NewQueue(workers int) *Queue {
	if workers <= 0 {
		workers = 1
	}
	return &Queue{
		workers:  workers,
		handlers: make(map[string]JobHandler),
		jobsCh:   make(chan jobItem, 1024),
	}
}

// Register binds a named job handler.
func (q *Queue) Register(name string, handler JobHandler) {
	q.mu.Lock()
	q.handlers[name] = handler
	q.mu.Unlock()
}

// Enqueue submits a job for asynchronous execution.
func (q *Queue) Enqueue(name string, payload []byte, opts ...JobOption) error {
	cfg := jobConfig{
		maxRetries: 3,
		backoff:    25 * time.Millisecond,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	cp := make([]byte, len(payload))
	copy(cp, payload)

	id := fmt.Sprintf("job-%d", q.seq.Add(1))
	item := jobItem{
		id:         id,
		name:       name,
		payload:    cp,
		maxRetries: cfg.maxRetries,
		backoff:    cfg.backoff,
	}

	q.mu.RLock()
	closed := q.closed
	q.mu.RUnlock()
	if closed {
		return ErrQueueClosed
	}

	select {
	case q.jobsCh <- item:
		return nil
	default:
		// If buffer is full, block unless closed.
		q.jobsCh <- item
		return nil
	}
}

// DLQ returns a snapshot of all jobs that failed all retries.
func (q *Queue) DLQ() []DeadLetter {
	q.mu.RLock()
	defer q.mu.RUnlock()
	out := make([]DeadLetter, len(q.dlq))
	copy(out, q.dlq)
	return out
}

// Start launches the worker goroutines. Calling Start more than once is a no-op.
func (q *Queue) Start(ctx context.Context) {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return
	}
	q.started = true
	q.workCtx, q.cancel = context.WithCancel(ctx)
	q.mu.Unlock()

	for i := 0; i < q.workers; i++ {
		q.wg.Add(1)
		go q.worker()
	}
}

// Shutdown stops accepting new jobs and waits for in-flight jobs to drain or
// for ctx to expire.
func (q *Queue) Shutdown(ctx context.Context) error {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		close(q.jobsCh)
	}
	q.mu.Unlock()

	done := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		if q.cancel != nil {
			q.cancel()
		}
		return nil
	case <-ctx.Done():
		if q.cancel != nil {
			q.cancel()
		}
		return ctx.Err()
	}
}

func (q *Queue) worker() {
	defer q.wg.Done()
	for item := range q.jobsCh {
		q.execute(item)
	}
}

func (q *Queue) execute(item jobItem) {
	q.mu.RLock()
	h, ok := q.handlers[item.name]
	q.mu.RUnlock()

	if !ok || h == nil {
		q.pushDLQ(item, 1, fmt.Errorf("jobs: no handler registered for %q", item.name))
		return
	}

	var lastErr error
	attempts := 0
	totalAllowed := item.maxRetries + 1
	for attempts < totalAllowed {
		attempts++
		if err := h(q.workCtx, item.payload); err == nil {
			return
		} else {
			lastErr = err
		}

		if attempts >= totalAllowed {
			break
		}

		delay := item.backoff * time.Duration(1<<(attempts-1))
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-q.workCtx.Done():
			timer.Stop()
			q.pushDLQ(item, attempts, lastErr)
			return
		}
	}

	q.pushDLQ(item, attempts, lastErr)
}

func (q *Queue) pushDLQ(item jobItem, attempts int, err error) {
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	q.mu.Lock()
	q.dlq = append(q.dlq, DeadLetter{
		ID:        item.id,
		Name:      item.name,
		Payload:   item.payload,
		Attempts:  attempts,
		LastError: errMsg,
		FailedAt:  time.Now(),
	})
	q.mu.Unlock()
}
