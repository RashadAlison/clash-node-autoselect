package policy

import (
	"cmp"
	"slices"
)

// Sampling tracks active probes separately from cached controller observations.
// Times are Unix seconds.
type Sampling struct {
	LastFull int64            `json:"last_full"`
	Nodes    map[string]Trial `json:"nodes"`
}

type Trial struct {
	At       int64 `json:"at"`
	Failures int   `json:"failures"`
}

// Plan retains the current node and up to 15 healthy alternatives at a budget
// of 28. Unused slots go to new nodes, then the least recently probed nodes.
func (p *Sampling) Plan(current string, names []string, s *State, c Config, now int64, limit int) []string {
	limit = min(limit, len(names))
	if limit <= 0 {
		return nil
	}
	chosen := make([]string, 0, limit)
	if current != "" && slices.Contains(names, current) {
		chosen = append(chosen, current)
	}
	c = c.defaults()
	fixed := min(16, limit*4/7)
	ranked := Rank(current, names, s, c, float64(now))
	rest := ranked[:0]
	for _, name := range ranked {
		if p.Deferred(name, now) {
			continue
		}
		if len(chosen) < fixed {
			if rankNode(name, s, float64(now), c).tier < 2 {
				chosen = append(chosen, name)
				continue
			}
			// Rank puts all healthy tiers first.
			fixed = len(chosen)
		}
		rest = append(rest, name)
	}
	slices.SortStableFunc(rest, func(a, b string) int {
		return cmp.Compare(p.Nodes[a].At, p.Nodes[b].At)
	})
	return append(chosen, rest[:min(limit-len(chosen), len(rest))]...)
}

var retryHours = [...]int64{1, 3, 6, 12}

// Deferred reports whether consecutive complete misses still warrant a pause.
func (p *Sampling) Deferred(name string, now int64) bool {
	t := p.Nodes[name]
	return t.Failures > 0 && t.At <= now && now-t.At < retryHours[min(t.Failures, len(retryHours))-1]*3600
}

// Record advances rotation even during a widespread outage, without starting
// or extending penalties for failures likely caused by the local connection.
func (p *Sampling) Record(results map[string]Result, now int64) {
	if p.Nodes == nil {
		p.Nodes = make(map[string]Trial, len(results))
	}
	failed := 0
	for _, r := range results {
		if !r.Reachable {
			failed++
		}
	}
	outage := failed >= 3 && failed*5 >= len(results)*4
	for name, r := range results {
		if outage && !r.Reachable && p.Deferred(name, now) {
			continue
		}
		t := Trial{At: now}
		if !outage && !r.Reachable {
			t.Failures = min(p.Nodes[name].Failures+1, len(retryHours))
		}
		p.Nodes[name] = t
	}
}

// Prune takes the full subscription inventory, including nodes the user has
// excluded. Discard future times if the system clock moved backwards.
func (p *Sampling) Prune(available []string, now int64) {
	if p.LastFull > now {
		p.LastFull = 0
	}
	present := make(map[string]bool, len(available))
	for _, name := range available {
		present[name] = true
	}
	for name, t := range p.Nodes {
		if !present[name] || t.At > now {
			delete(p.Nodes, name)
		}
	}
}
