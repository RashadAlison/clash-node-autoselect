package pool

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

var (
	unavailable = errors.New("synthetic unavailable")
	rejected    = errors.New("synthetic rejection")
)

type fixture struct {
	h                     Hooks
	slots                 []Slot
	current               map[string]string
	status                map[string]Status
	writes, tests, cleans []string
	saved                 []Change
}

func synthetic() *fixture {
	f := &fixture{
		slots:   []Slot{{"A", 1001, "a"}, {"B", 1002, "b"}, {"C", 1003, "c"}},
		current: map[string]string{"A": "a", "B": "b", "C": "c"},
		status: map[string]Status{
			"a": {true, "192.0.2.1"}, "b": {true, "192.0.2.1"},
			"x": {true, "192.0.2.1"}, "x-alt": {true, "::ffff:192.0.2.1"},
			"y": {true, "198.51.100.2"}, "z": {true, "203.0.113.3"},
		},
	}
	f.h = Hooks{
		Current: func(_ context.Context, s Slot) (string, error) { return f.current[s.Group], nil },
		Select: func(ctx context.Context, s Slot, id string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if f.current[s.Group] != s.Current {
				return ErrConflict
			}
			f.writes = append(f.writes, s.Group+"="+id)
			f.current[s.Group] = id
			return nil
		},
		Test: func(_ context.Context, s Slot) (Status, error) {
			if f.current[s.Group] != s.Current {
				return Status{}, ErrConflict
			}
			f.tests = append(f.tests, s.Current)
			return f.status[s.Current], nil
		},
		Clean: func(_ context.Context, s Slot) error {
			if f.current[s.Group] != s.Current {
				return ErrConflict
			}
			f.cleans = append(f.cleans, s.Group+"="+s.Current)
			return nil
		},
		Persist: func(_ context.Context, changes []Change) error { f.saved = changes; return nil },
	}
	return f
}

func wantError(t *testing.T, got error, errs ...error) {
	t.Helper()
	for _, err := range errs {
		if !errors.Is(got, err) {
			t.Fatalf("got %v, want %v", got, err)
		}
	}
}

func TestFull(t *testing.T) {
	f := synthetic()
	ids := []string{"x", "x", "", "bad", "x-alt", "y", "z"}
	_, err := Run(t.Context(), f.slots, ids, false, false, f.h)
	wantError(t, err, ErrAcknowledgement)
	if len(f.writes)+len(f.tests) != 0 {
		t.Fatal("unacknowledged work")
	}
	changes, err := Run(t.Context(), f.slots, ids, false, true, f.h)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changes, f.saved) || len(changes) != 3 || changes[0].After != "x" || changes[1].After != "y" || changes[2].After != "z" {
		t.Fatal(changes)
	}
	if !slices.Equal(f.tests, []string{"x", "bad", "x-alt", "y", "z"}) || !slices.Equal(f.writes, f.cleans) {
		t.Fatal(f.tests, f.writes, f.cleans)
	}
	if f.slots[0].Current != "a" || changes[0].Before != "a" {
		t.Fatal("input selection mutated")
	}
}

func TestRepairKeepsHealthyAndExcludesAllOriginals(t *testing.T) {
	f := synthetic()
	changes, err := Run(t.Context(), f.slots, []string{"a", "b", "c", "bad", "bad", "x"}, true, false, f.h)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.tests, []string{"a", "b", "c", "bad", "x"}) || !slices.Equal(f.writes, []string{"C=bad", "C=x"}) {
		t.Fatal(f.tests, f.writes)
	}
	for _, v := range changes {
		if v.IP != "192.0.2.1" {
			t.Fatal(changes)
		}
	}
	// A second repair with a shared, healthy exit must not make any changes.
	f.slots[2].Current = "x"
	f.writes = nil
	_, err = Run(t.Context(), f.slots, nil, true, false, f.h)
	if err != nil || len(f.writes) > 0 {
		t.Fatal(err, f.writes)
	}
}

