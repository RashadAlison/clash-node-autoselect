package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/internal/localfile"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"
)

// The desktop host has its own private directory. Configuration may tune the
// policy, but must never redirect the lock, credentials or transaction journal.
func desktopConfig(dir string) (Config, error) {
	defaults := desktopDefaults(dir)
	c, err := readConfig(filepath.Join(dir, "desktop.json"), defaults)
	if err != nil {
		return Config{}, err
	}
	if c.State != defaults.State || c.Selections != defaults.Selections || c.Lock != defaults.Lock ||
		c.Clash != defaults.Clash || c.CPAKey != defaults.CPAKey || c.AuthDir != defaults.AuthDir ||
		c.Trigger != defaults.Trigger || c.CPALog != defaults.CPALog || c.Canary != nil || len(c.Exits) != 0 || !c.Skip {
		return Config{}, errors.New("桌面宿主仅支持独立目录和标准节点优选")
	}
	return c, nil
}

// A clean installation starts from the controller's actual choices. Never
// manufacture a replacement state after corruption or an interrupted switch.
func (a *Agent) prepareDesktop(ctx context.Context, m healthBackend) error {
	s, err := loadState(a.c.State)
	if os.IsNotExist(err) {
		if exists(a.journal()) || exists(a.c.Selections) {
			return pendingRestore
		}
		if a.readOnly {
			a.preview = true
			return nil
		}
		if !a.online() || a.c.blocked() {
			return offline
		}
		i, err := a.inventory(ctx)
		if err != nil {
			return err
		}
		if !slices.Contains(i.Names, i.Current) {
			return changed
		}
		s = &State{Observed: i.Choices, Current: i.Current, Selected: i.Current, Linked: true}
		// Persist the baseline first. If interrupted, the next launch can
		// regenerate the snapshot, without discarding a journal.
		if err = s.save(a.c.State); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	a.line.observe(a.line.token(), Inventory{Current: s.Current, Choices: s.Observed})
	if err := a.store.append(manualHistory(s), nil); err != nil {
		return err
	}
	if a.readOnly {
		return nil
	}
	if s.Current == "" || len(s.Observed) == 0 {
		return pendingRestore
	}
	if exists(a.c.Selections) {
		raw, err := localfile.Read(a.c.Selections, 4<<20)
		var choices map[string]string
		if err != nil || json.Unmarshal(raw, &choices) != nil || len(choices) == 0 {
			return pendingRestore
		}
		for group, choice := range choices {
			if group == "" || choice == "" {
				return pendingRestore
			}
		}
	}
	if !a.online() || a.c.blocked() {
		return offline
	}
	if exists(a.journal()) {
		if err := m.alive(ctx); err != nil {
			return err
		}
	}
	if err := a.repair(ctx, s); err != nil {
		return err
	}
	i, err := a.inventory(ctx)
	if err != nil {
		return err
	}
	if !exists(a.c.Selections) {
		if _, err = a.check(ctx, i.Choices); err != nil {
			return err
		}
		return a.snapshot(i)
	}
	return nil
}

func manualHistory(s *State) []Event {
	events := []Event{}
	for _, v := range s.Manual {
		if v.New != "" {
			events = append(events, Event{int64(v.At), v.Old, v.New, "手动切换", "用户确认", "成功"})
		}
	}
	return events
}

// One host survives window close. The owner lock covers the whole session;
// individual transactions still take the normal short-lived selector lock.
func (a *Agent) desktopSession(ctx context.Context, m healthBackend, in io.Reader, out io.Writer) error {
	serve := func(ctx context.Context) error { return a.control().Serve(ctx, in, out) }
	if a.readOnly {
		if err := a.prepareDesktop(ctx, m); err != nil {
			return err
		}
		return a.runService(ctx, m, serve, nil)
	}
	return localfile.WithLock(filepath.Join(a.c.home, "owner.lock"), func() error {
		prepare := func(ctx context.Context) error {
			return a.c.withLock(func() error { return a.prepareDesktop(ctx, m) })
		}
		err := prepare(ctx)
		if err == nil {
			return a.runService(ctx, m, serve, nil)
		}
		if !retryStartup(err) {
			return err
		}
		return a.waitForController(ctx, m, prepare, in, out)
	})
}

func retryStartup(err error) bool {
	return errors.Is(err, offline) || errors.Is(err, controllerDown) || errors.Is(err, context.DeadlineExceeded)
}

// Login can precede Wi-Fi or Mihomo. Keep reading the parent pipe so that EOF
// still releases ownership. Publish the handler only after recovery and queue
// startup, never an agent with partially initialized state.
func (a *Agent) waitForController(ctx context.Context, m healthBackend, prepare func(context.Context) error, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var active atomic.Pointer[control.Server]
	done := make(chan error, 1)
	go func() {
		defer cancel()
		for wait(ctx, 2*time.Second) {
			err := prepare(ctx)
			if retryStartup(err) {
				continue
			}
			if err == nil {
				err = a.runService(ctx, m, func(ctx context.Context) error {
					server := a.control()
					active.Store(&server)
					<-ctx.Done()
					return nil
				}, nil)
			}
			done <- err
			return
		}
		done <- nil
	}()
	pipe := control.Server{SafeErrors: desktopErrors, Handle: func(ctx context.Context, r control.Request) (control.Reply, error) {
		if server := active.Load(); server != nil {
			return server.Handle(ctx, r)
		}
		return nil, controllerDown
	}}
	err := pipe.Serve(ctx, in, out)
	cancel()
	if workerErr := <-done; workerErr != nil {
		return workerErr
	}
	return err
}
