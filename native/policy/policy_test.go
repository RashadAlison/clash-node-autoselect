package policy

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
)

func near(t *testing.T, got, want float64) {
	t.Helper()
	if !(math.Abs(got-want) < 1e-8) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func latency(ms int) Result {
	return Measure(map[string][]int{"endpoint": {ms}})
}

func TestMeasure(t *testing.T) {
	values := []int{50, 0, 10}
	r := Measure(map[string][]int{"x": values, "y": {30, 20}})
	if r.Attempts != 5 || r.Successes != 4 || !r.Reachable || !r.OK || r.SuccessRate != .8 || r.MedianMS != 25 || r.P95MS != 50 || r.JitterMS != 40 {
		t.Fatal(r)
	}
	if values[0] != 50 {
		t.Fatal("Measure mutated its input")
	}
	near(t, r.RawScore, 20000+.4*25+.45*50+.15*40)
	near(t, r.Score, r.RawScore)

	var ordered []int
	for n := 1; n <= 41; n++ {
		ordered = append(ordered, n)
		r = Measure(map[string][]int{"x": ordered})
		near(t, r.P95MS, math.Ceil(float64(n)*.95))
		near(t, r.MedianMS, float64(n+1)/2)
	}
	for _, samples := range []map[string][]int{nil, {"x": {}}, {"x": {0, 0, -1}}} {
		if dead := Measure(samples); dead.OK || dead.Reachable || dead.Score != 100000 {
			t.Fatal(dead)
		}
	}
	for _, failed := range [][]int{nil, {0}} {
		v := Measure(map[string][]int{"x": ordered, "y": failed})
		if v.OK || !v.Reachable || v.SuccessRate < .9 {
			t.Fatal("endpoint failure not distinguished from pooled success", v)
		}
	}
}

func TestRecord(t *testing.T) {
	var state State
	put := func(now float64, r Result) Result {
		results := map[string]Result{"a": r}
		Record(&state, results, now, Config{})
		return results["a"]
	}
	near(t, put(100, latency(100)).Score, 100)
	near(t, put(120, latency(300)).Score, 300)
	near(t, put(240, latency(100)).Score, 100+200/math.E)
	failed := Measure(map[string][]int{"x": {1, 1, 1, 0}})
	near(t, put(250, failed).Score, failed.RawScore)
	q := state.Quality["a"]
	if q.OK || q.PeakMS != 5000 || !slices.Equal(q.Outcomes, []int{1, 1, 1, 0}) {
		t.Fatal(q)
	}
	near(t, put(370, latency(1)).Score, 1+4999/math.E)
	for i := range 10 {
		put(400+float64(i), latency(42))
	}
	if len(state.Quality["a"].Outcomes) != 8 {
		t.Fatal("expected last 8 outcomes")
	}
	put(4009, latency(50))
	if len(state.Quality["a"].Outcomes) != 8 {
		t.Fatal("one hour is inclusive")
	}
	near(t, put(7610, latency(10)).Score, 10)
	if len(state.Quality["a"].Outcomes) != 1 {
		t.Fatal("stale window survived")
	}
}

func TestChoose(t *testing.T) {
	var s State
	r := map[string]Result{"a": {OK: true, SuccessRate: 1, Score: 100}, "b": {OK: true, SuccessRate: .9, Score: 80}, "c": {OK: true, SuccessRate: 1, Score: 80, P95MS: 10}}
	check := func(now float64, valid bool, action, reason, target, best string) {
		t.Helper()
		got := Choose("a", r, &s, Config{}, now, valid)
		want := Decision{Action: action, Reason: reason, Target: target, Best: best}
		if got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	check(1000, true, "hold", "waiting for repeated confirmation", "a", "b")
	if s.Pending != "b" || s.Confirmations != 1 {
		t.Fatal(s)
	}
	check(1001, true, "switch", "candidate passed repeated confirmation", "b", "b")
	if s.Pending != "" || s.Confirmations != 0 || s.LastSwitch != 0 {
		t.Fatal(s)
	}
	s.LastSwitch = 1001
	check(2800, true, "hold", "switch cooldown is active", "a", "b")
	check(2801, true, "hold", "waiting for repeated confirmation", "a", "b")
	s.Blacklist = map[string]float64{"b": 2900}
	check(2802, true, "hold", "waiting for repeated confirmation", "a", "c")
	s.Blacklist["c"] = 2900
	check(2803, true, "hold", "current node is best", "a", "a")
	if s.Pending != "" {
		t.Fatal("stale confirmation")
	}
	delete(r, "c")
	r["b"] = Result{OK: true, SuccessRate: 1, Score: 81}
	check(2900, true, "hold", "best candidate improvement is below threshold", "a", "b")
	check(2901, false, "switch", "current node is unhealthy", "b", "b")
	s.LastSwitch = 2901
	r["a"] = latency(0)
	check(2902, true, "switch", "current node is unhealthy", "b", "b")
	r["b"] = latency(0)
	check(2903, true, "hold", "no eligible candidate", "a", "")
}

func TestDegraded(t *testing.T) {
	r := map[string]Result{
		"old": {Reachable: true, OK: true, SuccessRate: .5, Score: 50000},
		"new": {Reachable: true, OK: true, SuccessRate: .7, Score: 30000},
	}
	var s State
	check := func(now float64, action, reason string) {
		t.Helper()
		d := Choose("old", r, &s, Config{}, now, true)
		if d.Action != action || d.Reason != reason || d.Best != "new" {
			t.Fatal(d)
		}
	}
	check(100, "hold", "waiting for repeated confirmation")
	check(101, "switch", "degraded fallback")
	r["old"] = Result{Reachable: true, OK: true, SuccessRate: .49, Score: 51000}
	s.LastSwitch = 101
	check(102, "switch", "degraded fallback")
	check(1901, "switch", "degraded fallback")
	delete(r, "old")
	check(1902, "switch", "degraded fallback")
}

func TestStateJSON(t *testing.T) {
	data := []byte(`{"quality":{"alpha":{"at":1.5,"ok":true,"peak_ms":32,"outcomes":[0,1]}},"history":{"alpha":[{"timestamp":2,"median_ms":4,"raw_score":8,"success_rate":0.6,"global_outage":false}]},"blacklist":{"gamma":13},"isolation":{"gamma":{"level":1,"at":2}},"last_switch":1,"pending_candidate":"alpha","pending_count":2,"standby_cursor":3}`)
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(data, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("state changed during round trip: %s", out)
	}
}

func TestEqualScoresUseP95ThenName(t *testing.T) {
	r := map[string]Result{"b": latency(30), "a": latency(30), "c": latency(30)}
	for range 50 {
		if d := Choose("missing", r, &State{}, Config{}, 100, false); d.Best != "a" {
			t.Fatal("unstable tie", d)
		}
	}
	c := r["c"]
	c.P95MS = 20
	r["c"] = c
	if d := Choose("missing", r, &State{}, Config{}, 100, false); d.Best != "c" {
		t.Fatal("P95 must break a score tie", d)
	}
}
