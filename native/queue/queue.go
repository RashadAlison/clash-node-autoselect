// Package queue serializes cooperative tasks. Lower priority numbers run first.
package queue

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const maxPending = 32

var (
	ErrFull  = errors.New("queue: pending limit reached")
	ErrPanic = errors.New("queue: callback panicked")
)

type flight struct {
	key      string
	priority int
	budget   time.Duration
	run      func(context.Context) error
	waiters  int
	done     chan struct{}
	err      error
}

func (f *flight) finish(err error) {
	f.err = err
	close(f.done)
}

// Queue uses one worker regardless of the number of callers. A flight's
// first caller supplies the callback and budget. Other callers share its
// result, but may stop waiting independently.
type Queue struct {
	ctx     context.Context
	wake    chan struct{}
	stopped chan struct{}

	mu      sync.Mutex
	pending []*flight
	active  *flight
	task    context.Context
	cancel  context.CancelFunc
}

// New starts a queue. Cancel ctx to shut it down, then call Wait.
func New(ctx context.Context) *Queue {
	q := &Queue{ctx: ctx, wake: make(chan struct{}, 1), stopped: make(chan struct{})}
	go q.loop()
	return q
}

// Wait waits for shutdown, including an already started commit or rollback.
func (q *Queue) Wait() { <-q.stopped }

// Do runs one callback per key. The budget starts when the worker starts the
// callback. A nonpositive budget uses only the queue's cancellation signal.
// Callbacks must honor their context and must not wait on this same Queue.
func (q *Queue) Do(ctx context.Context, key string, priority int, budget time.Duration, run func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := q.join(key, priority, budget, run)
	if err != nil {
		return err
	}
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		q.leave(f)
		return ctx.Err()
	case <-q.ctx.Done():
		return q.ctx.Err()
	}
}

func (q *Queue) join(key string, priority int, budget time.Duration, run func(context.Context) error) (*flight, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.ctx.Err(); err != nil {
		return nil, err
	}
	if f := q.active; f != nil && f.key == key && q.task.Err() == nil {
		f.waiters++
		f.priority = min(f.priority, priority)
		return f, nil
	}
	var f *flight
	for _, p := range q.pending {
		if p.key == key {
			f = p
			f.priority = min(f.priority, priority)
			break
		}
	}
	if f == nil {
		if len(q.pending) >= maxPending {
			// A saturated background queue must still admit emergency work.
			worst := 0
			for i, p := range q.pending {
				if p.priority >= q.pending[worst].priority {
					worst = i
				}
			}
			if priority >= q.pending[worst].priority {
				return nil, ErrFull
			}
			q.pending[worst].finish(ErrFull)
			q.pending = slices.Delete(q.pending, worst, worst+1)
		}
		f = &flight{key: key, priority: priority, budget: budget, run: run, done: make(chan struct{})}
		q.pending = append(q.pending, f)
	}
	f.waiters++
	if q.active != nil && preempts(f.priority, q.active.priority) {
		q.cancel()
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return f, nil
}

func preempts(next, active int) bool {
	// Routine probes must not continually restart a full scan. Emergency
	// recovery and manual actions may still interrupt it.
	return next < active && !(active == 5 && next > 1)
}

func (q *Queue) leave(f *flight) {
	q.mu.Lock()
	defer q.mu.Unlock()
	f.waiters--
	if f.waiters > 0 {
		return
	}
	if q.active == f {
		q.cancel()
	} else if i := slices.Index(q.pending, f); i >= 0 {
		q.pending = slices.Delete(q.pending, i, i+1)
	}
}

func (q *Queue) loop() {
	defer close(q.stopped)
	for {
		q.mu.Lock()
		if err := q.ctx.Err(); err != nil {
			for _, f := range q.pending {
				f.finish(err)
			}
			q.pending = nil
			q.mu.Unlock()
			return
		}
		if len(q.pending) == 0 {
			q.mu.Unlock()
			select {
			case <-q.ctx.Done():
			case <-q.wake:
			}
			continue
		}
		// With at most maxPending entries, this preserves FIFO ties and
		// accommodates priority upgrades without maintaining a heap.
		best := 0
		for i, p := range q.pending {
			if p.priority < q.pending[best].priority {
				best = i
			}
		}
		f := q.pending[best]
		q.pending = slices.Delete(q.pending, best, best+1)
		q.active = f
		if f.budget > 0 {
			q.task, q.cancel = context.WithTimeout(q.ctx, f.budget)
		} else {
			q.task, q.cancel = context.WithCancel(q.ctx)
		}
		q.mu.Unlock()

		err := execute(q.task, f.run)
		q.mu.Lock()
		q.cancel()
		q.active, q.task, q.cancel = nil, nil, nil
		f.finish(err)
		q.mu.Unlock()
	}
}

func execute(ctx context.Context, run func(context.Context) error) (err error) {
	defer func() {
		if recover() != nil {
			err = ErrPanic
		}
	}()
	if err = ctx.Err(); err != nil {
		return err
	}
	return run(ctx)
}

// WithCommit runs a synchronous critical section. Cancellation before entry
// prevents starting it. Once started, it gets its own 35-second context, so
// preemption cannot leave a change half-applied. The function must respect
// that deadline. The worker remains occupied until it returns.
func WithCommit(ctx context.Context, run func(context.Context) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	guard, cancel := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer cancel()
	return run(guard)
}
