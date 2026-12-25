package policy

import (
	"slices"
	"strings"
	"testing"
)

func TestIsolation(t *testing.T) {
	var s State
	for _, category := range []string{"auth", "config", "timeout", "unknown"} {
		Isolate(&s, "a", category, 100, Config{})
	}
	if s.Blacklist != nil || s.Isolation != nil {
		t.Fatal("non-network error isolated a node")
	}
	for i, step := range []int{2, 5, 15, 30, 60, 60} {
		now := 100 + float64(i)*30
		Isolate(&s, "a", "network", now, Config{})
		Isolate(&s, "a", "upstream", now+29, Config{})
		if s.Blacklist["a"] != now+float64(step)*60 || s.Isolation["a"] != (Isolation{At: now, Level: min(i, 4)}) {
			t.Fatal("unexpected exclusion", step, s)
		}
	}
	Isolate(&s, "a", "upstream", 3850, Config{StepMinutes: []int{7}})
	if s.Isolation["a"].Level != 0 || s.Blacklist["a"] != 4270 {
		t.Fatal("expected level reset after one hour", s)
	}
	s.Blacklist["a"] = 9999
	Isolate(&s, "a", "network", 3890, Config{})
	if s.Blacklist["a"] != 9999 {
		t.Fatal("exclusion shortened")
	}
}

