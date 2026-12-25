package backend

import (
	"bytes"
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/internal/localfile"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopConfig(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "desktop.json")
	for _, invalid := range []string{
		`{"lock_file":"~/other.lock"}`, `{"selections_file":"~/other.json"}`, `{"state_file":"~/other.json"}`,
		`{"clash_config":"~/other"}`, `{"controller_url":"http://outside.invalid"}`,
		`{"skip_unpinned_codex_canary":false}`, `{"exit_pool":[{}]}`, `{"primary_codex_canary":{}}`,
	} {
		if err := os.WriteFile(file, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := desktopConfig(dir); err == nil {
			t.Errorf("accepted unsafe desktop config %s", invalid)
		}
	}
	if err := os.WriteFile(file, []byte(`{"groups":["Demo"],"candidate_regex":"Demo"}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := desktopConfig(dir)
	if err != nil || c.Groups[0] != "Demo" || !c.supported() || !c.re.MatchString("JP Demo") || c.Lock != filepath.Join(dir, "run.lock") {
		t.Fatal("desktop config did not preserve policy and private paths", err)
	}
}

// Use the same fake controller as the selector tests. The host owns a different
// queue and a fresh private directory, without a previous Linux installation.
func desktopFixture(t *testing.T) (*Agent, *sim) {
	t.Helper()
	fixture, m := makeTest(t)
	c := desktopDefaults(t.TempDir())
	c.Groups, c.Source, c.re = fixture.c.Groups, fixture.c.Source, fixture.c.re
	m.c = c
	return &Agent{line: &lineHealth{}, c: c, m: m, online: func() bool { return true }, store: newMemoryHistory()}, m
}

func TestDesktopFirstRun(t *testing.T) {
	a, m := desktopFixture(t)
	status := "{\"v\":1,\"op\":\"status\"}\n"
	var reply bytes.Buffer
	a.readOnly = true
	if err := a.desktopSession(t.Context(), m, strings.NewReader(status), &reply); err != nil {
		t.Fatal(err)
	}
	var r struct {
		OK, Monitoring    bool
		Current, Revision string
	}
	if json.Unmarshal(reply.Bytes(), &r) != nil || !r.OK || r.Current != "A" || r.Monitoring || len(r.Revision) != 64 {
		t.Fatal("invalid read-only preview")
	}
	if list, err := os.ReadDir(a.c.home); err != nil || len(list) != 0 || len(m.writes) != 0 {
		t.Fatal("preview mutated its environment")
	}
	a.readOnly = false
	reply.Reset()
	if err := a.desktopSession(t.Context(), m, strings.NewReader(status), &reply); err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(reply.Bytes(), &r) != nil || !r.OK || !r.Monitoring || r.Current != "A" {
		t.Fatal("missing managed status")
	}
	if !exists(a.c.Selections) || mustState(t, a).Observed["main"] != "A" || len(m.writes) != 0 {
		t.Fatal("first run changed the controller or missed the baseline")
	}
	switchReq := "{\"v\":1,\"op\":\"switch\",\"target\":\"B\",\"revision\":\"" + r.Revision + "\"}\n"
	reply.Reset()
	if err := a.desktopSession(t.Context(), m, strings.NewReader(switchReq), &reply); err != nil {
		t.Fatal(err)
	}
	if mustState(t, a).Current != "B" {
		t.Fatal("managed session did not commit")
	}
	// Simulate a host restart, keeping only the durable files.
	a.store = newMemoryHistory()
	if err := a.desktopSession(t.Context(), m, strings.NewReader(""), io.Discard); err != nil {
		t.Fatal(err)
	}
	events, err := a.store.events()
	if err != nil || len(events) != 1 || events[0].New != "B" || mustState(t, a).Hold <= now() {
		t.Fatal("lost manual hold or history")
	}
}

func TestDesktopStartupGuards(t *testing.T) {
	for _, tc := range []string{"owner", "transaction", "offline", "maintenance", "damaged", "orphan", "snapshot"} {
		t.Run(tc, func(t *testing.T) {
			a, m := desktopFixture(t)
			var want error
			var lock string
			switch tc {
			case "owner":
				lock = filepath.Join(a.c.home, "owner.lock")
			case "transaction":
				lock = a.c.Lock
			case "offline":
				a.online = func() bool { return false }
			case "maintenance":
				if err := os.WriteFile(a.c.marker, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "damaged":
				if err := os.WriteFile(a.c.State, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "orphan", "snapshot":
				path := a.journal()
				if tc == "snapshot" {
					path = a.c.Selections
				}
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				want = pendingRestore
			}
			run := func() error { return a.desktopSession(context.Background(), m, strings.NewReader(""), io.Discard) }
			var err error
			if lock != "" {
				want = lockBusy
				err = localfile.WithLock(lock, run)
			} else {
				err = run()
			}
			if tc == "offline" && err == nil && !exists(a.c.State) && len(m.writes) == 0 {
				return
			}
			if err == nil || want != nil && !errors.Is(err, want) || len(m.writes) > 0 {
				t.Fatal("startup guard failed", err)
			}
			if tc == "damaged" {
				if b, err := os.ReadFile(a.c.State); err != nil || string(b) != "{" {
					t.Fatal("damaged state overwritten")
				}
			} else if exists(a.c.State) {
				t.Fatal("created a fresh state despite startup guard")
			}
		})
	}
}

func TestDesktopWaitsForNetwork(t *testing.T) {
	a, m := desktopFixture(t)
	var online atomic.Bool
	a.online = online.Load
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	input, requests := io.Pipe()
	responses, output := io.Pipe()
	defer requests.Close()
	defer responses.Close()
	done := make(chan error, 1)
	go func() {
		err := a.desktopSession(ctx, m, input, output)
		input.CloseWithError(err)
		output.CloseWithError(err)
		done <- err
	}()
	encode, decode := json.NewEncoder(requests), json.NewDecoder(responses)
	call := func(r control.Request) bool {
		t.Helper()
		var result struct{ OK bool }
		if err := encode.Encode(r); err != nil {
			t.Fatal(err)
		}
		if err := decode.Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result.OK
	}
	if call(control.Request{V: 1, Op: "switch", Target: "B", Revision: strings.Repeat("a", 64)}) || exists(a.c.State) {
		t.Fatal("a write was admitted before readiness")
	}
	online.Store(true)
	for !call(control.Request{V: 1, Op: "status"}) {
		if !wait(ctx, 100*time.Millisecond) {
			t.Fatal(ctx.Err())
		}
	}
	if !exists(a.c.Selections) || mustState(t, a).Current != "A" {
		t.Fatal("failed to initialize after reconnect")
	}
	requests.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := localfile.WithLock(filepath.Join(a.c.home, "owner.lock"), func() error { return nil }); err != nil {
		t.Fatal("owner lock leaked")
	}
}

func TestDesktopRefusesBrokenRecoveryFiles(t *testing.T) {
	for _, tc := range []string{"empty state", "broken snapshot", "empty choice"} {
		t.Run(tc, func(t *testing.T) {
			a, m := desktopFixture(t)
			run := func() error { return a.desktopSession(t.Context(), m, strings.NewReader(""), io.Discard) }
			if err := run(); err != nil {
				t.Fatal(err)
			}
			path, data := a.c.Selections, "{"
			switch tc {
			case "empty state":
				path, data = a.c.State, "{}"
			case "empty choice":
				data = `{"main":""}`
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := run(); !errors.Is(err, pendingRestore) || len(m.writes) != 0 {
				t.Fatal("accepted invalid recovery data", err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != data {
				t.Fatal("overwrote recovery evidence")
			}
		})
	}
}
