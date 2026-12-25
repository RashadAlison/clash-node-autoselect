package backend

import (
	"clash-node-autoselect/native/pool"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (a *Agent) validated(ctx context.Context, target string, reuse, fast bool) string {
	var value string
	if target == "" && !reuse {
		// Fast, untargeted calls here are rechecks during recovery. The
		// optional generation canary is independent of transport health.
		value = a.checkLine(ctx, a.m, fast, fast)
	} else {
		value = a.m.Validate(ctx, target, reuse, fast)
	}
	if m, ok := a.m.(*Mihomo); ok && value == "success" {
		return m.generation(ctx, fast)
	}
	return value
}
func traceIP(raw string) string {
	fields := map[string]string{}
	for line := range strings.SplitSeq(raw, "\n") {
		key, v, ok := strings.Cut(line, "=")
		if ok {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(v)
		}
	}
	if !slices.Contains([]string{"", "US", "SG", "JP", "TW"}, strings.ToUpper(fields["loc"])) {
		return ""
	}
	ip, e := netip.ParseAddr(fields["ip"])
	if e != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return ""
	}
	if ip.Is4() {
		for _, cidr := range []string{"100.64.0.0/10", "0.0.0.0/8", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "198.18.0.0/15", "240.0.0.0/4"} {
			if netip.MustParsePrefix(cidr).Contains(ip) {
				return ""
			}
		}
	}
	return ip.String()
}
func (m *Mihomo) exitStatus(ctx context.Context, listener string) (pool.Status, error) {
	var fail pool.Status
	u, allowed := m.c.listener(listener)
	if m.readOnly || !allowed {
		return fail, inconclusive
	}
	tr := m.proxy.Transport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(u)
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: time.Duration(m.c.ValidationTimeout) * time.Second, CheckRedirect: redir}
	fetch := func(addr string) (int, string) {
		req, e := http.NewRequestWithContext(ctx, "GET", addr, nil)
		if e != nil || req.URL.Scheme != "https" || req.URL.User != nil {
			return -1, ""
		}
		resp, e := client.Do(req)
		if e != nil {
			return 0, ""
		}
		defer resp.Body.Close()
		b, e := io.ReadAll(io.LimitReader(resp.Body, 16384))
		if e != nil {
			return 0, ""
		}
		return resp.StatusCode, string(b)
	}
	for _, ch := range m.c.ExitChecks {
		code, _ := fetch(ch.URL)
		if !slices.Contains(ch.Statuses, code) {
			if code == 0 {
				return fail, ctx.Err()
			}
			return fail, inconclusive
		}
	}
	code, b := fetch(m.c.ExitIP)
	if code != 200 {
		return fail, inconclusive
	}
	ip := traceIP(b)
	if ip == "" {
		return fail, nil
	}
	ok, e := m.gemini(ctx, listener)
	if e != nil || !ok {
		return fail, e
	}
	return pool.Status{Healthy: true, IP: ip}, nil
}
func (a *Agent) exits(ctx context.Context, op string, ack bool) error {
	if len(a.c.Exits) == 0 {
		if op == "check-exits" || op == "repair" {
			return nil
		}
		return unsupported
	}
	m, ok := a.m.(*Mihomo)
	if !ok || !a.c.supported() || a.readOnly || !a.online() {
		return unsupported
	}
	if op == "assign-exits" && !ack {
		return pool.ErrAcknowledgement
	}
	ctx, cancel := context.WithTimeout(ctx, 240*time.Second)
	defer cancel()
	return a.c.withLock(func() error {
		state, e := loadState(a.c.State)
		if e != nil {
			return e
		}
		if exists(a.journal()) {
			return pendingRestore
		}
		i, e := m.Inventory(ctx)
		if e != nil {
			return e
		}
		cfg := a.c
		cfg.Groups = nil
		cfg.URLs = a.c.ExitURLs
		cfg.re, e = regexp.Compile("(?i)" + cfg.ExitRegex)
		cfg.exclude = nil
		if e != nil {
			return unsupported
		}
		var slots []pool.Slot
		listeners := map[string]string{}
		for _, slot := range cfg.Exits {
			p := i.Proxies[slot.Group]
			if p == nil || p.Type != "Selector" || p.Now == "" || slices.Contains(cfg.Groups, slot.Group) {
				return changed
			}
			u, _ := url.Parse(slot.Listener)
			port, _ := strconv.Atoi(u.Port())
			slots = append(slots, pool.Slot{Group: slot.Group, Listener: port, Current: p.Now})
			cfg.Groups = append(cfg.Groups, slot.Group)
			listeners[slot.Group] = slot.Listener
		}
		initial := map[string]pool.Status{}
		if op == "check-exits" || op == "repair" {
			var mu sync.Mutex
			var wg sync.WaitGroup
			slotsLimit := make(chan struct{}, min(4, cfg.Parallel))
			var fail error
			for _, slot := range slots {
				slotsLimit <- struct{}{}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-slotsLimit }()
					var status pool.Status
					var err error
					for range 2 {
						status, err = m.exitStatus(ctx, listeners[slot.Group])
						if err != nil || status.Healthy {
							break
						}
					}
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						fail = err
					}
					initial[slot.Group] = status
				}()
			}
			wg.Wait()
			if fail != nil {
				return fail
			}
			healthy := true
			for _, v := range initial {
				healthy = healthy && v.Healthy
			}
			if healthy {
				return nil
			}
			if op == "check-exits" {
				return rejected
			}
		}
		inventory, e := selectorInventory(cfg, i.Proxies, false)
		if e != nil {
			return e
		}
		agent := *a
		agent.c = cfg
		samples := Samples{}
		if e = agent.probe(ctx, inventory, inventory.Names, 1, cfg.ProbeTimeout, samples); e != nil {
			return e
		}
		statuses := samples.results()
		ordered := sorted(inventory.Names, statuses)
		ordered = slices.DeleteFunc(ordered, func(n string) bool { return !a.eligible(statuses[n]) })
		ordered = ordered[:min(len(ordered), cfg.ExitLimit)]
		if op == "preview-exits" {
			b, _ := json.Marshal(reply{"candidates": ordered, "verified": false})
			fmt.Println(string(b))
			return nil
		}
		if op != "repair" && op != "assign-exits" {
			return unsupported
		}
		current := func(ctx context.Context, s pool.Slot) (string, error) {
			var p Proxy
			if e := m.call(ctx, "GET", "/proxies/"+url.PathEscape(s.Group), nil, &p); e != nil {
				return "", e
			}
			if p.Type != "Selector" {
				return "", changed
			}
			return p.Now, nil
		}
		originals := map[string]string{}
		for _, s := range slots {
			originals[s.Group] = s.Current
		}
		touched := false
		hooks := pool.Hooks{Current: current, Select: func(call context.Context, s pool.Slot, n string) error {
			if cfg.blocked() && n != originals[s.Group] {
				return changed
			}
			v, err := current(call, s)
			if err != nil {
				return err
			}
			if v != s.Current {
				return pool.ErrConflict
			}
			touched = true
			return m.Select(call, s.Group, n)
		}, Test: func(call context.Context, s pool.Slot) (pool.Status, error) {
			if v, ok := initial[s.Group]; ok {
				delete(initial, s.Group)
				return v, nil
			}
			return m.exitStatus(call, listeners[s.Group])
		}, Clean: func(call context.Context, s pool.Slot) error {
			conns, e := m.connections(call)
			if e != nil {
				return e
			}
			for _, v := range conns {
				if v.ID != "" && slices.Contains(v.Chains, s.Group) {
					if e = m.call(call, "DELETE", "/connections/"+url.PathEscape(v.ID), nil, nil); e != nil {
						return e
					}
				}
			}
			return nil
		}, Persist: func(call context.Context, changes []pool.Change) error {
			live, e := a.check(call, i.Choices)
			if e != nil {
				return e
			}
			actual := map[string]string{}
			for _, v := range changes {
				if live.Proxies[v.Group] == nil || live.Proxies[v.Group].Now != v.After {
					return changed
				}
				actual[v.Group] = v.After
			}
			if e = a.snapshot(live); e != nil {
				return e
			}
			state.raw = maps.Clone(state.raw)
			state.raw["exit_pool_nodes"], _ = json.Marshal(actual)
			state.raw["exit_pool_verified_at"], _ = json.Marshal(now())
			delete(state.raw, "exit_pool_rollback_incomplete")
			return state.save(a.c.State)
		}}
		_, e = pool.Run(ctx, slots, ordered, op == "repair", ack, hooks)
		if e != nil && touched {
			guard, stop := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
			defer stop()
			live, err := m.Inventory(guard)
			if err != nil || a.snapshot(live) != nil {
				return pendingRestore
			}
			found := map[string]string{}
			for g := range originals {
				if p := live.Proxies[g]; p != nil {
					found[g] = p.Now
				}
			}
			if !maps.Equal(found, originals) {
				state.raw["exit_pool_nodes"], _ = json.Marshal(found)
				state.raw["exit_pool_rollback_incomplete"] = json.RawMessage("true")
				_ = state.save(a.c.State)
				return pendingRestore
			}
		}
		if e != nil {
			return errors.New("专用出口事务未完成")
		}
		return nil
	})
}
