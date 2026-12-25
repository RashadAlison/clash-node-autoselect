package policy

import (
	"fmt"
	"slices"
	"testing"
)

func TestSamplingCoverage(t *testing.T) {
	var p Sampling
	s := State{Quality: map[string]Quality{}}
	// Leave one extra node to force a partial final rotation.
	const rounds = 17
	names := make([]string, 16+(rounds-1)*12+1)
	for i := range names {
		name := fmt.Sprintf("node%03d", i)
		names[i] = name
		s.Quality[name] = Quality{At: 100, OK: true, PeakMS: float64(i + 1)}
	}
	current := names[len(names)-1]
	for now := int64(100); now < 100+rounds; now++ {
		plan := p.Plan(current, names, &s, Config{}, now, 28)
		results := map[string]Result{}
		for _, name := range plan {
			results[name] = latency(20)
		}
		if len(plan) != 28 || len(results) != 28 || plan[0] != current || !slices.Equal(plan[1:16], names[:15]) {
			t.Fatal("missing current, healthy nodes or rotation slots", plan)
		}
		p.Record(results, now)
	}
	if len(p.Nodes) != len(names) {
		t.Fatalf("only %d nodes reached after %d rounds", len(p.Nodes), rounds)
	}
}

func TestSamplingBackoff(t *testing.T) {
	var p Sampling
	now := int64(100)
	for _, hours := range []int64{1, 3, 6, 12, 12} {
		p.Record(map[string]Result{"a": latency(0)}, now)
		now += hours * 3600
		if !p.Deferred("a", now-1) || p.Deferred("a", now) {
			t.Fatal("wrong retry time", hours)
		}
	}
	p.Record(map[string]Result{"a": Measure(map[string][]int{"x": {10}, "y": {0}})}, now)
	if p.Nodes["a"].Failures != 0 {
		t.Fatal("partial reachability must clear backoff")
	}
	p.Record(map[string]Result{"a": latency(0), "b": latency(0), "c": latency(0), "d": latency(0), "e": latency(10)}, now)
	for name, trial := range p.Nodes {
		if trial.At != now || p.Deferred(name, now) {
			t.Fatal("widespread outage penalized", name)
		}
	}
}

func TestSamplingScope(t *testing.T) {
	p := Sampling{LastFull: 200}
	p.Record(map[string]Result{"live": latency(0), "retry": latency(0), "known": latency(20)}, 100)
	s := State{Blacklist: map[string]float64{"blocked": 300}}
	names := []string{"blocked", "known", "retry", "live", "new", "new"}
	if got := p.Plan("live", names, &s, Config{}, 110, 28); !slices.Equal(got, []string{"live", "new", "known"}) {
		t.Fatal(got)
	}
	p.Prune([]string{"live", "retry"}, 110)
	if p.LastFull != 0 || len(p.Nodes) != 2 || !p.Deferred("retry", 110) {
		t.Fatal("inventory or last full scan not reconciled", p)
	}
	p.Prune(names, 90)
	if len(p.Nodes) != 0 {
		t.Fatal("future trials survived a clock rollback", p)
	}
}
