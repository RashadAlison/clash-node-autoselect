package backend

import (
	"clash-node-autoselect/native/control"
	"errors"
	"os"
	"testing"
	"time"
)

const (
	largePool = 4 * fixtureSize
	// Two targets, then three retests for each of six finalists.
	fullCalls   = 2 * (largePool + 3*6)
	sampleCalls = 2 * (28 + 3*6)
)

// Use a fixed workload, not a machine-dependent wall-clock threshold.
func TestProbeBudget(t *testing.T) {
	for _, tc := range []struct {
		op, health, want string
		calls            int32
	}{
		{"full", "success", "A", 2 * (fixtureSize + 3*6)},
		{"standby", "success", "A", 12},
		{"primary", "network", "B", 12},
	} {
		t.Run(tc.op, func(t *testing.T) {
			a, f := makeTest(t)
			f.populate(fixtureSize)
			a.c, f.health = f.c, tc.health
			if tc.health == "success" {
				f.delays["A"] = 20
			}
			if err := a.run(t.Context(), Request{Op: tc.op}); err != nil {
				t.Fatal(err)
			}
			if f.calls.Load() != tc.calls || f.p["main"].Now != tc.want || tc.want == "A" && len(f.writes) != 0 {
				t.Fatalf("probe calls %d, selected %s, writes %v", f.calls.Load(), f.p["main"].Now, f.writes)
			}
		})
	}
}

func readProbeStatus(t *testing.T, a *Agent) control.ProbeStatus {
	t.Helper()
	status, err := a.status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return status["probes"].(control.ProbeStatus)
}

func TestScheduledProbeRotation(t *testing.T) {
	a, f := makeTest(t)
	f.populate(largePool)
	a.c, f.delays["A"] = f.c, 20
	for round, bounds := range [][2]int32{
		{fullCalls, fullCalls},
		{sampleCalls, sampleCalls + 2*3}, // Current node may need a separate retest.
		{fullCalls, fullCalls},
	} {
		s := mustState(t, a)
		s.LastRun = 0
		if round == 2 {
			s.Sampling.LastFull -= 12 * 3600
		}
		if err := s.save(a.c.State); err != nil {
			t.Fatal(err)
		}
		before := f.calls.Load()
		if err := a.run(t.Context(), Request{Op: "full"}); err != nil {
			t.Fatal(err)
		}
		n := f.calls.Load() - before
		p := readProbeStatus(t, a)
		if n < bounds[0] || n > bounds[1] || p.Scheduled != int(f.calls.Load()) || len(f.writes) != 0 ||
			(round == 1 && p.LastFull != s.Sampling.LastFull) || (round != 1 && p.LastFull <= s.Sampling.LastFull) {
			t.Fatalf("round %d: %d calls, status %+v, writes %v", round, n, p, f.writes)
		}
	}
}

func TestProbeSettingsAndBudget(t *testing.T) {
	a, f := makeTest(t)
	f.populate(fixtureSize)
	a.c, f.delays["A"] = f.c, 20
	run := func(r Request) {
		t.Helper()
		if err := a.run(t.Context(), r); err != nil {
			t.Fatal(r.Op, err)
		}
	}
	r := request(t, a, "set_probes", "")
	r.Settings = &control.ProbeSettings{DailyLimit: 8, IntervalMinutes: 15, StandbySeconds: 120, FullHours: 12}
	run(r)
	if !errors.Is(a.run(t.Context(), r), changed) || readProbeStatus(t, a).Settings != *r.Settings || f.calls.Load() != 0 || len(f.writes) != 0 {
		t.Fatal("settings must persist, invalidate stale requests and leave the route idle")
	}
	run(Request{Op: "standby"})
	run(Request{Op: "full"})
	p := readProbeStatus(t, a)
	if p.Standby != 8 || p.Scheduled != 0 || f.calls.Load() != 8 || p.LastFull != 0 {
		t.Fatal("routine probes exceeded the shared budget", p, f.calls.Load())
	}
	r.Revision = request(t, a, "set_probes", "").Revision
	r.Settings.DailyLimit = 0
	run(r)
	run(Request{Op: "full"})
	run(Request{Op: "standby"})
	if readProbeStatus(t, a).Settings.DailyLimit != 0 || f.calls.Load() != 8 || len(f.writes) != 0 {
		t.Fatal("zero budget allowed background probes or switches")
	}
	run(request(t, a, "switch", "B"))
	if f.p["main"].Now != "B" || f.calls.Load() != 12 {
		t.Fatal("manual preflight skipped or switch blocked")
	}
	f.health = "network"
	run(Request{Op: "primary"})
	p = readProbeStatus(t, a)
	if f.p["main"].Now == "B" || p.Manual != 4 || p.Recovery != 12 || p.Scheduled != 0 || p.Standby != 8 || f.calls.Load() != 24 {
		t.Fatal("incorrect recovery or accounting", p, f.calls.Load())
	}
}

func TestProbeLedger(t *testing.T) {
	a, f := makeTest(t)
	s, today := mustState(t, a), time.Now()
	m := a.c.meter(s, today)
	if err := m.reserve(10, false); err != nil {
		t.Fatal(err)
	}
	if readProbeStatus(t, a).Scheduled != 10 || a.c.meter(s, today.AddDate(0, 0, 1)).used.Scheduled != 0 {
		t.Fatal("reservations must survive restarts and expire at local midnight")
	}
	if err := os.WriteFile(m.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(a.run(t.Context(), Request{Op: "standby"}), badUsage) || f.calls.Load() != 0 {
		t.Fatal("unreadable usage must stop routine probes")
	}
	f.health = "network"
	if err := a.run(t.Context(), Request{Op: "primary"}); err != nil || f.p["main"].Now != "B" {
		t.Fatal("unreadable usage blocked recovery", err)
	}
}
