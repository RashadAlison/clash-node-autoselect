// Package policy evaluates synthetic or live latency samples. It performs no
// I/O. The caller owns each State and serializes modifications to it.
package policy

import (
	"math"
	"slices"
)

// Times and durations use seconds unless named otherwise. A zero Config uses the defaults.
type Config struct {
	MinSuccess    float64 `json:"min_success"`
	Improvement   float64 `json:"improvement"`
	Cooldown      float64 `json:"cooldown"`
	FreshFor      float64 `json:"fresh_for"`
	RecentFor     float64 `json:"recent_for"`
	PeakTau       float64 `json:"peak_tau"`
	Confirmations int     `json:"confirmations"`
	StandbyCount  int     `json:"standby_count"`
	HistoryLimit  int     `json:"history_limit"`
	StepMinutes   []int   `json:"step_minutes"`
}

func (c Config) defaults() Config {
	if !(c.MinSuccess > 0 && c.MinSuccess <= 1) {
		c.MinSuccess = .9
	}
	if !(c.Improvement > 0 && c.Improvement <= 1) {
		c.Improvement = .2
	}
	if !(c.Cooldown > 0) {
		c.Cooldown = 1800
	}
	if !(c.FreshFor > 0) {
		c.FreshFor = 240
	}
	if !(c.RecentFor > 0) {
		c.RecentFor = 3600
	}
	if !(c.PeakTau > 0) {
		c.PeakTau = 120
	}
	if c.Confirmations <= 0 {
		c.Confirmations = 2
	}
	if c.StandbyCount <= 0 {
		c.StandbyCount = 6
	}
	if c.HistoryLimit <= 0 {
		c.HistoryLimit = 6
	}
	return c
}

type Result struct {
	MedianMS    float64 `json:"median_ms"`
	P95MS       float64 `json:"p95_ms"`
	JitterMS    float64 `json:"jitter_ms"`
	SuccessRate float64 `json:"success_rate"`
	RawScore    float64 `json:"raw_score"`
	Score       float64 `json:"score"`
	OK          bool    `json:"ok"`        // Every endpoint had a success.
	Reachable   bool    `json:"reachable"` // At least one sample succeeded.
	Successes   int     `json:"successes"`
	Attempts    int     `json:"attempts"`
}

type Quality struct {
	At       float64 `json:"at"`
	PeakMS   float64 `json:"peak_ms"`
	OK       bool    `json:"ok"`
	Outcomes []int   `json:"outcomes"`
}

type History struct {
	explicitOutage bool
	Timestamp      float64 `json:"timestamp"`
	MedianMS       float64 `json:"median_ms"`
	RawScore       float64 `json:"raw_score"`
	SuccessRate    float64 `json:"success_rate"`
	GlobalOutage   bool    `json:"global_outage"`
}

type Isolation struct {
	At    float64 `json:"at"`
	Level int     `json:"level"`
}

type State struct {
	VerifiedUntil map[string]float64   `json:"-"`
	Quality       map[string]Quality   `json:"quality"`
	History       map[string][]History `json:"history"`
	Blacklist     map[string]float64   `json:"blacklist"`
	Isolation     map[string]Isolation `json:"isolation"`
	LastSwitch    float64              `json:"last_switch"`
	Pending       string               `json:"pending_candidate"`
	Confirmations int                  `json:"pending_count"`
	Rotation      int                  `json:"standby_cursor"`
}

type Decision struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
	Target string `json:"target"`
	Best   string `json:"best"`
}

// Measure pools successful latencies for the quantiles. A zero, negative, or
// missing response never contributes to a latency, but failures count in the
// rate. An endpoint with no attempts cannot qualify.
func Measure(samples map[string][]int) Result {
	r := Result{OK: len(samples) > 0}
	var good []int
	for _, values := range samples {
		before := len(good)
		r.Attempts += len(values)
		for _, value := range values {
			if value > 0 {
				good = append(good, value)
			}
		}
		r.OK = r.OK && len(good) > before
	}
	if n := len(good); n > 0 {
		slices.Sort(good)
		r.Reachable = true
		r.Successes = n
		r.SuccessRate = float64(n) / float64(r.Attempts)
		r.MedianMS = (float64(good[(n-1)/2]) + float64(good[n/2])) / 2
		r.P95MS = float64(good[n-1-n/20]) // ceil(0.95*n) - 1
		r.JitterMS = float64(good[n-1] - good[0])
	}
	r.RawScore = 100000*(1-r.SuccessRate) + .4*r.MedianMS + .45*r.P95MS + .15*r.JitterMS
	r.Score = r.RawScore
	return r
}

func (r Result) eligible(c Config) bool {
	return r.OK && r.SuccessRate >= c.MinSuccess
}

// Record updates both the stored quality and each result's effective score.
// A latency spike raises the peak at once. A better observation lets the
// previous peak decay exponentially towards it.
func Record(s *State, results map[string]Result, now float64, c Config) {
	c = c.defaults()
	if s.Quality == nil {
		s.Quality = make(map[string]Quality, len(results))
	}
	for name, r := range results {
		q, present := s.Quality[name]
		gap := now - q.At
		if !present || gap < 0 || gap > c.RecentFor {
			q = Quality{}
		}
		q.At = now
		q.OK = r.eligible(c)
		observed := 5000.0
		if q.OK {
			observed = r.P95MS
		}
		if q.PeakMS > observed {
			observed += (q.PeakMS - observed) * math.Exp(-max(1, gap)/c.PeakTau)
		}
		q.PeakMS = observed
		if len(q.Outcomes) >= 8 {
			q.Outcomes = slices.Clone(q.Outcomes[len(q.Outcomes)-7:])
		}
		outcome := 0
		if q.OK {
			outcome = 1
		}
		q.Outcomes = append(q.Outcomes, outcome)
		s.Quality[name] = q
		r.Score = max(r.RawScore, r.Score, q.PeakMS)
		results[name] = r
	}
}