func TestRank(t *testing.T) {
	const now = 5000
	s := State{
		Quality: map[string]Quality{
			"short":      {At: now - 240, OK: true, PeakMS: 30, Outcomes: []int{1, 1}},
			"long":       {At: now - 10, OK: true, PeakMS: 100, Outcomes: []int{1}},
			"loss":       {At: now, OK: true, PeakMS: 5, Outcomes: []int{0, 1}},
			"recent":     {At: now - 3600, OK: true, PeakMS: 10},
			"stale":      {At: now - 3601, OK: true, PeakMS: 5},
			"older bad":  {At: now - 241},
			"fresh fail": {At: now - 239},
		},
		History: map[string][]History{
			"history": {{Timestamp: now - 50, SuccessRate: .95, RawScore: 50}},
			"outage":  {{Timestamp: now - 10, GlobalOutage: true}},
		},
		Blacklist: map[string]float64{"excluded": now + 1, "short": now},
	}
	names := []string{"short", "long", "excluded", "fresh fail", "long", "history", "loss", "current", "recent", "stale", "older bad", "outage", ""}
	got := Rank("current", names, &s, Config{}, now)
	want := []string{"short", "long", "loss", "recent", "history", "outage", "stale", "older bad", "fresh fail"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestStandbyDiversityAndRotation(t *testing.T) {
	names := []string{"A JP 1", "A 🇯🇵 2", "B 日本 3", "B SG 4", "B 美国 5", "B 台湾 6", "A US 7", "A 新加坡 8"}
	prefix := []string{"A JP 1", "B 日本 3", "B SG 4", "B 美国 5", "B 台湾 6"}
	source := func(name string) string { return strings.Fields(name)[0] }
	s := State{Quality: map[string]Quality{}}
	for _, n := range names {
		s.Quality[n] = Quality{OK: true, At: 90}
	}
	for _, last := range []string{"A 🇯🇵 2", "A US 7", "A 新加坡 8", "A 🇯🇵 2"} {
		got := Standby(names, &s, Config{}, 100, source)
		if len(got) != 6 || !slices.Equal(got[:5], prefix) || got[5] != last {
			t.Fatalf("expected diverse backups and %q, got %q", last, got)
		}
	}
	s = State{Blacklist: map[string]float64{"c": 101}}
	small := []string{"a", "b", "b", "c", "d", "e"}
	if got := Standby(small, &s, Config{StandbyCount: 3}, 100, nil); !slices.Equal(got, []string{"a", "b", "d"}) {
		t.Fatal(got)
	}
	if got := Standby(small, &s, Config{StandbyCount: 3}, 100, nil); !slices.Equal(got, []string{"a", "b", "e"}) {
		t.Fatal(got)
	}
	if got := Standby(small, &s, Config{}, 100, nil); !slices.Equal(got, []string{"a", "b", "d", "e"}) {
		t.Fatal(got)
	}
}

func TestHistoryScore(t *testing.T) {
	const now = 2000000
	s := State{History: map[string][]History{
		"node": {
			{Timestamp: now - 3500, RawScore: 500, SuccessRate: 1},
			{Timestamp: now - 3000, RawScore: 80, SuccessRate: 1},
			{Timestamp: now - 2000, RawScore: 20, SuccessRate: 1},
			{Timestamp: now - 1000, RawScore: 60, SuccessRate: 1},
			{Timestamp: now - 5, RawScore: 100000, GlobalOutage: true},
		},
		"offline":  {{Timestamp: now - 14*86400 - 1}},
		"removed":  {{Timestamp: now}},
		"untested": {{Timestamp: now - 10, RawScore: 100, SuccessRate: 1}},
	}}
	r := map[string]Result{"node": latency(10)}
	HistoryUpdate(&s, r, []string{"node", "offline", "untested"}, now, Config{})
	Record(&s, r, now, Config{})
	near(t, r["node"].Score, 34.25)
	if len(s.History) != 2 || len(s.History["node"]) != 6 || len(s.History["untested"]) != 1 {
		t.Fatal(s.History)
	}
	near(t, s.History["node"][5].RawScore, 8.5)
	r["node"] = latency(0)
	HistoryUpdate(&s, r, nil, now+1, Config{})
	near(t, r["node"].Score, 100000)
	if len(s.History["node"]) != 6 {
		t.Fatal(s.History["node"])
	}
}

func TestHistoryPenalty(t *testing.T) {
	const now = 50000
	rows := []History{
		{Timestamp: now - 21600},
		{Timestamp: now - 19000, GlobalOutage: true},
		{Timestamp: now - 16000, SuccessRate: .5},
		{Timestamp: now - 10800},
		{Timestamp: now - 5400},
	}
	near(t, historyScore(100, rows[:4], now, Config{}.defaults()), 111.25)
	near(t, historyScore(100, rows, now, Config{}.defaults()), 100*(1+(.75+.875)*.15))
	many := slices.Repeat(rows, 4)
	near(t, historyScore(100, many, now, Config{}.defaults()), 150)
}

func TestOutageBoundaries(t *testing.T) {
	for _, tc := range []struct {
		failed, total int
		want          bool
	}{{2, 2, false}, {3, 3, true}, {3, 4, false}, {4, 5, true}, {4, 6, false}} {
		var s State
		r := map[string]Result{}
		for i := range tc.total {
			lat := 0
			if i >= tc.failed {
				lat = 20
			}
			r[string(rune('a'+i))] = latency(lat)
		}
		HistoryUpdate(&s, r, nil, 5000, Config{})
		for _, rows := range s.History {
			if rows[0].GlobalOutage != tc.want {
				t.Fatal(tc, rows)
			}
		}
	}
}

func TestHistoryOrderingWithoutQuality(t *testing.T) {
	s := State{History: map[string][]History{
		"bad":   {{Timestamp: 4950, SuccessRate: .4}},
		"good":  {{Timestamp: 4900, SuccessRate: .91}, {Timestamp: 4950, GlobalOutage: true}},
		"stale": {{Timestamp: 500, SuccessRate: 1}},
	}}
	got := Rank("", []string{"bad", "good", "stale"}, &s, Config{}, 5000)
	if !slices.Equal(got, []string{"good", "stale", "bad"}) {
		t.Fatal(got)
	}
}

func TestHistoryUpdatePool(t *testing.T) {
	for _, tc := range []struct {
		selected, pool map[string]Result
		outage         bool
	}{
		{map[string]Result{"a": latency(50)}, map[string]Result{"a": latency(50), "b": latency(0), "c": latency(0), "d": latency(0), "e": latency(0)}, true},
		{map[string]Result{"a": latency(0), "b": latency(0), "c": latency(0)}, map[string]Result{"a": latency(0), "b": latency(0), "c": latency(0), "d": latency(50)}, false},
	} {
		var s State
		HistoryUpdatePool(&s, tc.selected, nil, 5000, Config{}, tc.pool)
		if len(s.History) != len(tc.selected) || s.History["a"][0].GlobalOutage != tc.outage {
			t.Fatal(s.History)
		}
	}
}
