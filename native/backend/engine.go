package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/policy"
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

type Request struct {
	V                    int
	Op, Target, Revision string
	Pool                 *control.Pool
	Settings             *control.ProbeSettings
	count                int
	at                   float64
}

var unsupported = errors.New("专用出口或生成核验未通过迁移验收，拒绝写入")

func (a *Agent) run(ctx context.Context, r Request) error {
	if a.readOnly {
		return inconclusive
	}
	if !a.c.supported() {
		return unsupported
	}
	if !a.online() {
		return offline
	}
	if r.Op == "repair" {
		return a.exits(ctx, "repair", false)
	}
	return a.c.withLock(func() (err error) {
		s, e := loadState(a.c.State)
		if e != nil {
			return e
		}
		if e = a.repair(ctx, s); e != nil {
			return e
		}
		i, e := a.inventory(ctx)
		if e != nil {
			return e
		}
		s.prune(i, now())
		if r.Op == "switch" || r.Op == "resume" || r.Op == "set_pool" || r.Op == "set_probes" {
			if revision(i, s, a.c) != r.Revision {
				return changed
			}
			if r.Op == "set_pool" || r.Op == "set_probes" {
				if r.Op == "set_probes" {
					if r.Settings == nil || !r.Settings.Valid() {
						return rejected
					}
					s.ProbeSettings = r.Settings
				} else if e = s.setPool(i, r.Pool); e != nil {
					return e
				}
				live, err := a.check(ctx, i.Choices)
				if err != nil {
					return err
				}
				if live.Revision != i.Revision {
					return changed
				}
				if a.c.blocked() || !a.online() {
					return offline
				}
				if e = s.save(a.c.State); e == nil && r.Op == "set_probes" && a.schedule != nil {
					a.schedule.update(s.settings())
				}
				return e
			}
			if r.Op == "resume" {
				s.clear()
				s.Hold = 0
				s.Observed = i.Choices
				s.Current = i.Current
				s.Linked = true
				return a.saveStable(ctx, i, s, true)
			}
		}
		i.Names = i.filtered(s.scope())
		if len(i.Names) == 0 {
			return emptyCandidates
		}
		i.meter = a.c.meter(s, time.Now())
		defer func() {
			if e := i.meter.finish(); e != nil {
				err = errors.Join(err, e)
			}
		}()
		if r.Op == "switch" {
			if r.Target == i.Current {
				return changed
			}
			return a.apply(ctx, i, s, r.Target, "手动切换", "用户确认", false, false)
		}
		if r.Op != "standby" && r.Op != "full" {
			return a.recover(ctx, i, s, r)
		}
		if r.Op == "full" && a.c.EnforceRule {
			if e = a.m.Rule(ctx, true); e != nil {
				return e
			}
		}
		if a.c.PreventDirect && i.Choices["GLOBAL"] == "DIRECT" && i.Current != "DIRECT" && slices.Contains(i.Names, i.Current) {
			return a.apply(ctx, i, s, i.Current, "线路保护", "GLOBAL 防直连", false, false)
		}
		edited := a.observe(s, i)
		if a.c.Source != "" && s.Link != nil && maps.Equal(s.Link, i.Choices) && a.c.Mode == "linked" {
			dest := i.Choices[a.c.Source]
			s.Link = nil
			for _, g := range i.Groups {
				if g != a.c.Source && i.Choices[g] != dest && !slices.Contains(i.Groups, i.Choices[g]) && slices.Contains(i.Names, dest) {
					e = a.apply(ctx, i, s, dest, "主组联动", "手选主组", false, false)
					if errors.Is(e, rejected) || errors.Is(e, inconclusive) {
						return a.saveStable(ctx, i, s, true)
					}
					return e
				}
			}
		}
		if edited {
			if e = a.saveStable(ctx, i, s, true); e != nil {
				return e
			}
		}
		if i.meter.left() == 0 {
			return i.meter.err
		}
		if r.Op == "standby" {
			return a.standby(ctx, i, s, !edited)
		}
		if s.Hold > now() {
			if a.checkLine(ctx, a.m, true, false) == "network" {
				return a.recover(ctx, i, s, Request{Op: "primary"})
			}
			return nil
		}
		if status := a.validated(ctx, "", false, false); status != "success" {
			if status == "network" {
				return a.recover(ctx, i, s, Request{Op: "primary"})
			}
			return inconclusive
		}
		for _, g := range i.Groups {
			if leaf(i.Proxies, g) != i.Current && slices.Contains(i.Names, i.Current) {
				cost := 2 * len(a.c.URLs)
				if cost > i.meter.left() {
					return nil
				}
				if e := i.meter.reserve(cost, false); e != nil {
					return e
				}
				return a.apply(ctx, i, s, i.Current, "定时优选", "保护期结束后恢复联动", false, false)
			}
		}
		return a.full(ctx, i, s, false)
	})
}

