// Package pool plans and applies secondary selections using caller-supplied
// hooks. Run must be serialized with other transactions on the same slots.
package pool

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"
)

var (
	ErrAcknowledgement = errors.New("full assignment requires acknowledgement")
	ErrConflict        = errors.New("external selection change")
	ErrBudget          = errors.New("under 50 seconds left for a trial")
	ErrExhausted       = errors.New("no acceptable candidate remains")
	ErrInconclusive    = errors.New("inconclusive status")
	ErrInvalid         = errors.New("invalid slots or hooks")
)

type Slot struct {
	Group    string `json:"group"`
	Listener int    `json:"listener"`
	Current  string `json:"current"`
}

type Status struct {
	Healthy bool   `json:"healthy"`
	IP      string `json:"ip"`
}

type Change struct {
	Group    string `json:"group"`
	Listener int    `json:"listener"`
	Before   string `json:"before"`
	After    string `json:"after"`
	IP       string `json:"ip"`
}

// Slot.Current is the expected selection. Select should compare it atomically
// when the backend permits and return ErrConflict on a failed comparison.
// Test reports a definite rejection as Healthy=false,
// nil; unknown results must return an error. Persist must commit atomically.
type Hooks struct {
	Current func(context.Context, Slot) (string, error)
	Select  func(context.Context, Slot, string) error
	Test    func(context.Context, Slot) (Status, error)
	Persist func(context.Context, []Change) error
	Clean   func(context.Context, Slot) error
}

type entry struct {
	slot     Slot
	original string
	attempt  string // A failed Select may still have changed the backend.
	ip       string
	kept     bool
	touched  bool
	conflict bool
}

type transaction struct {
	hooks   Hooks
	entries []entry
	order   []int
}

func prepare(slots []Slot, h Hooks) (*transaction, error) {
	if len(slots) == 0 || h.Current == nil || h.Select == nil || h.Test == nil || h.Clean == nil || h.Persist == nil {
		return nil, ErrInvalid
	}
	groups := make(map[string]bool, len(slots))
	listeners := make(map[int]bool, len(slots))
	t := &transaction{hooks: h, entries: make([]entry, len(slots))}
	for i, s := range slots {
		if strings.TrimSpace(s.Group) == "" || strings.TrimSpace(s.Current) == "" || s.Listener < 1 || s.Listener > 65535 || groups[s.Group] || listeners[s.Listener] {
			return nil, ErrInvalid
		}
		groups[s.Group], listeners[s.Listener] = true, true
		t.entries[i] = entry{slot: s, original: s.Current}
	}
	return t, nil
}

func (t *transaction) verify(ctx context.Context, s Slot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	actual, err := t.hooks.Current(ctx, s)
	if err != nil {
		return fmt.Errorf("%s: read: %w", s.Group, err)
	}
	if actual != s.Current {
		return fmt.Errorf("%s: %w", s.Group, ErrConflict)
	}
	return ctx.Err()
}

// Check every slot, with the one about to be written read last.
func (t *transaction) verifyAll(ctx context.Context, last int) error {
	for i, e := range t.entries {
		if i != last {
			if err := t.verify(ctx, e.slot); err != nil {
				return err
			}
		}
	}
	if last >= 0 {
		return t.verify(ctx, t.entries[last].slot)
	}
	return ctx.Err()
}

func (t *transaction) change(ctx context.Context, index int, id string) error {
	if err := t.verifyAll(ctx, index); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 50*time.Second {
		return ErrBudget
	}
	e := &t.entries[index]
	if e.slot.Current == id {
		return nil
	}
	if !e.touched {
		t.order = append(t.order, index)
		e.touched = true
	}
	e.attempt = id
	if err := t.hooks.Select(ctx, e.slot, id); err != nil {
		// A failed atomic comparison means a different writer owns this
		// selection, even when they independently picked the proposed ID.
		e.conflict = errors.Is(err, ErrConflict)
		return fmt.Errorf("%s: select: %w", e.slot.Group, err)
	}
	e.slot.Current, e.attempt = id, ""
	if err := t.verify(ctx, e.slot); err != nil {
		return err
	}
	if err := t.hooks.Clean(ctx, e.slot); err != nil {
		return fmt.Errorf("%s: clean: %w", e.slot.Group, err)
	}
	return ctx.Err()
}

