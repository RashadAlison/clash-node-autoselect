package backend

import (
	"clash-node-autoselect/native/internal/localfile"
	"clash-node-autoselect/native/policy"
	"clash-node-autoselect/native/queue"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"time"
)

var offline = errors.New("物理网络不可用")
var changed = errors.New("策略或保护状态已变化，请刷新")
var rejected = errors.New("目标未通过预检或出口核验")
var inconclusive = errors.New("验证证据不足，停止切换")
var pendingRestore = errors.New("回退未完成，暂停选点")

type Agent struct {
	line     *lineHealth
	c        Config
	m        Backend
	online   func() bool
	store    history
	q        *queue.Queue
	schedule *probeSchedule
	readOnly bool
	preview  bool // A new, read-only desktop can preview inventory before a state file exists.
}
type transaction struct {
	ID, Target string
	Original   map[string]string
	Touched    []string
}

func (a *Agent) journal() string { return a.c.State + ".transition" }
func (a *Agent) check(ctx context.Context, want map[string]string) (Inventory, error) {
	if e := ctx.Err(); e != nil {
		return Inventory{}, e
	}
	if a.c.blocked() || !a.online() {
		return Inventory{}, offline
	}
	i, e := a.m.Inventory(ctx)
	if e != nil {
		return i, e
	}
	if !maps.Equal(i.Choices, want) {
		return i, changed
	}
	return i, nil
}
func (a *Agent) snapshot(i Inventory) error {
	saved := map[string]string{}
	for g, p := range i.Proxies {
		if p == nil || p.Type != "Selector" {
			continue
		}
		if g == "" || p.Now == "" || !slices.Contains(p.All, p.Now) {
			return errors.New("快照含无效选择")
		}
		saved[g] = p.Now
	}
	if len(saved) == 0 {
		return errors.New("不能保存空快照")
	}
	if e := localfile.Persist(a.c.Selections, saved, true); e != nil {
		return e
	}
	raw, e := localfile.Read(a.c.Selections, 4<<20)
	var check map[string]string
	if e != nil || json.Unmarshal(raw, &check) != nil || !maps.Equal(check, saved) {
		return errors.New("选择快照读回失败")
	}
	return nil
}
func (a *Agent) restore(ctx context.Context, t transaction) error {
	for k := len(t.Touched) - 1; k >= 0; k-- {
		g := t.Touched[k]
		i, e := a.m.Inventory(ctx)
		if e != nil {
			return pendingRestore
		}
		if !slices.Contains(i.Groups, g) || t.Original[g] == "" {
			return pendingRestore
		}
		if i.Choices[g] != t.Target {
			continue
		}
		if !slices.Contains(i.Proxies[g].All, t.Original[g]) || a.m.Select(ctx, g, t.Original[g]) != nil {
			return pendingRestore
		}
	}
	i, e := a.m.Inventory(ctx)
	if e != nil {
		return pendingRestore
	}
	for _, g := range t.Touched {
		if i.Choices[g] == "" || i.Choices[g] == t.Target && t.Original[g] != t.Target {
			return pendingRestore
		}
	}
	if a.snapshot(i) != nil {
		return pendingRestore
	}
	return os.Remove(a.journal())
}
func (a *Agent) repair(ctx context.Context, s *State) error {
	raw, e := localfile.Read(a.journal(), 1<<20)
	if os.IsNotExist(e) {
		return nil
	}
	var t transaction
	if e != nil || json.Unmarshal(raw, &t) != nil || t.ID == "" || t.Target == "" {
		return pendingRestore
	}
	groups := a.c.Groups
	if len(groups) == 0 {
		i, err := a.m.Inventory(ctx)
		if err != nil {
			return pendingRestore
		}
		groups = i.Groups
	}
	if len(t.Original) != len(groups) {
		return pendingRestore
	}
	for _, g := range groups {
		if t.Original[g] == "" {
			return pendingRestore
		}
	}
	if s.Commit == t.ID {
		return os.Remove(a.journal())
	}
	return queue.WithCommit(ctx, func(guard context.Context) error {
		a.line.transition(true, Inventory{})
		defer a.line.transition(false, Inventory{})
		return a.restore(guard, t)
	})
}
func (s *State) clear() { s.Pending = ""; s.Confirmations = 0; s.PendingAt = 0; s.Link = nil }
func revision(i Inventory, s *State, c Config) string {
	return hash([]any{i.Revision, s.Hold, c.Mode, c.Protect, s.LastSwitch, s.scope(), s.settings()})
}
func (a *Agent) eligible(r policy.Result) bool { return r.OK && r.SuccessRate >= a.c.Minimum }
func (a *Agent) short(ctx context.Context, i Inventory, s *State, names []string, repeats int) (map[string]policy.Result, error) {
	sample := Samples{}
	if e := a.probe(ctx, i, names, repeats, min(a.c.Fast, a.c.ProbeTimeout), sample); e != nil {
		return nil, e
	}
	r := sample.results()
	policy.Record(&s.State, r, now(), a.c.policy())
	return r, nil
}
func (a *Agent) apply(ctx context.Context, i Inventory, s *State, target, kind, reason string, prechecked, hard bool) (err error) {
	if a.readOnly || !slices.Contains(i.Names, target) || s.Blacklist[target] > now() {
		return rejected
	}
	manual := kind == "手动切换" || kind == "主组联动"
	event := Event{time.Now().Unix(), i.Current, target, kind, reason, "未执行"}
	defer func() { _ = a.store.append([]Event{event}, nil) }()
	if !prechecked {
		if manual && i.meter != nil {
			i.meter.active = &i.meter.used.Manual
		}
		r, e := a.short(ctx, i, s, []string{target}, 2)
		if e != nil {
			return e
		}
		if !a.eligible(r[target]) {
			return rejected
		}
	}
	if e := a.m.Rule(ctx, false); e != nil {
		return e
	}
	return queue.WithCommit(ctx, func(guard context.Context) (failure error) {
		a.line.transition(true, Inventory{})
		defer func() {
			var route Inventory
			if failure == nil {
				route = Inventory{Current: s.Current, Choices: s.Observed}
			}
			a.line.transition(false, route)
		}()
		t := transaction{ID: hash([]any{time.Now().UnixNano(), i.Revision, target}), Original: i.Choices, Target: target}
		wanted := maps.Clone(i.Choices)
		defer func() {
			if failure == nil || len(t.Touched) == 0 {
				return
			}
			event.Result = "已回退"
			recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer cancel()
			if a.restore(recovery, t) != nil {
				failure = pendingRestore
				event.Result = "回退待处理"
			}
		}()
		for _, g := range i.Groups {
			if wanted[g] == target || slices.Contains(i.Groups, wanted[g]) {
				continue
			}
			current, e := a.check(guard, wanted)
			if e != nil {
				return e
			}
			if !current.permits(target, s.scope()) {
				return changed
			}
			next := t
			next.Touched = append(slices.Clone(t.Touched), g)
			if e = localfile.Persist(a.journal(), next, true); e != nil {
				return e
			}
			current, e = a.check(guard, wanted)
			if e != nil || !current.permits(target, s.scope()) {
				if len(t.Touched) == 0 {
					_ = os.Remove(a.journal())
				}
				return errors.Join(changed, e)
			}
			t = next
			if e = a.m.Select(guard, g, target); e != nil {
				return e
			}
			wanted[g] = target
		}
		if len(t.Touched) == 0 {
			return changed
		}
		selected, e := a.check(guard, wanted)
		if e != nil {
			return e
		}
		for _, g := range i.Groups {
			if leaf(selected.Proxies, g) != target {
				return changed
			}
		}
		validate := a.validated
		if manual {
			validate = a.m.Validate
		}
		switch validate(guard, target, !manual, true) {
		case "success":
		case "network":
			if guard.Err() != nil || !a.online() {
				return inconclusive
			}
			return rejected
		default:
			return inconclusive
		}
		selected, e = a.check(guard, wanted)
		if e != nil {
			return e
		}
		if !selected.permits(target, s.scope()) {
			return changed
		}
		if e = a.snapshot(selected); e != nil {
			return e
		}
		if _, e = a.check(guard, wanted); e != nil {
			return e
		}
		after := *s
		after.raw = maps.Clone(s.raw)
		after.Commit = t.ID
		after.clear()
		after.Observed = wanted
		after.Selected = target
		after.Current = target
		after.Linked = true
		after.LastSwitch = now()
		after.Hold = 0
		after.Decision = map[string]any{"action": "switch", "target": target, "reason": reason}
		if manual {
			after.Hold = after.LastSwitch + 60*a.c.Protect
		}
		if kind == "手动切换" {
			rows := append(slices.Clone(after.Manual), manualEvent{after.LastSwitch, i.Current, target})
			rows = slices.DeleteFunc(rows, func(r manualEvent) bool { return r.At < after.LastSwitch-604800 })
			after.Manual = rows[max(0, len(rows)-200):]
		}
		if e = after.save(a.c.State); e != nil {
			return e
		}
		*s = after
		event.Result = "成功"
		_ = os.Remove(a.journal())
		if hard && i.Current != "" && i.Current != "DIRECT" && i.Current != target {
			a.m.Cleanup(guard, i.Current, i.Groups)
		}
		return nil
	})
}
