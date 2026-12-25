package policy

func better(a, b string, results map[string]Result) bool {
	x, y := results[a], results[b]
	if x.Score != y.Score {
		return x.Score < y.Score
	}
	if x.P95MS != y.P95MS {
		return x.P95MS < y.P95MS
	}
	return a < b
}

// Choose records a pending confirmation but never commits a switch. The
// caller must set LastSwitch only once the requested change succeeds.
func Choose(current string, results map[string]Result, s *State, c Config, now float64, valid bool) Decision {
	c = c.defaults()
	var best, fallback string
	for name, r := range results {
		if name == "" || s.Blacklist[name] > now {
			continue
		}
		if r.eligible(c) {
			if best == "" || better(name, best, results) {
				best = name
			}
		} else if r.OK && (fallback == "" || better(name, fallback, results)) {
			fallback = name
		}
	}
	degraded := best == ""
	if degraded {
		best = fallback
	}
	pending, confirmations := s.Pending, s.Confirmations
	s.Pending, s.Confirmations = "", 0
	hold := func(reason string) Decision {
		return Decision{Action: "hold", Target: current, Best: best, Reason: reason}
	}
	change := func(reason string) Decision {
		return Decision{Action: "switch", Target: best, Best: best, Reason: reason}
	}
	if best == "" {
		return hold("no eligible candidate")
	}
	if best == current {
		return hold("current node is best")
	}
	cur, measured := results[current]
	if !valid || !measured || s.Blacklist[current] > now || (!cur.OK || (!degraded && !cur.eligible(c))) {
		if degraded {
			return change("degraded fallback")
		}
		return change("current node is unhealthy")
	}
	if !degraded && s.LastSwitch > 0 && now-s.LastSwitch < c.Cooldown {
		s.Pending, s.Confirmations = pending, confirmations
		return hold("switch cooldown is active")
	}
	if cur.Score <= 0 || results[best].Score > cur.Score*(1-c.Improvement) {
		return hold("best candidate improvement is below threshold")
	}
	if degraded && cur.SuccessRate < .5 {
		return change("degraded fallback")
	}
	if s.LastSwitch > 0 && now-s.LastSwitch < c.Cooldown {
		s.Pending, s.Confirmations = pending, confirmations
		return hold("switch cooldown is active")
	}
	if pending != best {
		confirmations = 0
	}
	if confirmations+1 < c.Confirmations {
		s.Pending, s.Confirmations = best, confirmations+1
		return hold("waiting for repeated confirmation")
	}
	if degraded {
		return change("degraded fallback")
	}
	return change("candidate passed repeated confirmation")
}

// Isolate progressively excludes a node following separate network failures.
// Repeated reports of the same failure cannot lengthen the exclusion.
func Isolate(s *State, node, category string, now float64, c Config) {
	if node == "" || (category != "network" && category != "upstream") {
		return
	}
	steps := c.StepMinutes
	if len(steps) == 0 {
		steps = []int{2, 5, 15, 30, 60}
	}
	prior, known := s.Isolation[node]
	gap := now - prior.At
	if known && gap < 30 {
		return
	}
	level := 0
	if known && gap < 3600 {
		level = min(max(prior.Level, 0), len(steps)-1)
		level = min(level+1, len(steps)-1)
	}
	if s.Isolation == nil {
		s.Isolation = make(map[string]Isolation)
	}
	if s.Blacklist == nil {
		s.Blacklist = make(map[string]float64)
	}
	s.Isolation[node] = Isolation{At: now, Level: level}
	s.Blacklist[node] = max(s.Blacklist[node], now+60*float64(steps[level]))
}
