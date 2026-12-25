package policy

import "slices"

const (
	historyRetention = 14 * 24 * 3600
	penaltyWindow    = 6 * 3600
)

// historyScore uses the latest three independent rounds including the new
// sample. A historical baseline must never conceal a fresh failure.
func historyScore(raw float64, rows []History, now float64, c Config) float64 {
	var scores [3]float64
	n, bad := 0, 0
	weight := 0.0
	for i := len(rows) - 1; i >= 0; i-- {
		h := rows[i]
		age := now - h.Timestamp
		if h.GlobalOutage || age < 0 {
			continue
		}
		if i >= len(rows)-3 && h.RawScore > 0 && age <= 3600 {
			scores[n] = h.RawScore
			n++
		}
		if h.SuccessRate < .5 && age < penaltyWindow {
			bad++
			weight += 1 - .5*age/penaltyWindow
		}
	}
	if n > 0 {
		slices.Sort(scores[:n])
		raw = max(raw, (scores[(n-1)/2]+scores[n/2])/2)
	}
	if bad > 0 && len(rows) >= 2 {
		raw *= min(1.5, 1+weight*.15)
	}
	return raw
}

// HistoryUpdate stores unadjusted samples and updates their live scores.
// names is the full current inventory, including nodes omitted from the probe.
// This prevents a partial probe from deleting other nodes' history.
func HistoryUpdate(s *State, r map[string]Result, names []string, now float64, c Config) {
	HistoryUpdatePool(s, r, names, now, c, r)
}

// HistoryUpdatePool detects outages across the full probe pool while storing
// and scoring only the selected results in r.
func HistoryUpdatePool(s *State, r map[string]Result, names []string, now float64, c Config, allResults map[string]Result) {
	c = c.defaults()
	failed := 0
	for _, v := range allResults {
		if v.SuccessRate < .5 {
			failed++
		}
	}
	outage := failed >= 3 && failed*5 >= len(allResults)*4
	if s.History == nil {
		s.History = make(map[string][]History, len(r))
	}
	keep := make(map[string]bool, len(names))
	for _, name := range names {
		keep[name] = true
	}
	for name, rows := range s.History {
		if len(names) > 0 && !keep[name] {
			delete(s.History, name)
			continue
		}
		rows = slices.DeleteFunc(rows, func(h History) bool {
			return now-h.Timestamp > historyRetention
		})
		if len(rows) == 0 {
			delete(s.History, name)
			continue
		}
		s.History[name] = rows[max(0, len(rows)-c.HistoryLimit):]
	}
	for name, v := range r {
		rows := append(s.History[name], History{
			Timestamp: now, MedianMS: v.MedianMS, RawScore: v.RawScore,
			SuccessRate: v.SuccessRate, GlobalOutage: outage,
		})
		rows = rows[max(0, len(rows)-c.HistoryLimit):]
		if !v.Reachable {
			rows[len(rows)-1].RawScore = 0
		} else {
			v.Score = historyScore(v.RawScore, rows, now, c)
		}
		r[name] = v
		s.History[name] = rows[max(0, len(rows)-c.HistoryLimit):]
	}
}
