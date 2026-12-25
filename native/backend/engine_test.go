package backend

import (
	"clash-node-autoselect/native/internal/localfile"
	"clash-node-autoselect/native/policy"
	"clash-node-autoselect/native/queue"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func (f *sim) alive(context.Context) error { return nil }

const fixtureSize = 64

func (f *sim) populate(size int) {
	for j := 3; j < size; j++ {
		name := fmt.Sprintf("node-%03d", j)
		f.p[name] = &Proxy{Type: "Trojan"}
		f.delays[name] = 180 + j
		for _, g := range f.c.Groups {
			f.p[g].All = append(f.p[g].All, name)
		}
	}
	f.c.re = regexp.MustCompile("^(?:[ABC]|node-[0-9]+)$")
}

type sim struct {
	c                   Config
	p                   map[string]*Proxy
	mu                  sync.Mutex
	delays              map[string]int
	health              string
	fastFails           bool
	recheck             string
	fail                map[string]string
	writes, clean       []string
	change              func()
	interrupt, started  chan struct{}
	once                sync.Once
	calls, active, peak atomic.Int32
}

func (f *sim) Inventory(ctx context.Context) (Inventory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := map[string]*Proxy{}
	for name, item := range f.p {
		x := *item
		p[name] = &x
	}
	return inventory(f.c, p)
}
func (f *sim) Delay(ctx context.Context, n, provider, endpoint string, timeout int) (int, error) {
	f.calls.Add(1)
	count := f.active.Add(1)
	defer f.active.Add(-1)
	for v := f.peak.Load(); v < count; v = f.peak.Load() {
		if f.peak.CompareAndSwap(v, count) {
			break
		}
	}
	if f.started != nil {
		f.once.Do(func() {
			close(f.started)
			select {
			case <-ctx.Done():
			case <-f.interrupt:
			}
		})
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if f.fastFails && timeout <= f.c.Fast {
		return 0, nil
	}
	return f.delays[n], nil
}
func (f *sim) Select(ctx context.Context, g, n string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.p[g].Now = n
	f.writes = append(f.writes, g)
	if f.change != nil {
		cb := f.change
		f.change = nil
		cb()
	}
	return nil
}
func (f *sim) Validate(_ context.Context, n string, _, _ bool) string {
	if n == "" {
		if f.recheck != "" && f.calls.Load() > 48 {
			return f.recheck
		}
		return f.health
	}
	if f.fail[n] != "" {
		return f.fail[n]
	}
	return "success"
}
func (f *sim) Rule(context.Context, bool) error                  { return nil }
func (f *sim) Cleanup(_ context.Context, old string, _ []string) { f.clean = append(f.clean, old) }
func makeTest(t *testing.T) (*Agent, *sim) {
	t.Helper()
	d := t.TempDir()
	if e := os.WriteFile(d+"/config", []byte(`{"groups":["AI","main","GLOBAL"],"manual_source_group":"main","skip_unpinned_codex_canary":true,"candidate_regex":"^[ABC]$"}`), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := readConfig(d+"/config", desktopDefaults(d))
	if e != nil {
		t.Fatal(e)
	}
	c.Lock = d + "/lock"
	c.State = d + "/state"
	c.Selections = d + "/snapshot"
	c.marker = d + "/maintenance"
	c.gate = d + "/life"
	p := map[string]*Proxy{}
	for _, n := range []string{"A", "B", "C"} {
		p[n] = &Proxy{Type: "Shadowsocks"}
	}
	for _, g := range c.Groups {
		p[g] = &Proxy{Type: "Selector", Now: "A", All: []string{"A", "B", "C", "DIRECT"}}
	}
	p["AI"].All = append(p["AI"].All, "main")
	p["AI"].Now = "main"
	f := &sim{p: p, c: c, delays: map[string]int{"A": 200, "B": 30, "C": 55}, health: "success", fail: map[string]string{}}
	i, _ := f.Inventory(t.Context())
	s := State{Observed: i.Choices, Current: "A", Selected: "A", raw: map[string]json.RawMessage{"unknown": json.RawMessage("123")}}
	if e = s.save(c.State); e != nil {
		t.Fatal(e)
	}
	db := testHistory(t, d)
	q := queue.New(t.Context())
	t.Cleanup(func() { q.Wait() })
	return &Agent{line: &lineHealth{}, c: c, m: f, online: func() bool { return true }, store: db, q: q}, f
}
func mustState(t *testing.T, a *Agent) *State {
	t.Helper()
	s, e := loadState(a.c.State)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func request(t *testing.T, a *Agent, op, target string) Request {
	t.Helper()
	i, e := a.m.Inventory(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	return Request{V: 1, Op: op, Target: target, Revision: revision(i, mustState(t, a), a.c)}
}
func TestManual(t *testing.T) {
	a, f := makeTest(t)
	r := request(t, a, "switch", "B")
	if e := a.run(t.Context(), r); e != nil {
		t.Fatal(e)
	}
	s := mustState(t, a)
	if !slices.Equal(f.writes, []string{"main", "GLOBAL"}) || s.Hold < now()+1750 || s.Observed["AI"] != "main" || s.Current != "B" || len(f.clean) != 0 || string(s.raw["unknown"]) != "123" || len(s.Manual) != 1 {
		t.Fatal("invalid switch")
	}
	if !errors.Is(a.run(t.Context(), r), changed) {
		t.Fatal("stale revision accepted")
	}
	if e := a.run(t.Context(), Request{Op: "full"}); e != nil || len(f.writes) != 2 {
		t.Fatal("hold failed", e)
	}
	if e := a.run(t.Context(), request(t, a, "resume", "")); e != nil || mustState(t, a).Hold != 0 {
		t.Fatal(e)
	}
	events, e := a.store.events()
	if e != nil || len(events) != 1 || events[0].Result != "成功" {
		t.Fatal(e, events)
	}
	for _, p := range []string{a.c.State, a.c.Selections} {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatal(p)
		}
	}
}
func TestInterruptedAndRollback(t *testing.T) {
	for _, mode := range []string{"reject", "external", "disk", "crash", "gate"} {
		t.Run(mode, func(t *testing.T) {
			a, f := makeTest(t)
			r := request(t, a, "switch", "B")
			switch mode {
			case "reject":
				f.fail["B"] = "network"
			case "external":
				f.change = func() { f.p["GLOBAL"].Now = "C" }
			case "disk":
				a.c.Selections = filepath.Join(t.TempDir(), "absent", "snapshot")
			case "gate":
				f.change = func() { _ = os.WriteFile(a.c.gate, nil, 0600) }
			case "crash":
				i, _ := f.Inventory(t.Context())
				if localfile.Persist(a.journal(), transaction{"id", "B", i.Choices, []string{"main"}}, true) != nil {
					t.Fatal()
				}
				f.p["main"].Now = "B"
				if e := a.run(t.Context(), Request{Op: "standby"}); e != nil {
					t.Fatal(e)
				}
			}
			if mode != "crash" && a.run(t.Context(), r) == nil {
				t.Fatal("must fail")
			}
			if f.p["main"].Now != "A" || mode == "external" && f.p["GLOBAL"].Now != "C" || mode != "external" && f.p["GLOBAL"].Now != "A" {
				t.Fatal("rollback lost operator selection")
			}
			if exists(a.journal()) != (mode == "disk") {
				t.Fatal("wrong journal state")
			}
		})
	}
}
func TestRecovery(t *testing.T) {
	for _, mode := range []string{"network", "auth", "invalid", "inconclusive", "upstream", "rate_limit", "offline", "all-down", "rejected", "success"} {
		t.Run(mode, func(t *testing.T) {
			a, f := makeTest(t)
			f.health = mode
			s := mustState(t, a)
			s.Hold = now() + 1800
			_ = s.save(a.c.State)
			if mode == "offline" {
				a.online = func() bool { return false }
			}
			if mode == "all-down" {
				f.health = "network"
				f.delays = nil
			}
			if mode == "rejected" {
				f.health = "network"
				f.fail["B"] = "network"
			}
			err := a.run(t.Context(), Request{Op: "primary"})
			s = mustState(t, a)
			switch mode {
			case "network", "rejected":
				want := "B"
				if mode == "rejected" {
					want = "C"
				}
				if err != nil || s.Current != want || len(f.clean) != 1 || s.Blacklist["A"] < now() || s.Hold > 0 {
					t.Fatal("failover", err)
				}
			default:
				if len(f.writes) > 0 || mode != "all-down" && len(s.Blacklist) > 0 {
					t.Fatal("unsafe change")
				}
			}
		})
	}
}
func TestProposalsAndLink(t *testing.T) {
	a, f := makeTest(t)
	if e := a.run(t.Context(), Request{Op: "full"}); e != nil {
		t.Fatal(e)
	}
	s := mustState(t, a)
	if s.Pending != "B" || len(f.writes) > 0 || f.calls.Load() != 24 {
		t.Fatal(s.Pending, f.calls.Load())
	}
	s.PendingAt -= 40
	_ = s.save(a.c.State)
	if e := a.run(t.Context(), Request{Op: "standby"}); e != nil || f.p["main"].Now != "B" {
		t.Fatal(e)
	}
	f.p["main"].Now = "C"
	if e := a.run(t.Context(), Request{Op: "standby"}); e != nil || f.p["GLOBAL"].Now != "C" || mustState(t, a).Hold < now() {
		t.Fatal(e)
	}
	f.p["main"].Now = "B"
	f.p["GLOBAL"].Now = "A"
	if e := a.run(t.Context(), Request{Op: "standby"}); e != nil || f.p["GLOBAL"].Now != "A" {
		t.Fatal("overwrote simultaneous edit", e)
	}
}
func TestReadOnlyAndOffline(t *testing.T) {
	if _, err := readConfig(filepath.Join(t.TempDir(), "missing"), desktopDefaults(t.TempDir())); !os.IsNotExist(err) {
		t.Fatalf("missing configuration must fail closed: %v", err)
	}
	a, f := makeTest(t)
	ctx := t.Context()
	for _, bad := range []string{"[]", "null", "{", `{"concurrency":0}`, `{"groups":[""]}`, `{"groups":null}`, `{"isolation_minutes":[12,1]}`} {
		p := t.TempDir() + "/config"
		_ = os.WriteFile(p, []byte(bad), 0600)
		if _, e := readConfig(p, desktopDefaults(t.TempDir())); e == nil {
			t.Fatal(bad)
		}
	}
	for _, p := range []string{a.c.marker, a.c.gate} {
		_ = os.WriteFile(p, nil, 0600)
		if a.run(ctx, Request{Op: "full"}) == nil {
			t.Fatal()
		}
		_ = os.Remove(p)
	}
	if a.c.withLock(func() error { return a.run(ctx, Request{Op: "standby"}) }) == nil {
		t.Fatal("lock failed")
	}
	a.readOnly = true
	if a.run(ctx, Request{Op: "standby"}) == nil {
		t.Fatal()
	}
	a.readOnly = false
	_ = os.WriteFile(a.c.State, []byte("broken"), 0600)
	if a.run(ctx, Request{Op: "primary"}) == nil || f.calls.Load() != 0 {
		t.Fatal()
	}
}
func TestEmergencyPreemption(t *testing.T) {
	a, f := makeTest(t)
	f.started = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- a.dispatch(t.Context(), Request{Op: "full"}) }()
	select {
	case <-f.started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe failed to start")
	}
	f.health = "network"
	if e := a.dispatch(t.Context(), Request{Op: "primary"}); e != nil {
		t.Fatal(e)
	}
	if !errors.Is(<-done, context.Canceled) || f.p["main"].Now != "B" || f.peak.Load() > int32(a.c.Parallel) {
		t.Fatal("preemption")
	}
	p := readProbeStatus(t, a)
	if p.Scheduled == 0 || p.Recovery == 0 || p.Scheduled+p.Recovery != int(f.calls.Load()) || p.LastFull != 0 {
		t.Fatal("interrupted probes must be charged without completing a sweep", p)
	}
}
func TestMockController(t *testing.T) {
	a, f := makeTest(t)
	count := atomic.Int32{}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Header.Get("Authorization") != "Bearer demo" {
			http.Error(w, "", 401)
			return
		}
		switch r.URL.Path {
		case "/version":
			ioString(w, `{"version":"fixture"}`)
		case "/proxies":
			_ = json.NewEncoder(w).Encode(map[string]any{"proxies": f.p})
		case "/providers/proxies":
			ioString(w, `{"providers":{}}`)
		case "/proxies/B/delay":
			ioString(w, `{"delay":23}`)
		default:
			http.Error(w, "", 404)
		}
	}))
	defer h.Close()
	c := a.c
	c.Controller = h.URL
	m := newMihomo(c, true)
	defer m.close()
	m.credential = func() (string, error) { return "demo", nil }
	i, e := m.Inventory(t.Context())
	if e != nil || !maps.Equal(i.Choices, mustState(t, a).Observed) {
		t.Fatal(e)
	}
	if _, e = m.Delay(t.Context(), "B", "", "sample", 1000); e == nil || m.Select(t.Context(), "main", "B") == nil || count.Load() != 2 {
		t.Fatal("read-only guard")
	}
	m.readOnly = false
	if ms, e := m.Delay(t.Context(), "B", "", "sample", 1000); ms != 23 || e != nil {
		t.Fatal(ms, e)
	}
	m.credential = func() (string, error) { return "wrong", nil }
	if !errors.Is(m.alive(t.Context()), authFailed) {
		t.Fatal()
	}
	// On restart, keep the previously managed group even when a new
	// subscription introduces other eligible selectors.
	c.Groups, c.Source = nil, ""
	s := mustState(t, a)
	s.Observed = map[string]string{"main": "A"}
	if err := s.save(c.State); err != nil {
		t.Fatal(err)
	}
	auto := newMihomo(c, true)
	defer auto.close()
	auto.credential = func() (string, error) { return "demo", nil }
	if _, err := auto.Inventory(t.Context()); err != nil || auto.routeGroup() != "main" {
		t.Fatal("lost managed group after restart", err)
	}
}
func ioString(w http.ResponseWriter, s string) { _, _ = w.Write([]byte(s)) }
func TestRetention(t *testing.T) {
	a, _ := makeTest(t)
	rows := make([]Event, 2010)
	for i := range rows {
		rows[i] = Event{At: time.Now().Unix() - int64(i), Reason: "sample"}
	}
	if e := a.store.append(rows, policy.Result{}); e != nil {
		t.Fatal(e)
	}
	events, e := a.store.events()
	if e != nil || len(events) != 500 {
		t.Fatal(e, len(events))
	}
}
func TestOutageAfterFourFailedWaves(t *testing.T) {
	for _, mode := range []string{"rollback", "recovered", "auth", "late", "none"} {
		t.Run(mode, func(t *testing.T) {
			a, f := makeTest(t)
			f.populate(fixtureSize)
			a.c = f.c
			f.fastFails = true
			f.health = "network"
			switch mode {
			case "rollback":
				f.fail["B"] = "network"
			case "recovered":
				f.recheck = "success"
			case "auth":
				f.recheck = "auth"
			case "late", "none":
				for n := range f.delays {
					f.delays[n] = 0
				}
				if mode == "late" {
					f.delays["node-063"] = 125
				}
			}
			e := a.run(t.Context(), Request{Op: "primary"})
			t.Log("delay calls", f.calls.Load())
			switch mode {
			case "rollback":
				s := mustState(t, a)
				if e != nil || f.calls.Load() >= 48+fixtureSize*2 || s.Current != "C" || s.Blacklist["B"] <= now() || len(f.clean) != 1 || len(f.writes) != 6 {
					t.Fatal(e, len(f.writes))
				}
			case "late":
				if e != nil || mustState(t, a).Current != "node-063" {
					t.Fatal(e)
				}
			case "none":
				if !errors.Is(e, rejected) || len(f.writes) != 0 {
					t.Fatal(e)
				}
			case "auth":
				if !errors.Is(e, inconclusive) || len(f.writes) > 0 {
					t.Fatal(e)
				}
			case "recovered":
				if e != nil || len(f.writes) > 0 || mustState(t, a).Blacklist["A"] > 0 {
					t.Fatal(e)
				}
			}
		})
	}
}
