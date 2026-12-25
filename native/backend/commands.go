package backend

import (
	"clash-node-autoselect/native/control"
	"context"
	"errors"
	"os"
	"slices"
	"time"
)

type reply = control.Reply

func (a *Agent) status(ctx context.Context) (reply, error) {
	s, e := loadState(a.c.State)
	if a.readOnly && a.preview && os.IsNotExist(e) {
		s, e = &State{}, nil
	}
	if e != nil {
		return nil, e
	}
	i, e := a.inventory(ctx)
	if e != nil {
		return nil, e
	}
	t := now()
	deferred := 0
	var failedAt int64
	nodes := make([]reply, 0, len(i.Names))
	events, e := a.store.events()
	if e != nil {
		return nil, e
	}
	pool := control.PoolStatus{Pool: s.scope(), Available: i.available, Metadata: i.metadata}
	for k, n := range pool.Available {
		meta := pool.Metadata[k]
		visible := accepts(pool.Pool, n, meta)
		if !visible && n != i.Current {
			continue
		}
		p := i.Proxies[n]
		q := s.Quality[n]
		ttl := float64(a.c.TTL)
		blocked := s.Blacklist[n]
		if blocked < t {
			blocked = 0
		}
		standby := n != i.Current && slices.Contains(s.Pool, n) && blocked == 0 && q.OK && q.At <= t && t-q.At <= ttl && s.PoolAt <= t && t-s.PoolAt <= ttl
		var at, lastAt int64
		var lastMS int
		samples := []int{}
		for _, h := range p.History {
			if h.Time.Unix() > 0 && h.Time.Unix() <= int64(t)+5 && h.Delay >= 0 && h.Time.Unix() >= at {
				at = h.Time.Unix()
				samples = append(samples, h.Delay)
				if h.Delay > 0 && at <= int64(t) {
					lastMS, lastAt = h.Delay, at
				} else if h.Delay == 0 && n == i.Current && at <= int64(t) {
					failedAt = at
				}
			}
		}
		if !visible {
			continue
		}
		if n != i.Current && s.Sampling.Deferred(n, int64(t)) {
			deferred++
		}
		if len(samples) == 0 {
			for _, h := range s.History[n] {
				if h.Timestamp > 0 && h.Timestamp <= t+5 {
					samples = append(samples, int(h.MedianMS))
					at = int64(h.Timestamp)
				}
			}
		}
		// A complete run's median is a useful fallback when all raw
		// samples failed. Do not insert it into the raw trend or success rate.
		if lastAt == 0 {
			for _, h := range s.History[n] {
				if int64(h.Timestamp) > lastAt && h.Timestamp <= t && int(h.MedianMS) > 0 {
					lastAt, lastMS = int64(h.Timestamp), int(h.MedianMS)
				}
			}
		}
		region := meta.Region
		if region == "ZZ" {
			region = ""
		}
		nodes = append(nodes, reply{"last_ms": lastMS, "last_at": lastAt, "name": n, "samples": samples[max(0, len(samples)-10):], "at": at, "region": region, "standby": standby, "isolated": int64(blocked), "source": meta.Source})
	}
	msg := ""
	blocked := a.c.blocked()
	if blocked {
		msg = "维护中，暂停选点"
	}
	if a.readOnly {
		msg = "只读影子实例，禁止切换"
	}
	online, monitoring := a.online(), !a.readOnly && !blocked
	if !online || !monitoring {
		a.line.invalidate()
	}
	health := a.line.report(i, time.Now(), failedAt, online, monitoring)
	out := reply{"v": 1, "ok": true, "health": health, "revision": revision(i, s, a.c), "choices": i.Choices, "decision": reply{"action": s.Decision["action"], "target": s.Decision["target"], "reason": s.Decision["reason"]}, "mode": a.c.Mode, "current": i.Current, "groups": len(i.Groups), "nodes": nodes, "pool": pool, "events": events, "online": online, "monitoring": monitoring, "message": msg, "until": int64(s.Hold)}
	m := a.c.meter(s, time.Now())
	if m.err == nil {
		u := m.used
		out["probes"] = control.ProbeStatus{Settings: s.settings(), Day: u.Day, Scheduled: u.Scheduled, Standby: u.Standby,
			Recovery: u.Recovery, Manual: u.Manual, LastFull: s.Sampling.LastFull, Deferred: deferred}
	} else if msg == "" {
		out["message"] = m.err.Error()
	}
	return out, nil
}
func (a *Agent) dispatch(ctx context.Context, r Request) error {
	p := 0
	budget := 150 * time.Second
	switch r.Op {
	case "switch", "resume", "set_pool", "set_probes":
		p = 1
		budget = 45 * time.Second
	case "repair":
		p = 3
		budget = 240 * time.Second
	case "standby":
		p = 3
		budget = 55 * time.Second
	case "full":
		p = 5
		budget = 300 * time.Second
	}
	key := r.Op + "\x00" + r.Target + "\x00" + r.Revision
	if r.Pool != nil {
		key += "\x00" + hash(r.Pool)
	}
	if r.Settings != nil {
		key += "\x00" + hash(r.Settings)
	}
	return a.q.Do(ctx, key, p, budget, func(task context.Context) error {
		deadline := time.Now().Add(180 * time.Second)
		if r.at != 0 {
			deadline = time.Unix(int64(r.at), 0).Add(180 * time.Second)
		}
		for {
			err := a.run(task, r)
			if p != 0 || !errors.Is(err, lockBusy) || !time.Now().Before(deadline) || !wait(task, 2*time.Second) {
				return err
			}
		}
	})
}

var desktopErrors = []error{changed, offline, inconclusive, rejected, pendingRestore, unsupported, controllerDown, authFailed, dbError, selectGroup, emptyCandidates}

// Keep the desktop protocol separate from the internal work queue. Background
// triggers cannot be constructed by a client, even on a trusted transport.
func (a *Agent) control() control.Server {
	return control.Server{
		ReadOnly:   a.readOnly,
		SafeErrors: desktopErrors,
		Handle: func(ctx context.Context, r control.Request) (control.Reply, error) {
			switch r.Op {
			case "status":
				return a.status(ctx)
			case "switch", "resume", "set_pool", "set_probes":
				return nil, a.dispatch(ctx, Request{Op: r.Op, Target: r.Target, Revision: r.Revision, Pool: r.Pool, Settings: r.Settings})
			default:
				return nil, unsupported
			}
		},
	}
}
