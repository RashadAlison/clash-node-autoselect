//go:build linux && cgo && linuxservice

package backend

import (
	"clash-node-autoselect/native/policy"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestServiceMemoryLimit(t *testing.T) {
	previous := debug.SetMemoryLimit(14 << 20)
	defer debug.SetMemoryLimit(previous)
	t.Setenv("GOMEMLIMIT", "14MiB")
	defaultMemoryLimit()
	if got := debug.SetMemoryLimit(-1); got != 14<<20 {
		t.Fatalf("guard memory budget overwritten: %d", got)
	}
	t.Setenv("GOMEMLIMIT", "")
	defaultMemoryLimit()
	if got := debug.SetMemoryLimit(-1); got != 23<<20 {
		t.Fatalf("default budget: %d", got)
	}
}

func TestCPAPaths(t *testing.T) {
	home := t.TempDir()
	c := linuxDefaults(home)
	if c.AuthDir != home+"/.config/cli-proxy-api/auths" || c.CPALog != home+"/.local/state/cli-proxy-api/main.log" {
		t.Fatal("unexpected gateway paths")
	}
	path := filepath.Join(home, "config")
	if e := os.WriteFile(path, []byte(`{"cpa_log_file":"~/gateway/main.log","cpa_auth_dir":"~/gateway/auths"}`), 0600); e != nil {
		t.Fatal(e)
	}
	c, e := readConfig(path, linuxDefaults(home))
	if e != nil || c.CPALog != home+"/gateway/main.log" || c.AuthDir != home+"/gateway/auths" {
		t.Fatal("custom paths did not resolve relative to deployment home", e)
	}
}

func TestSocket(t *testing.T) {
	a, _ := makeTest(t)
	dir, e := os.MkdirTemp("", "node-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	path := dir + "/control"
	l, e := listen(path)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.serve(ctx, l) }()
	for _, op := range []string{"status", "delay", "probe", "speed", "full", "recover"} {
		c, e := net.Dial("unix", path)
		if e != nil {
			t.Fatal(e)
		}
		c.SetDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(c).Encode(reply{"v": 1, "op": op})
		var result reply
		e = json.NewDecoder(c).Decode(&result)
		c.Close()
		if e != nil || result["ok"] != (op == "status") {
			t.Fatal(e, result)
		}
	}
	cancel()
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	_ = os.Chmod(dir, 0755)
	if _, e = listen(path); e == nil {
		t.Fatal("unsafe socket directory")
	}
}
func TestPressure(t *testing.T) {
	a, f := makeTest(t)
	before := runtime.NumGoroutine()
	list, _ := os.ReadDir("/proc/self/fd")
	for j := 0; j < 400; j++ {
		r, e := a.status(t.Context())
		if e != nil || r["current"] != "A" {
			t.Fatal(e)
		}
		if j%10 == 0 {
			i, _ := f.Inventory(t.Context())
			if _, e = a.short(t.Context(), i, mustState(t, a), i.Names, 2); e != nil {
				t.Fatal(e)
			}
		}
	}
	live, _ := os.ReadDir("/proc/self/fd")
	if len(live) > len(list)+2 || runtime.NumGoroutine() > before+3 || f.active.Load() != 0 || strings.TrimSpace(a.c.Mode) == "" {
		t.Fatal("possible leak")
	}
}

func TestFileTriggerAndMigration(t *testing.T) {
	a, f := makeTest(t)
	a.c.Trigger = t.TempDir() + "/trigger"
	for _, b := range []string{"bad", `{"category":"primary","count":1,"timestamp":3}`, `{"category":"other"}`} {
		_ = os.WriteFile(a.c.Trigger, []byte(b), 0600)
		if a.trigger(t.Context()) == nil {
			t.Fatal("invalid trigger")
		}
	}
	f.health = "network"
	_ = os.WriteFile(a.c.Trigger, []byte(`{"category":"gemini","count":3}`), 0600)
	if e := a.trigger(t.Context()); e != nil || len(f.writes) != 0 {
		t.Fatal("unrelated trigger disturbed primary", e)
	}
	s := mustState(t, a)
	s.Hold = now() + 1000
	s.Blacklist["B"] = now() + 130
	s.Isolation = map[string]policy.Isolation{"B": {Level: 3, At: now()}}
	s.History = map[string][]policy.History{"B": {{Timestamp: now(), RawScore: 345, MedianMS: 50, SuccessRate: .8}}}
	if e := s.save(a.c.State); e != nil {
		t.Fatal(e)
	}
	_ = os.WriteFile(a.c.Trigger, []byte(`{"category":"primary","count":3}`), 0600)
	if e := a.trigger(t.Context()); e != nil || exists(a.c.Trigger) {
		t.Fatal(e)
	}
	after := mustState(t, a)
	if after.Current != "C" || after.Isolation["B"].Level != 3 || after.History["B"][0].MedianMS != 50 {
		t.Fatal("migration lost")
	}
}

func testHistory(t *testing.T, dir string) history {
	t.Helper()
	db, err := openStore(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}
