package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/internal/localfile"
	"encoding/json"
	"errors"
	"os"
	"time"
)

func (s *State) settings() control.ProbeSettings {
	if s.ProbeSettings != nil {
		return *s.ProbeSettings
	}
	return control.ProbeSettings{DailyLimit: 15000, IntervalMinutes: 30, StandbySeconds: 120, FullHours: 12}
}

type probeUsage struct {
	Day       string `json:"day"`
	Scheduled int    `json:"scheduled"`
	Standby   int    `json:"standby"`
	Recovery  int    `json:"recovery"`
	Manual    int    `json:"manual"`
}

// The ledger is independent of selection commits. Failed prechecks, interrupted
// batches and rolled-back switches still consume probes. Only the task holding
// the selector lock may change it. A task belongs to the local day it started.
type probeMeter struct {
	path        string
	limit       int
	used, saved probeUsage
	active      *int
	err         error
}

var badUsage = errors.New("探测统计不可用，暂停常规探测")

func (c Config) meter(s *State, t time.Time) *probeMeter {
	m := &probeMeter{path: c.State + ".probes", limit: s.settings().DailyLimit}
	m.active = &m.used.Recovery
	b, err := localfile.Read(m.path, 4096)
	if !os.IsNotExist(err) {
		m.used = probeUsage{Scheduled: -1, Standby: -1, Recovery: -1, Manual: -1}
		u := &m.used
		if err != nil || json.Unmarshal(b, u) != nil || u.Scheduled < 0 || u.Standby < 0 || u.Recovery < 0 || u.Manual < 0 {
			m.err = badUsage
			return m
		}
		if _, err := time.Parse(time.DateOnly, u.Day); err != nil {
			m.err = badUsage
			return m
		}
	}
	if day := t.Format(time.DateOnly); m.used.Day != day {
		m.used = probeUsage{Day: day}
	}
	m.saved = m.used
	return m
}

func (m *probeMeter) left() int {
	if m.err != nil {
		return 0
	}
	return max(0, max(0, m.limit-m.used.Scheduled)-m.used.Standby)
}

// Reserve a conservative upper bound before starting routine work so a process
// crash cannot refill the budget. Reconcile it with actual calls on return.
func (m *probeMeter) reserve(n int, standby bool) error {
	if n <= 0 || n > m.left() {
		return badUsage
	}
	next := m.used
	if standby {
		next.Standby += n
		m.active = &m.used.Standby
	} else {
		next.Scheduled += n
		m.active = &m.used.Scheduled
	}
	if err := localfile.Persist(m.path, next, true); err != nil {
		return badUsage
	}
	m.saved = next
	return nil
}

func (m *probeMeter) finish() error {
	if m.err == nil && m.saved != m.used {
		return localfile.Persist(m.path, m.used, true)
	}
	return nil
}

func (c Config) roundCost(n int) int {
	// The current node gets retested even when it misses the shortlist.
	retest := min(n, c.Shortlist)
	if retest < n {
		retest++
	}
	return len(c.URLs) * (n*c.First + retest*c.Second)
}

func (c Config) plan(i Inventory, s *State, t int64) ([]string, bool) {
	left := i.meter.left()
	last := s.Sampling.LastFull
	if (last == 0 || t < last || t-last >= int64(s.settings().FullHours)*3600) && c.roundCost(len(i.Names)) <= left {
		return i.Names, true
	}
	limit := min(28, len(i.Names))
	for limit > 0 && c.roundCost(limit) > left {
		limit--
	}
	return s.Sampling.Plan(i.Current, i.Names, &s.State, c.policy(), t, limit), false
}
