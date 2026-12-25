// Package backend runs the selector, recovery transactions and desktop control
// service. A host owns process lifetime, credentials and authenticated IPC.
package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/queue"
	"context"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

type lineChecker interface {
	Validate(context.Context, string, bool, bool) string
}
type healthBackend interface {
	lineChecker
	alive(context.Context) error
}
type health struct {
	failures, slow        int
	last, standby, slowAt time.Time
	standbyEvery          time.Duration
}

type probeSchedule struct {
	current atomic.Pointer[control.ProbeSettings]
	reset   chan struct{}
}

func (p *probeSchedule) update(settings control.ProbeSettings) {
	prev := p.current.Swap(&settings)
	if prev != nil && prev.IntervalMinutes != settings.IntervalMinutes {
		select {
		case p.reset <- struct{}{}:
		default:
		}
	}
}

func (h *health) next(t time.Time, status string, elapsed time.Duration) Request {
	r := Request{at: float64(t.Unix())}
	if status == "offline" {
		*h = health{standbyEvery: h.standbyEvery}
		return r
	}
	if status != "success" && status != "network" {
		h.failures = 0
		h.slow = 0
		return r
	}
	if status == "network" {
		h.failures++
		h.slow = 0
		if h.failures >= 2 && t.Sub(h.last) >= time.Minute {
			h.last = t
			r.Op = "primary"
			r.count = h.failures
		}
		return r
	}
	h.failures = 0
	h.last = time.Time{}
	if elapsed > 2500*time.Millisecond {
		h.slow++
	} else {
		h.slow = 0
	}
	if h.slow >= 3 && t.Sub(h.slowAt) >= 5*time.Minute {
		h.slowAt = t
		r.Op = "slow"
		r.count = h.slow
	} else if t.Sub(h.standby) >= h.standbyEvery {
		h.standby = t
		r.Op = "standby"
	}
	return r
}
func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func (a *Agent) monitor(ctx context.Context, m healthBackend, submit func(Request)) {
	var h health
	for d := 3 * time.Second; wait(ctx, d); {
		d = 10 * time.Second
		if !a.online() {
			a.line.invalidate()
			h.next(time.Now(), "offline", 0)
			d = 5 * time.Second
			continue
		}
		if a.c.blocked() {
			a.line.invalidate()
			continue
		}
		if e := m.alive(ctx); e != nil {
			if errors.Is(e, authFailed) {
				log.Print("控制器拒绝鉴权，暂停处置")
			}
			continue
		}
		start := time.Now()
		status := a.checkLine(ctx, m, true, false)
		h.standbyEvery = time.Duration(a.schedule.current.Load().StandbySeconds) * time.Second
		r := h.next(time.Now(), status, time.Since(start))
		if h.failures == 1 {
			d = 2 * time.Second
		}
		if r.Op != "" {
			submit(r)
		}
	}
}

// runService gives every host the same queue and monitoring lifecycle.
// Stop accepting work first, then drain any commit or rollback in progress.
func (a *Agent) runService(ctx context.Context, m healthBackend, serve func(context.Context) error, watchLog func(context.Context, func(Request))) error {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	a.q = queue.New(ctx)
	defer func() { cancel(); a.q.Wait(); workers.Wait() }()
	start := func(fn func()) { workers.Add(1); go func() { defer workers.Done(); fn() }() }
	if !a.readOnly {
		s, err := loadState(a.c.State)
		if err != nil {
			return err
		}
		a.schedule = &probeSchedule{reset: make(chan struct{}, 1)}
		a.schedule.update(s.settings())
		submit := func(r Request) {
			start(func() {
				e := a.dispatch(ctx, r)
				if e != nil && ctx.Err() == nil && !errors.Is(e, context.Canceled) {
					log.Printf("%s 任务未完成，等待重新核验", r.Op)
				}
			})
		}
		start(func() { a.monitor(ctx, m, submit) })
		start(func() {
			timer := time.NewTimer(2 * time.Minute)
			defer timer.Stop()
			var lastRepair time.Time
			for {
				select {
				case <-ctx.Done():
					return
				case <-a.schedule.reset:
				case <-timer.C:
					// A shorter main-pool interval must not multiply separate exit checks.
					if a.dispatch(ctx, Request{Op: "full"}) == nil && len(a.c.Exits) > 0 && time.Since(lastRepair) >= 30*time.Minute {
						lastRepair = time.Now()
						submit(Request{Op: "repair", at: now()})
					}
				}
				timer.Reset(time.Duration(a.schedule.current.Load().IntervalMinutes) * time.Minute)
			}
		})

		if watchLog != nil {
			start(func() { watchLog(ctx, submit) })
		}
	}
	return serve(ctx)
}
