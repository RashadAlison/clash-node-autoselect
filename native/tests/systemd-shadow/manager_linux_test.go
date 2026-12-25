package main

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"
)

func rejects(t *testing.T, act func()) {
	t.Helper()
	defer func() {
		if _, ok := recover().(failure); !ok {
			t.Fatal("unsafe operation was not rejected")
		}
	}()
	act()
}

func TestOnlyOwnedFixtureCanBeSignalledOrStopped(t *testing.T) {
	var actions []string
	f := fixture{name: "node-shadow-fixture-" + id(), description: "ours", started: true}
	description := "other"
	f.invoke = func(tool string, args ...string) ([]byte, error) {
		if tool != ctl || args[0] != "--user" || args[len(args)-1] != f.name+".service" {
			t.Fatal("unsafe command")
		}
		if args[1] == "show" {
			return []byte("Description=" + description + "\nTransient=yes\nMainPID=77"), nil
		}
		actions = append(actions, args[1])
		return nil, nil
	}
	rejects(t, f.stop)
	description = "ours"
	rejects(t, func() { f.interrupt(78, "TERM") })
	f.stop()
	if len(actions) != 1 || actions[0] != "stop" {
		t.Fatal("incorrect cleanup")
	}
}

func TestGuardCannotRecreateMarker(t *testing.T) {
	runtime := t.TempDir()
	parent, err := os.MkdirTemp(runtime, "node-shadow-")
	require(err == nil, "cannot create test workspace")
	f := newFixture(parent, runtime, "errors", "")
	require(os.Mkdir(f.runtime, 0700) == nil, "cannot create test runtime")
	t.Chdir(f.root)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, want := range []int{0, 23, 23, 0} {
		if stub(ctx, runtime, f.name) != want {
			t.Fatal("wrong guard exit sequence")
		}
	}
	require(os.Remove(f.runtime+"/marker") == nil, "cannot remove marker")
	rejects(t, func() { stub(ctx, runtime, f.name) })
}

func TestInventoryOnly(t *testing.T) {
	checkPolicy("../../release/clash-native.service.in", false)
	checkPolicy("../../release/clash-native-guard.service.in", true)
	var c controller
	for _, path := range []string{"/proxies", "/providers/proxies"} {
		c.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	require(c.readOnly(), "missing inventory")
	c.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PUT", "/proxies", nil))
	require(!c.readOnly(), "mutation went unnoticed")
}
