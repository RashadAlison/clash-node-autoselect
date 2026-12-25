package backend

import (
	"clash-node-autoselect/native/policy"
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countedBackend struct {
	*sim
	inventoryCalls, validations atomic.Int32
}

func (b *countedBackend) Inventory(ctx context.Context) (Inventory, error) {
	b.inventoryCalls.Add(1)
	return b.sim.Inventory(ctx)
}
func (b *countedBackend) Validate(ctx context.Context, node string, reuse, fast bool) string {
	b.validations.Add(1)
	return b.sim.Validate(ctx, node, reuse, fast)
}
func readLine(t *testing.T, a *Agent) (lineReport, reply) {
	t.Helper()
	r, e := a.status(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	h := r["health"].(lineReport)
	if h.Node != r["current"] || h.Reason == "" {
		t.Fatalf("unbound result %#v", h)
	}
	for _, node := range r["nodes"].([]reply) {
		if node["name"] == h.Node {
			return h, node
		}
	}
	t.Fatal("missing current row")
	return h, nil
}
func TestLineSampleAndRequestBudget(t *testing.T) {
	a, sim := makeTest(t)
	b := &countedBackend{sim: sim}
	a.m = b
	now := time.Now().Truncate(time.Second)
	samples := []int{135, 140, 122, 143, 121, 128, 150, 117, 122, 0}
	for k, ms := range samples {
		sim.p["A"].History = append(sim.p["A"].History, struct {
			Time  time.Time
			Delay int
		}{now.Add(-time.Duration(13-k) * time.Second), ms})
	}
	before, _ := os.ReadFile(a.c.State)
	initial, _ := readLine(t, a)
	if initial.State != "unknown" || initial.At != 0 {
		t.Fatal(initial)
	}
	if a.checkLine(t.Context(), b, true, false) != "success" {
		t.Fatal("monitor failed")
	}
	for range 100 {
		h, n := readLine(t, a)
		if h.State != "degraded" || h.At == 0 || n["last_ms"] != 122 || n["last_at"] != now.Unix()-5 || n["at"] != now.Unix()-4 || !slices.Equal(n["samples"].([]int), samples) {
			t.Fatal(h, n)
		}
	}
	if sim.calls.Load() != 0 || b.validations.Load() != 1 || b.inventoryCalls.Load() != 101 || len(sim.writes) > 0 {
		t.Fatal("unexpected extra work", sim.calls.Load(), b.validations.Load(), b.inventoryCalls.Load())
	}
	after, _ := os.ReadFile(a.c.State)
	if !slices.Equal(before, after) {
		t.Fatal("status changed persisted state")
	}
	t.Log("101 status reads: 101 original inventories, 0 additional validations, 0 delay calls, 0 selection writes")
	sim.p["A"].History = nil
	sim.p["B"].History = []struct {
		Time  time.Time
		Delay int
	}{{now, 0}}
	h, n := readLine(t, a)
	if h.State != "normal" || n["last_at"] != int64(0) || n["last_ms"] != 0 {
		t.Fatal(h, n)
	}
	s := mustState(t, a)
	s.History = map[string][]policy.History{"A": {{Timestamp: float64(now.Unix() - 500), MedianMS: 73}}}
	if err := s.save(a.c.State); err != nil {
		t.Fatal(err)
	}
	sim.p["A"].History = []struct {
		Time  time.Time
		Delay int
	}{{now, 0}}
	h, n = readLine(t, a)
	if h.State != "degraded" || n["last_at"] != now.Unix()-500 || n["last_ms"] != 73 || !slices.Equal(n["samples"].([]int), []int{0}) {
		t.Fatal(h, n)
	}
}
func TestLineHealthStates(t *testing.T) {
	var cache lineHealth
	i := Inventory{Current: "A", Choices: map[string]string{"group": "A"}}
	cache.observe(cache.token(), i)
	at := time.Unix(1800000000, 0)
	test := func(result string, confirm bool, want string) {
		t.Helper()
		at = at.Add(time.Second)
		cache.record(cache.token(), at, at, result, confirm)
		if got := cache.report(i, at, 0, true, true); got.State != want || got.At != at.Unix() {
			t.Fatal(result, got)
		}
	}
	test("success", false, "normal")
	if cache.report(i, at, at.Unix()-601, true, true).State != "normal" || cache.report(i, at, at.Unix()-590, true, true).State != "degraded" {
		t.Fatal("sample freshness")
	}
	if cache.report(i, at.Add(46*time.Second), 0, true, true).State != "stale" || cache.report(i, at.Add(-time.Second), 0, true, true).State != "stale" {
		t.Fatal("clock or TTL")
	}
	test("network", false, "checking")
	test("network", false, "checking")
	test("network", true, "down")
	test("network", false, "down")
	test("success", false, "normal")
	for _, v := range []string{"auth", "rate_limit", "upstream", "inconclusive", "not-a-public-error"} {
		test(v, false, "inconclusive")
	}
	test("network", true, "checking")
	if cache.report(i, at, 0, false, true).State != "offline" || cache.report(i, at, 0, true, false).State != "paused" {
		t.Fatal("offline precedence")
	}
	cache.invalidate()
	if r := cache.report(i, at, 0, true, true); r.State != "unknown" || r.At != 0 {
		t.Fatal(r)
	}
}
func TestLineRouteChangeAndRollback(t *testing.T) {
	a, f := makeTest(t)
	readLine(t, a)
	a.checkLine(t.Context(), f, true, false)
	token := a.line.token()
	if e := a.run(t.Context(), request(t, a, "switch", "B")); e != nil {
		t.Fatal(e)
	}
	a.line.record(token, time.Now(), time.Now(), "network", true)
	h, _ := readLine(t, a)
	if h.Node != "B" || h.State != "unknown" {
		t.Fatal(h)
	}
	a.checkLine(t.Context(), f, true, false)
	if h, _ := readLine(t, a); h.State != "normal" {
		t.Fatal(h)
	}
	f.fail["A"] = "network"
	if e := a.run(t.Context(), request(t, a, "switch", "A")); e == nil {
		t.Fatal("expected rollback")
	}
	if h, _ := readLine(t, a); h.State != "unknown" || h.Node != "B" {
		t.Fatal(h)
	}
	a.checkLine(t.Context(), f, true, false)
	f.p["GLOBAL"].Now = "C"
	if h, _ := readLine(t, a); h.State != "unknown" || h.Node != "B" {
		t.Fatal(h)
	}
	f.p["main"].Now = "C"
	if h, _ := readLine(t, a); h.State != "unknown" || h.Node != "C" {
		t.Fatal(h)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	a.checkLine(ctx, f, true, false)
	if h, _ := readLine(t, a); h.State != "unknown" {
		t.Fatal(h)
	}
	a.checkLine(t.Context(), f, true, false)
	a.online = func() bool { return false }
	if h, _ := readLine(t, a); h.State != "offline" {
		t.Fatal(h)
	}
	a.online = func() bool { return true }
	if h, _ := readLine(t, a); h.State != "unknown" {
		t.Fatal(h)
	}
}
func TestLineConcurrentRequests(t *testing.T) {
	a, f := makeTest(t)
	i, _ := a.inventory(t.Context())
	var wg sync.WaitGroup
	for k := range 4 {
		wg.Go(func() {
			for range 100 {
				switch k {
				case 0:
					a.checkLine(t.Context(), f, true, false)
				case 1:
					a.line.transition(true, Inventory{})
					a.line.transition(false, i)
				case 2:
					a.line.observe(a.line.token(), Inventory{Current: i.Current, Choices: maps.Clone(i.Choices)})
				default:
					r := a.control().Respond(t.Context(), []byte(`{"v":1,"op":"status"}`))
					raw, err := json.Marshal(r)
					if err != nil || !json.Valid(raw) || r["ok"] != true {
						t.Error("bad response")
					}
				}
			}
		})
	}
	wg.Wait()
}

func TestHealth(t *testing.T) {
	h := health{standbyEvery: 2 * time.Minute}
	t0 := time.Now()
	for _, status := range []string{"auth", "upstream", "rate_limit", "network", "offline", "network"} {
		if h.next(t0, status, 0).Op != "" {
			t.Fatal(status)
		}
	}
	if h.next(t0, "network", 0).Op != "primary" || h.next(t0, "network", 0).Op != "" {
		t.Fatal("dedup")
	}
	if h.next(t0, "success", 0).Op != "standby" {
		t.Fatal("refresh")
	}
	for range 2 {
		if h.next(t0, "success", 3*time.Second).Op != "" {
			t.Fatal("early slow trigger")
		}
	}
	if h.next(t0, "success", 3*time.Second).Op != "slow" {
		t.Fatal("missing slow trigger")
	}
	if h.next(t0.Add(time.Minute), "success", 0).Op != "" || h.next(t0.Add(2*time.Minute), "success", 0).Op != "standby" {
		t.Fatal("standby interval")
	}
}
