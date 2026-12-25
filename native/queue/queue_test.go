package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// Each synthetic test gets a virtual clock and verifies all goroutines exit.
func scenario(t *testing.T, f func(*testing.T, *Queue, context.CancelFunc)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		parent, stop := context.WithCancel(t.Context())
		q := New(parent)
		defer func() { stop(); q.Wait() }()
		f(t, q, stop)
	})
}

func submit(q *Queue, ctx context.Context, key string, p int, run func(context.Context) error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- q.Do(ctx, key, p, time.Minute, run) }()
	synctest.Wait()
	return result
}

func want(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func blocked(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		t.Fatalf("operation completed early: %v", err)
	default:
	}
}

func waitCancel(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func noop(context.Context) error           { return nil }
func forbidden(context.Context) error      { panic("unexpected second callback") }

func TestJoinAndCallerCancellation(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		release := make(chan struct{})
		shared := errors.New("shared")
		a := submit(q, ctx, "scan", 5, func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return shared
			}
		})
		b := submit(q, t.Context(), "scan", 5, forbidden)
		c := submit(q, t.Context(), "scan", 5, forbidden)
		cancel()
		want(t, <-a, context.Canceled)
		synctest.Wait()
		blocked(t, b)
		close(release)
		want(t, <-b, shared)
		want(t, <-c, shared)
		want(t, q.Do(ctx, "gone", 0, 0, forbidden), context.Canceled)
	})
}

func TestLastCallerLeaves(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		active := submit(q, ctx, "scan", 5, waitCancel)
		idle, drop := context.WithCancel(t.Context())
		pending := submit(q, idle, "next", 5, forbidden)
		drop()
		want(t, <-pending, context.Canceled)
		cancel()
		want(t, <-active, context.Canceled)
		synctest.Wait()
		if len(q.pending) != 0 || q.active != nil {
			t.Fatal("orphaned task")
		}
		want(t, q.Do(t.Context(), "scan", 5, 0, noop), nil)
	})
}

func TestScheduledPriorityAndFIFO(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		var order []string
		push := func(key string, p int) <-chan error {
			return submit(q, t.Context(), key, p, func(context.Context) error {
				order = append(order, key)
				return nil
			})
		}
		scan := submit(q, t.Context(), "scan", 5, waitCancel)
		standby := push("standby", 3)
		health1 := push("health1", 2)
		health2 := push("health2", 2)
		blocked(t, scan)
		blocked(t, health1)
		manual := push("manual", 1)
		want(t, <-scan, context.Canceled)
		for _, r := range []<-chan error{standby, health1, health2, manual} {
			want(t, <-r, nil)
		}
		if !slices.Equal(order, []string{"manual", "health1", "health2", "standby"}) {
			t.Fatal(order)
		}
		manual = submit(q, t.Context(), "manual", 1, waitCancel)
		want(t, q.Do(t.Context(), "emergency", 0, time.Second, noop), nil)
		want(t, <-manual, context.Canceled)
	})
}

func TestQueuedJoinPromotesPriority(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		health := submit(q, t.Context(), "health", 2, waitCancel)
		first := submit(q, t.Context(), "repair", 3, noop)
		second := submit(q, t.Context(), "repair", 0, forbidden)
		want(t, <-health, context.Canceled)
		want(t, <-first, nil)
		want(t, <-second, nil)
	})
}

func TestCanceledKeyCanBeResubmittedDuringCleanup(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		release := make(chan struct{})
		old := submit(q, t.Context(), "scan", 5, func(ctx context.Context) error {
			<-ctx.Done()
			<-release
			return ctx.Err()
		})
		urgent := submit(q, t.Context(), "recover", 0, noop)
		retry := submit(q, t.Context(), "scan", 5, noop)
		blocked(t, urgent)
		blocked(t, retry)
		close(release)
		want(t, <-old, context.Canceled)
		want(t, <-urgent, nil)
		want(t, <-retry, nil)
	})
}

func TestCapacityAndEmergencyAdmission(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		barrier := make(chan struct{})
		running := submit(q, t.Context(), "first", 0, func(context.Context) error { <-barrier; return nil })
		var requests []<-chan error
		for i := range maxPending {
			requests = append(requests, submit(q, t.Context(), fmt.Sprint(i), 5, noop))
		}
		want(t, q.Do(t.Context(), "excess", 5, 0, forbidden), ErrFull)
		join := submit(q, t.Context(), "0", 5, forbidden)
		urgent := submit(q, t.Context(), "urgent", 0, noop)
		want(t, <-requests[len(requests)-1], ErrFull)
		close(barrier)
		want(t, <-running, nil)
		want(t, <-urgent, nil)
		want(t, <-join, nil)
		for _, r := range requests[:len(requests)-1] {
			want(t, <-r, nil)
		}
	})
}

func TestExecutionBudgetAndPanicRecovery(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		start := time.Now()
		want(t, q.Do(t.Context(), "a", 1, time.Second, waitCancel), context.DeadlineExceeded)
		if time.Since(start) != time.Second {
			t.Fatal("wrong budget")
		}
		want(t, q.Do(t.Context(), "b", 1, 0, forbidden), ErrPanic)
		want(t, q.Do(t.Context(), "c", 1, 0, noop), nil)
	})
}

func TestCommitIsSerializedAndBounded(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, _ context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		want(t, WithCommit(ctx, forbidden), context.Canceled)
		start := time.Now()
		change := submit(q, t.Context(), "change", 5, func(ctx context.Context) error {
			return WithCommit(ctx, waitCancel)
		})
		urgent := submit(q, t.Context(), "emergency", 0, noop)
		blocked(t, urgent)
		time.Sleep(34 * time.Second)
		blocked(t, change)
		blocked(t, urgent)
		want(t, <-change, context.DeadlineExceeded)
		want(t, <-urgent, nil)
		if time.Since(start) != 35*time.Second {
			t.Fatal("wrong commit deadline")
		}
	})
}

func TestShutdownReleasesWaitersAndWaitsForCommit(t *testing.T) {
	scenario(t, func(t *testing.T, q *Queue, stop context.CancelFunc) {
		release := make(chan struct{})
		active := submit(q, t.Context(), "commit", 0, func(ctx context.Context) error {
			return WithCommit(ctx, func(guard context.Context) error {
				<-release
				return guard.Err()
			})
		})
		peer := submit(q, t.Context(), "commit", 0, forbidden)
		pending := submit(q, t.Context(), "later", 1, forbidden)
		stop()
		want(t, <-active, context.Canceled)
		want(t, <-peer, context.Canceled)
		want(t, <-pending, context.Canceled)
		want(t, q.Do(t.Context(), "final", 0, 0, forbidden), context.Canceled)
		select {
		case <-q.stopped:
			t.Fatal("worker exited during commit")
		default:
		}
		close(release)
		q.Wait()
		if q.pending != nil || q.active != nil {
			t.Fatal("unfinished shutdown")
		}
	})
}