func (t *transaction) restore(ctx context.Context, e entry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	actual, err := t.hooks.Current(ctx, e.slot)
	if err != nil {
		return err
	}
	if actual == e.original {
		return nil
	}
	if actual != e.slot.Current && (e.attempt == "" || actual != e.attempt) {
		return ErrConflict
	}
	e.slot.Current = actual
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := t.hooks.Select(ctx, e.slot, e.original); err != nil {
		return err
	}
	e.slot.Current = e.original
	if err := t.verify(ctx, e.slot); err != nil {
		return err
	}
	return t.hooks.Clean(ctx, e.slot)
}

func (t *transaction) rollback(parent context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 35*time.Second)
	defer cancel()
	var errs []error
	for _, i := range slices.Backward(t.order) {
		e := t.entries[i]
		if e.conflict {
			continue
		}
		if err := t.restore(ctx, e); err != nil {
			errs = append(errs, fmt.Errorf("%s: rollback: %w", e.slot.Group, err))
		}
	}
	return errors.Join(errs...)
}

func (t *transaction) check(ctx context.Context, e *entry) (Status, error) {
	if err := t.verify(ctx, e.slot); err != nil {
		return Status{}, err
	}
	status, err := t.hooks.Test(ctx, e.slot)
	if err != nil {
		return Status{}, fmt.Errorf("%s: %w: %w", e.slot.Group, ErrInconclusive, err)
	}
	return status, ctx.Err()
}

var sharedRange = netip.MustParsePrefix("100.64.0.0/10")

func publicIP(ip string) (netip.Addr, error) {
	a, err := netip.ParseAddr(ip)
	a = a.Unmap()
	if err != nil || a.Zone() != "" || !a.IsGlobalUnicast() || a.IsPrivate() || sharedRange.Contains(a) {
		return netip.Addr{}, ErrInconclusive
	}
	return a, nil
}

// Run returns the final assignment, including retained healthy slots. Full
// assignment requires distinct candidate IDs and public IPs. Repair tests all
// originals first and excludes every original ID from the replacement pool.
func Run(ctx context.Context, slots []Slot, candidates []string, repair, acknowledged bool, h Hooks) (changes []Change, err error) {
	if !repair && !acknowledged {
		return nil, ErrAcknowledgement
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t, err := prepare(slots, h)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed && len(t.order) > 0 {
			if rollbackErr := t.rollback(ctx); rollbackErr != nil {
				err = errors.Join(err, rollbackErr)
			}
		}
	}()
	seen := make(map[string]bool, len(candidates))
	if repair {
		for i := range t.entries {
			e := &t.entries[i]
			seen[e.original] = true
			status, err := t.check(ctx, e)
			if err != nil {
				return nil, err
			}
			e.kept, e.ip = status.Healthy, status.IP
		}
	}
	ips := make(map[netip.Addr]bool, len(slots))
	changes = make([]Change, len(slots))
	next := 0
	for i := range t.entries {
		e := &t.entries[i]
		for !e.kept {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if next >= len(candidates) {
				return nil, fmt.Errorf("%s: %w", e.slot.Group, ErrExhausted)
			}
			id := candidates[next]
			next++
			if strings.TrimSpace(id) == "" || seen[id] {
				continue
			}
			seen[id] = true
			if err := t.change(ctx, i, id); err != nil {
				return nil, err
			}
			status, err := t.check(ctx, e)
			if err != nil {
				return nil, err
			}
			if !status.Healthy {
				continue
			}
			if !repair {
				ip, err := publicIP(status.IP)
				if err != nil {
					return nil, fmt.Errorf("%s: IP: %w", e.slot.Group, err)
				}
				if ips[ip] {
					continue
				}
				ips[ip] = true
				status.IP = ip.String()
			}
			e.kept, e.ip = true, status.IP
		}
		changes[i] = Change{Group: e.slot.Group, Listener: e.slot.Listener, Before: e.original, After: e.slot.Current, IP: e.ip}
	}
	if err := t.verifyAll(ctx, -1); err != nil {
		return nil, err
	}
	if err := h.Persist(ctx, slices.Clone(changes)); err != nil {
		return nil, fmt.Errorf("persist: %w", err)
	}
	committed = true
	return changes, nil
}
