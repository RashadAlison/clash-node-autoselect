//go:build linux && cgo && linuxservice

package backend

import (
	"context"
	"errors"
	"os"
	"os/user"
	"testing"
	"time"
)

func TestGuardAccount(t *testing.T) {
	const exe = "/opt/test/node-agent"
	const home = "/home/demo"
	marker := exe + "\n" + home + "\n"
	if got, e := parseOwner(marker, exe); e != nil || got != home {
		t.Fatal("matching handover record rejected")
	}
	for _, bad := range []string{"", "other\n" + home + "\n", exe + "\nrelative\n", marker + "extra", marker[:len(marker)-1]} {
		if _, e := parseOwner(bad, exe); e == nil {
			t.Fatal("accepted a malformed or mismatched handover record")
		}
	}
	account := user.User{Username: "demo", Uid: "1001", Gid: "1001", HomeDir: home}
	lookup := func(name string) (*user.User, error) { return &account, nil }
	if name, e := guardOwner(home, lookup); e != nil || name != "demo" {
		t.Fatal("matching deployment account rejected")
	}
	for _, bad := range []string{"/root", "/home/demo/../demo", "/home/-demo", "/home/other", "/tmp/demo"} {
		if _, e := guardOwner(bad, lookup); e == nil {
			t.Fatal("invalid deployment home accepted")
		}
	}
	account.HomeDir = "/tmp/demo"
	if _, e := guardOwner(home, lookup); e == nil {
		t.Fatal("mismatched account record accepted")
	}
	account.HomeDir, account.Uid = home, "0"
	if _, e := guardOwner(home, lookup); e == nil {
		t.Fatal("privileged account accepted")
	}
}

func TestSupervisor(t *testing.T) {
	for _, mode := range []string{"auth", "offline", "busy", "working", "restore", "fallback", "late-auth"} {
		t.Run(mode, func(t *testing.T) {
			locked := false
			owners, parents := 0, 0
			s := supervisor{online: func() bool { return mode != "offline" }, blocked: func() bool { return mode == "busy" },
				alive: func(context.Context) error {
					if mode == "auth" || owners > 0 && mode == "late-auth" {
						return authFailed
					}
					if owners > 0 && mode == "restore" || parents > 0 {
						return nil
					}
					return controllerDown
				},
				lock: func(fn func() error) error { locked = true; defer func() { locked = false }(); return fn() },
				owner: func(context.Context) error {
					if locked {
						t.Fatal("helper lock inversion")
					}
					owners++
					return nil
				},
				recycle: func(context.Context) error {
					if locked {
						t.Fatal("fallback lock inversion")
					}
					parents++
					return nil
				},
				egress: func(context.Context) bool { return mode == "working" || parents > 0 }}
			for j := range 8 {
				_ = s.tick(t.Context(), time.Now().Add(time.Duration(j)*time.Second))
				if j < 2 && owners != 0 {
					t.Fatal("premature restart")
				}
			}
			expected := mode == "restore" || mode == "fallback" || mode == "late-auth"
			if (owners == 1) != expected || (parents == 1) != (mode == "fallback") {
				t.Fatal(owners, parents)
			}
		})
	}
}
func TestCPAURL(t *testing.T) {
	p := t.TempDir() + "/c"
	for _, u := range []string{"http://127.0.0.1:8317/v1", "https://127.0.0.1:8317/", "http://localhost:8317/", "http://user@127.0.0.1:8317/v1", "http://127.0.0.1:8317/v1?k=1", "http://[::1]:8317"} {
		_ = os.WriteFile(p, []byte(`{"cpa_base_url":"`+u+`"}`), 0600)
		_, e := cpaIP(p)
		if (e == nil) != (u == "http://127.0.0.1:8317/v1") {
			t.Fatal(u)
		}
	}
}

func TestSecretRotation(t *testing.T) {
	c := new(secretCache)
	p := t.TempDir() + "/settings"
	for _, value := range []string{"alpha", "bravo", "bravo", "delta"} {
		if e := os.WriteFile(p, []byte("secret: "+value), 0600); e != nil {
			t.Fatal(e)
		}
		for range 2 {
			v, e := c.get(p)
			if v != value || e != nil {
				t.Fatal("stale secret")
			}
		}
	}
	if e := os.WriteFile(p, []byte("secret: one\nsecret: two"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := c.get(p); !errors.Is(e, authFailed) {
		t.Fatal("duplicate accepted")
	}
}