func TestInconclusiveCurrentAbortsBeforeRepair(t *testing.T) {
	f := synthetic()
	f.h.Test = func(_ context.Context, s Slot) (Status, error) {
		if s.Group == "C" {
			return Status{}, unavailable
		}
		return Status{}, nil
	}
	_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, true, false, f.h)
	wantError(t, err, ErrInconclusive, unavailable)
	if len(f.writes) > 0 || f.saved != nil {
		t.Fatal("mutated before all originals were checked")
	}
}

func TestRollbackOncePerSlotInReverse(t *testing.T) {
	f := synthetic()
	changes, err := Run(t.Context(), f.slots, []string{"x", "bad", "x-alt", "y"}, false, true, f.h)
	wantError(t, err, ErrExhausted)
	if changes != nil || f.saved != nil || !slices.Equal(f.writes, []string{"A=x", "B=bad", "B=x-alt", "B=y", "B=b", "A=a"}) || !slices.Equal(f.cleans, f.writes) {
		t.Fatal(changes, f.writes, f.cleans)
	}
}

func TestExternalEditsSurviveRollback(t *testing.T) {
	f := synthetic()
	test := f.h.Test
	f.h.Test = func(ctx context.Context, s Slot) (Status, error) {
		if s.Group == "B" {
			f.current["A"] = "external"
		}
		return test(ctx, s)
	}
	_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
	wantError(t, err, ErrConflict)
	if f.current["A"] != "external" || !slices.Equal(f.writes, []string{"A=x", "B=y", "B=b"}) || f.saved != nil {
		t.Fatal(f.current, f.writes)
	}
}

func TestExternalEditBeforePersistence(t *testing.T) {
	f := synthetic()
	f.h.Test = func(_ context.Context, s Slot) (Status, error) {
		f.current["A"] = "user"
		return f.status[s.Current], nil
	}
	_, err := Run(t.Context(), f.slots[:1], []string{"x"}, false, true, f.h)
	wantError(t, err, ErrConflict)
	if f.current["A"] != "user" || f.saved != nil {
		t.Fatal(f.current)
	}
}

func TestUncertainSelectError(t *testing.T) {
	for _, after := range []bool{false, true} {
		f := synthetic()
		set := f.h.Select
		f.h.Select = func(ctx context.Context, s Slot, id string) error {
			if id != "y" {
				return set(ctx, s, id)
			}
			if after {
				_ = set(ctx, s, id)
			}
			return unavailable
		}
		_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
		wantError(t, err, unavailable)
		if f.current["B"] != "b" || f.current["A"] != "a" || f.saved != nil {
			t.Fatal(f.current, f.writes)
		}
	}
}

func TestRejectedPersistenceAndRollbackFailure(t *testing.T) {
	f := synthetic()
	f.h.Persist = func(context.Context, []Change) error { return rejected }
	set := f.h.Select
	f.h.Select = func(ctx context.Context, s Slot, id string) error {
		if id == "b" {
			return unavailable
		}
		return set(ctx, s, id)
	}
	_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
	wantError(t, err, rejected, unavailable)
	if f.current["C"] != "c" || f.current["B"] != "y" || f.current["A"] != "a" {
		t.Fatal(f.current)
	}
}

func TestCancellationRollsBackWithDetachedDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := synthetic()
		test := f.h.Test
		f.h.Test = func(ctx context.Context, s Slot) (Status, error) {
			if s.Group == "B" {
				cancel()
			}
			return test(ctx, s)
		}
		set := f.h.Select
		f.h.Select = func(ctx context.Context, s Slot, id string) error {
			if id == "a" || id == "b" {
				d, ok := ctx.Deadline()
				if !ok || time.Until(d) != 35*time.Second || ctx.Err() != nil {
					t.Fatal("missing independent rollback deadline")
				}
			}
			return set(ctx, s, id)
		}
		_, err := Run(ctx, f.slots, []string{"x", "y", "z"}, false, true, f.h)
		wantError(t, err, context.Canceled)
		if !slices.Equal(f.writes, []string{"A=x", "B=y", "B=b", "A=a"}) || f.saved != nil {
			t.Fatal(f.writes)
		}
	})
}

func TestTrialBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
		defer cancel()
		f := synthetic()
		test := f.h.Test
		f.h.Test = func(ctx context.Context, s Slot) (Status, error) {
			time.Sleep(time.Nanosecond)
			return test(ctx, s)
		}
		_, err := Run(ctx, f.slots, []string{"x", "y", "z"}, false, true, f.h)
		wantError(t, err, ErrBudget)
		if !slices.Equal(f.writes, []string{"A=x", "A=a"}) {
			t.Fatal(f.writes)
		}
	})
}

func TestInvalidStatusAndInputs(t *testing.T) {
	for _, ip := range []string{"", "invalid", net.IPv4(10, 0, 1, 2).String(), "127.0.0.1", "100.64.0.10", "fe80::1", "fc00::1"} {
		f := synthetic()
		f.status["x"] = Status{true, ip}
		_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
		wantError(t, err, ErrInconclusive)
		if f.current["A"] != "a" || f.saved != nil {
			t.Fatal(f.current)
		}
	}
	f := synthetic()
	f.slots[1].Group = "A"
	_, err := Run(t.Context(), f.slots, nil, true, false, f.h)
	wantError(t, err, ErrInvalid)
	_, err = Run(t.Context(), nil, nil, true, false, Hooks{})
	wantError(t, err, ErrInvalid)
}

func TestCASConflictOnSameCandidateDoesNotUndoExternalEdit(t *testing.T) {
	f := synthetic()
	set := f.h.Select
	f.h.Select = func(ctx context.Context, s Slot, id string) error {
		if id == "y" {
			f.current["B"] = id
			return ErrConflict
		}
		return set(ctx, s, id)
	}
	_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
	wantError(t, err, ErrConflict)
	if f.current["B"] != "y" || f.current["A"] != "a" || !slices.Equal(f.writes, []string{"A=x", "A=a"}) {
		t.Fatal(f.current, f.writes)
	}
}

func TestCleanFailureAndInconclusiveTrial(t *testing.T) {
	for _, phase := range []string{"clean", "test", "read"} {
		f := synthetic()
		switch phase {
		case "clean":
			clean := f.h.Clean
			f.h.Clean = func(ctx context.Context, s Slot) error {
				if s.Current == "x" {
					return unavailable
				}
				return clean(ctx, s)
			}
		case "test":
			f.h.Test = func(context.Context, Slot) (Status, error) { return Status{}, unavailable }
		case "read":
			read := f.h.Current
			first := true
			f.h.Current = func(ctx context.Context, s Slot) (string, error) {
				if s.Current == "x" && first {
					first = false
					return "", unavailable
				}
				return read(ctx, s)
			}
		}
		_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
		wantError(t, err, unavailable)
		if f.current["A"] != "a" || !slices.Equal(f.writes, []string{"A=x", "A=a"}) {
			t.Fatal(phase, f.writes)
		}
	}
}

func TestRollbackTimeoutSurfacesAlongsideCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := synthetic()
		f.h.Persist = func(context.Context, []Change) error { return unavailable }
		set := f.h.Select
		f.h.Select = func(ctx context.Context, s Slot, id string) error {
			if id == "b" {
				<-ctx.Done()
				return ctx.Err()
			}
			return set(ctx, s, id)
		}
		start := time.Now()
		_, err := Run(t.Context(), f.slots, []string{"x", "y", "z"}, false, true, f.h)
		wantError(t, err, unavailable, context.DeadlineExceeded)
		if time.Since(start) != 35*time.Second {
			t.Fatal("rollback timeout must be shared")
		}
	})
}
