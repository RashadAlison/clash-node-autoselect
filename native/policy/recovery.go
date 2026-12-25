package policy

import (
	"cmp"
	"math"
	"slices"
)

type rankedNode struct {
	name       string
	verified   int
	tier       int
	rate, peak float64
}

func rankNode(name string, s *State, now float64, c Config) rankedNode {
	r := rankedNode{name: name, tier: 2, peak: math.Inf(1)}
	if s.VerifiedUntil[name] >= now {
		r.verified = -1
	}
	if q, ok := s.Quality[name]; ok && q.At <= now && now-q.At <= c.RecentFor {
		fresh := now-q.At <= c.FreshFor
		switch {
		case q.OK && fresh:
			r.tier = 0
		case q.OK:
			r.tier = 1
		case now-q.At < c.FreshFor:
			r.tier = 4
		default:
			r.tier = 3
		}
		r.peak = q.PeakMS
		if len(q.Outcomes) > 0 {
			for _, outcome := range q.Outcomes {
				r.rate += float64(outcome)
			}
			r.rate /= float64(len(q.Outcomes))
		} else if q.OK {
			r.rate = 1
		}
		return r
	}
	var rows []History
	for _, h := range s.History[name] {
		if !h.GlobalOutage && h.Timestamp <= now && now-h.Timestamp <= c.RecentFor {
			rows = append(rows, h)
		}
	}
	if len(rows) > 0 {
		r.tier = 3
		if rows[len(rows)-1].SuccessRate >= c.MinSuccess {
			r.tier = 1
			for _, h := range rows {
				r.rate += h.SuccessRate
			}
			r.rate /= float64(len(rows))
			scores := []float64{}
			for _, h := range rows[max(0, len(rows)-3):] {
				if h.RawScore > 0 {
					scores = append(scores, h.RawScore)
				}
			}
			if len(scores) > 0 {
				slices.Sort(scores)
				r.peak = (scores[len(scores)/2] + scores[(len(scores)-1)/2]) / 2
			}
		}
	}
	return r
}

// Rank orders each available alternative once, using the latest independent
// measurements before falling back to recent history.
func Rank(current string, names []string, s *State, c Config, now float64) []string {
	c = c.defaults()
	seen := make(map[string]bool, len(names))
	entries := make([]rankedNode, 0, len(names))
	for _, name := range names {
		if name == "" || name == current || seen[name] || s.Blacklist[name] > now {
			continue
		}
		seen[name] = true
		entries = append(entries, rankNode(name, s, now, c))
	}
	slices.SortFunc(entries, func(a, b rankedNode) int {
		return cmp.Or(cmp.Compare(a.tier, b.tier), cmp.Compare(b.rate, a.rate),
			cmp.Compare(a.peak, b.peak), cmp.Compare(a.verified, b.verified), cmp.Compare(a.name, b.name))
	})
	out := make([]string, len(entries))
	for i, row := range entries {
		out[i] = row.name
	}
	return out
}

// Standby reserves all but one slot for high-ranked, diverse backups. The
// last slot rotates through the rest so infrequent candidates get sampled.
func Standby(ranked []string, s *State, c Config, now float64, source func(string) string) []string {
	c = c.defaults()
	ordered := make([]string, 0, len(ranked))
	seen := make(map[string]bool, len(ranked))
	for _, name := range ranked {
		if name != "" && !seen[name] && s.Blacklist[name] <= now {
			ordered = append(ordered, name)
			seen[name] = true
		}
	}
	if len(ordered) <= c.StandbyCount {
		return ordered
	}
	fixed := c.StandbyCount - 1
	chosen := make([]string, 0, c.StandbyCount)
	used := make(map[[2]string]bool, fixed)
	rest := make([]string, 0, len(ordered)-fixed)
	for _, name := range ordered {
		q := s.Quality[name]
		if len(chosen) < fixed && q.OK && q.At <= now && now-q.At <= c.FreshFor {
			key := [2]string{"", Region(name)}
			if source != nil {
				key[0] = source(name)
			}
			if !used[key] {
				used[key] = true
				chosen = append(chosen, name)
				continue
			}
		}
		rest = append(rest, name)
	}
	fill := fixed - len(chosen)
	chosen = append(chosen, rest[:fill]...)
	rest = rest[fill:]
	index := max(0, s.Rotation) % len(rest)
	s.Rotation = (index + 1) % len(rest)
	return append(chosen, rest[index])
}