func (a *Agent) saveStable(ctx context.Context, i Inventory, s *State, snapshot bool) error {
	live, e := a.check(ctx, i.Choices)
	if e != nil {
		return e
	}
	if snapshot {
		if e = a.snapshot(live); e != nil {
			return e
		}
	}
	if !a.online() || a.c.blocked() {
		return offline
	}
	return s.save(a.c.State)
}
func (a *Agent) observe(s *State, i Inventory) bool {
	prev := s.Observed
	changes := 0
	for g, v := range i.Choices {
		if prev != nil && prev[g] != v || prev == nil && s.Selected != "" && v != s.Selected || prev == nil && s.Selected == "" && v != i.Current {
			changes++
		}
	}
	if changes > 0 {
		s.clear()
		s.Hold = now() + a.c.Protect*60
		if changes == 1 && prev != nil && a.c.Source != "" && prev[a.c.Source] != i.Choices[a.c.Source] {
			s.Link = maps.Clone(i.Choices)
		}
	} else if a.c.Source != "" && !s.Linked && s.Hold > now() && s.Selected != i.Choices[a.c.Source] {
		legacy := true
		for g, v := range i.Choices {
			if g != a.c.Source && v != s.Selected {
				legacy = false
			}
		}
		if legacy {
			s.Link = maps.Clone(i.Choices)
		}
	}
	s.Linked = true
	s.Observed = i.Choices
	return changes > 0
}
func provider(n string, p *Proxy) string {
	if p.Provider != "" {
		return p.Provider
	}
	if v, _, ok := strings.Cut(n, " · "); ok {
		return v
	}
	return ""
}
func (a *Agent) standby(ctx context.Context, i Inventory, s *State, confirm bool) error {
	cfg, t := a.c.policy(), now()
	limit := i.meter.left() / len(a.c.URLs)
	if limit == 0 {
		return nil
	}
	ranked := policy.Rank(i.Current, i.Names, &s.State, cfg, t)
	ranked = slices.DeleteFunc(ranked, func(n string) bool { return s.Sampling.Deferred(n, int64(t)) })
	pool := policy.Standby(ranked, &s.State, cfg, t, func(n string) string { return provider(n, i.Proxies[n]) })
	pool = pool[:min(len(pool), limit)]
	p := s.Pending
	if len(pool) > 0 && slices.Contains(ranked, p) && !slices.Contains(pool, p) {
		pool[len(pool)-1] = p
	}
	if len(pool) == 0 {
		return nil
	}
	confirm = confirm && p != "" && t-s.PendingAt >= 30 && len(pool)+4 <= limit
	cost := len(pool)
	if confirm {
		cost += 4
	}
	if e := i.meter.reserve(cost*len(a.c.URLs), true); e != nil {
		return e
	}
	r, e := a.short(ctx, i, s, pool, 1)
	if e != nil {
		return e
	}
	s.Sampling.Record(r, int64(now()))
	s.PoolAt = now()
	s.Pool = []string{}
	for _, n := range pool {
		if a.eligible(r[n]) {
			s.Pool = append(s.Pool, n)
		}
	}
	if confirm {
		if t-s.PendingAt > cfg.FreshFor || s.Hold > t || s.Current != i.Current || p == i.Current || !a.eligible(r[p]) || !slices.Contains(i.Names, i.Current) {
			s.clear()
		} else {
			check, e := a.short(ctx, i, s, []string{p, i.Current}, 2)
			if e != nil {
				return e
			}
			if !a.eligible(check[p]) || !a.eligible(check[i.Current]) || check[p].RawScore >= check[i.Current].RawScore*(1-a.c.Gain) {
				s.clear()
			} else {
				d := policy.Choose(i.Current, check, &s.State, cfg, t, true)
				if d.Action == "switch" && d.Target == p {
					return a.apply(ctx, i, s, p, "复测优选", "再次确认达到改善阈值", true, false)
				}
			}
		}
	}
	return a.saveStable(ctx, i, s, false)
}
func sorted(names []string, r map[string]policy.Result) []string {
	ordered := slices.Clone(names)
	slices.SortFunc(ordered, func(x, y string) int {
		return cmp.Or(cmp.Compare(r[x].Score, r[y].Score), cmp.Compare(r[x].P95MS, r[y].P95MS), cmp.Compare(x, y))
	})
	return ordered
}
func (a *Agent) full(ctx context.Context, i Inventory, s *State, hard bool) error {
	names, sweep := i.Names, false
	if !hard {
		names, sweep = a.c.plan(i, s, time.Now().Unix())
		if len(names) == 0 {
			return nil
		}
		if e := i.meter.reserve(a.c.roundCost(len(names)), false); e != nil {
			return e
		}
	}
	samples := Samples{}
	repeated := map[string]bool{}
	// A confirmed outage can end after a fully retested batch. Cap the
	// extra work at one shortlist even if every early candidate fails.
	stillDown := func() (bool, error) {
		if _, e := a.check(ctx, i.Choices); e != nil {
			return false, e
		}
		switch a.validated(ctx, "", false, true) {
		case "success":
			delete(s.Blacklist, i.Current)
			delete(s.Isolation, i.Current)
			return false, a.saveStable(ctx, i, s, false)
		case "network":
			return true, nil
		}
		return false, inconclusive
	}
	last := time.Now()
	for part := range slices.Chunk(names, 9) {
		if e := a.probe(ctx, i, part, a.c.First, min(a.c.ProbeTimeout, 3000), samples); e != nil {
			return e
		}
		if hard && len(repeated) < a.c.Shortlist {
			stage := map[string]policy.Result{}
			var picks []string
			for _, n := range part {
				r := policy.Measure(samples[n])
				if n != i.Current && s.Blacklist[n] <= now() && a.eligible(r) {
					stage[n] = r
					picks = append(picks, n)
				}
			}
			picks = sorted(picks, stage)[:min(len(picks), a.c.Wave, a.c.Shortlist-len(repeated))]
			if len(picks) > 0 {
				if e := a.probe(ctx, i, picks, a.c.Second, a.c.ProbeTimeout, samples); e != nil {
					return e
				}
				verified := map[string]policy.Result{}
				for _, n := range picks {
					repeated[n] = true
					verified[n] = policy.Measure(samples[n])
				}
				for _, n := range sorted(picks, verified) {
					if !a.eligible(verified[n]) {
						continue
					}
					if down, e := stillDown(); e != nil || !down {
						return e
					}
					// Only completed measurements belong to this partial round.
					before := s.Quality
					s.Quality = maps.Clone(before)
					for name, q := range s.Quality {
						q.Outcomes = slices.Clone(q.Outcomes)
						s.Quality[name] = q
					}
					policy.Record(&s.State, verified, now(), a.c.policy())
					e := a.apply(ctx, i, s, n, "自动恢复", "故障持续，分批复测通过", true, true)
					if e == nil {
						_ = a.store.append(nil, verified)
						return nil
					}
					s.Quality = before
					if !errors.Is(e, rejected) {
						return e
					}
					if !a.online() {
						return offline
					}
					policy.Isolate(&s.State, n, "network", now(), a.c.policy())
				}
			}
		}
		if !hard && time.Since(last) > 10*time.Second {
			if _, e := a.check(ctx, i.Choices); e != nil {
				return e
			}
			if a.checkLine(ctx, a.m, true, false) == "network" {
				return a.recover(ctx, i, s, Request{Op: "primary"})
			}
			last = time.Now()
		}
	}
	all := samples.results()
	candidates := sorted(names, all)[:min(a.c.Shortlist, len(names))]
	if slices.Contains(names, i.Current) && !slices.Contains(candidates, i.Current) {
		candidates = append(candidates, i.Current)
	}
	remaining := slices.DeleteFunc(slices.Clone(candidates), func(n string) bool { return repeated[n] })
	if e := a.probe(ctx, i, remaining, a.c.Second, a.c.ProbeTimeout, samples); e != nil {
		return e
	}
	combined := samples.results()
	r := map[string]policy.Result{}
	for _, n := range candidates {
		r[n] = combined[n]
	}
	cfg, t := a.c.policy(), now()
	if !hard {
		s.Sampling.Record(combined, int64(t))
		if sweep {
			s.Sampling.LastFull = int64(t)
		}
	}
	policy.HistoryUpdatePool(&s.State, r, i.available, t, cfg, all)
	maps.Copy(combined, r)
	policy.Record(&s.State, combined, t, cfg)
	for _, n := range candidates {
		r[n] = combined[n]
	}
	d := policy.Choose(i.Current, r, &s.State, cfg, t, !hard)
	s.Current = i.Current
	s.LastRun = t
	s.PendingAt = 0
	if s.Pending != "" {
		s.PendingAt = t
	}
	s.Decision = map[string]any{"action": d.Action, "target": d.Target, "reason": d.Reason}
	if _, e := a.check(ctx, i.Choices); e != nil {
		return e
	}
	_ = a.store.append(nil, combined)
	if d.Action == "switch" {
		order := sorted(candidates, r)
		if k := slices.Index(order, d.Target); k > 0 {
			copy(order[1:k+1], order[:k])
			order[0] = d.Target
		}
		for _, n := range order {
			if n == i.Current || !r[n].OK || s.Blacklist[n] > now() {
				continue
			}
			if !hard && a.eligible(r[i.Current]) && n != d.Target && (!a.eligible(r[n]) || r[n].Score > r[i.Current].Score*(1-a.c.Gain)) {
				continue
			}
			kind := "定时优选"
			if hard {
				if down, e := stillDown(); e != nil || !down {
					return e
				}
				kind = "自动恢复"
			}
			e := a.apply(ctx, i, s, n, kind, d.Reason, true, hard)
			if !errors.Is(e, rejected) {
				return e
			}
			if !a.online() {
				return offline
			}
			policy.Isolate(&s.State, n, "network", now(), cfg)
		}
	}
	if e := a.saveStable(ctx, i, s, false); e != nil {
		return e
	}
	if hard {
		return rejected
	}
	return nil
}
func (a *Agent) recover(ctx context.Context, i Inventory, s *State, r Request) error {
	i.meter.active = &i.meter.used.Recovery
	if !slices.Contains([]string{"primary", "stream", "slow", "chatgpt", "manual"}, r.Op) {
		return inconclusive
	}
	t := now()
	if r.at > 0 && (t-r.at > 300 || t < r.at) {
		return inconclusive
	}
	target := ""
	if r.Op == "stream" {
		target = i.Current
	}
	result := a.validated(ctx, target, r.Op == "stream", true)
	soft := result == "success" && (r.Op == "slow" || r.Op == "stream")
	if result != "network" && !soft {
		if result == "success" {
			return nil
		}
		return inconclusive
	}
	if _, e := a.check(ctx, i.Choices); e != nil {
		return e
	}
	if soft && (r.count < 3 || !maps.Equal(i.Choices, s.Observed) || s.Hold > t || t-max(s.LastSwitch, s.LastSoft) < 300 || t-r.at > 45) {
		return nil
	}
	cfg := a.c.policy()
	a.observe(s, i)
	if soft {
		s.LastSoft = t
	} else {
		policy.Isolate(&s.State, i.Current, "network", t, cfg)
	}
	ranked := policy.Rank(i.Current, i.Names, &s.State, cfg, t)
	end := min(len(ranked), max(a.c.Wave, 12))
	started := time.Now()
	for batch := range slices.Chunk(ranked[:end], a.c.Wave) {
		if time.Since(started) > 35*time.Second {
			break
		}
		measured, e := a.short(ctx, i, s, batch, 2)
		if e != nil {
			return e
		}
		if _, e = a.check(ctx, i.Choices); e != nil {
			return e
		}
		var limit float64
		if soft && r.Op == "slow" && slices.Contains(i.Names, i.Current) {
			check, e := a.short(ctx, i, s, []string{i.Current}, 2)
			if e != nil {
				return e
			}
			if a.eligible(check[i.Current]) {
				limit = check[i.Current].RawScore * (1 - a.c.Gain)
			}
		}
		for _, n := range sorted(batch, measured) {
			if !a.eligible(measured[n]) || limit > 0 && measured[n].RawScore >= limit {
				continue
			}
			e = a.apply(ctx, i, s, n, "自动恢复", r.Op, true, !soft)
			if !errors.Is(e, rejected) {
				return e
			}
			if !a.online() {
				return offline
			}
			policy.Isolate(&s.State, n, "network", now(), cfg)
			if soft {
				break
			}
		}
		if soft {
			break
		}
	}
	if !soft && (t-s.LastFull >= min(120, float64(a.c.FullCooldown*60)) || t < s.LastFull) {
		s.LastFull = t
		if e := a.saveStable(ctx, i, s, false); e != nil {
			return e
		}
		return a.full(ctx, i, s, true)
	}
	if e := a.saveStable(ctx, i, s, false); e != nil {
		return e
	}
	if !soft {
		return rejected
	}
	return nil
}
func (s *State) prune(i Inventory, t float64) {
	s.Sampling.Prune(i.available, int64(t))
	live := map[string]bool{i.Current: true}
	for _, v := range i.Names {
		live[v] = true
	}
	for n, v := range s.Quality {
		if !live[n] || v.At < t-86400 {
			delete(s.Quality, n)
		}
	}
	for n, v := range s.Isolation {
		if !live[n] || v.At < t-86400 {
			delete(s.Isolation, n)
		}
	}
	for n, v := range s.Blacklist {
		if v <= t {
			delete(s.Blacklist, n)
		}
	}
	for n, rows := range s.History {
		rows = slices.DeleteFunc(rows, func(h policy.History) bool { return h.Timestamp < t-14*86400 })
		if len(rows) == 0 {
			delete(s.History, n)
		} else {
			s.History[n] = rows
		}
	}
}
