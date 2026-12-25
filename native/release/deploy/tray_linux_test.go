package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type fakeTray struct {
	exe, owner, item, failGUI string
	managed                   bool
	starts, stops             int
}

// Model only the two private buses, the supervisor and the registered owner.
func mockTray(t *testing.T, h *host, gui string) *fakeTray {
	t.Helper()
	t.Setenv("DISPLAY", ":42")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/wrong")
	const bus = "unix:path=/synthetic/xfce"
	unit := "clash-node-tray-" + sumHex([]byte(bus))[:16] + ".service"
	put := func(name, data string) {
		if err := writeLocal(filepath.Join(h.proc, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"41", "81", "83"} {
		if err := os.Mkdir(filepath.Join(h.proc, p), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put("41/comm", "xfce4-panel\n")
	put("41/environ", "DISPLAY=:42\x00XAUTHORITY=/synthetic/auth\x00DBUS_SESSION_BUS_ADDRESS="+bus+"\x00")
	put("81/cgroup", "tray")
	put("83/cgroup", "ui")
	if err := os.Symlink(filepath.Join(gui, "node-ui"), filepath.Join(h.proc, "83/exe")); err != nil {
		t.Fatal(err)
	}
	s := &fakeTray{item: ":1.57/StatusNotifierItem"}
	start := func(exe string) {
		s.managed, s.owner, s.exe = true, ":1.57", exe
		link := filepath.Join(h.proc, "81/exe")
		_ = os.Remove(link)
		if err := os.Symlink(exe, link); err != nil {
			t.Fatal(err)
		}
	}
	start(filepath.Join(gui, "node-tray"))
	h.run = func(args ...string) (string, error) {
		last := args[len(args)-1]
		switch args[0] {
		case "desktop-file-validate":
			return "", nil
		case "gdbus":
			if args[3] != bus {
				t.Fatal("wrong desktop bus")
			}
			switch args[9] {
			case "org.freedesktop.DBus.GetNameOwner":
				if s.owner == "" {
					return "", os.ErrNotExist
				}
				return "('" + s.owner + "',)", nil
			case "org.freedesktop.DBus.NameHasOwner":
				return "(false,)", nil
			case "org.freedesktop.DBus.GetConnectionUnixProcessID":
				if last != s.owner {
					t.Fatal("PID queried by nonunique name")
				}
				return "(uint32 81,)", nil
			case "org.freedesktop.DBus.Properties.Get":
				if filepath.Dir(s.exe) == s.failGUI {
					return "(<[]>,)", nil
				}
				return "(<['" + s.item + "']>,)", nil
			}
		case "env":
			if args[1] != "DBUS_SESSION_BUS_ADDRESS=unix:path="+os.Getenv("XDG_RUNTIME_DIR")+"/bus" || args[3] != "--user" {
				t.Fatal("wrong user manager")
			}
			if args[2] == "systemd-run" {
				for _, v := range []string{"DISPLAY=:42", "XAUTHORITY=/synthetic/auth", "DBUS_SESSION_BUS_ADDRESS=" + bus} {
					if !slices.Contains(args, "--setenv="+v) {
						t.Fatal("lost XFCE environment")
					}
				}
				s.starts++
				start(last)
				return "", nil
			}
			if args[2] != "systemctl" || last != unit {
				t.Fatal("wrong unit")
			}
			switch args[4] {
			case "show":
				if !s.managed {
					return "LoadState=not-found\n", os.ErrNotExist
				}
				pid := 0
				if s.owner != "" {
					pid = 81
				}
				return fmt.Sprintf("LoadState=loaded\nActiveState=active\nMainPID=%d\nExecStart={ path=%s ; }\n", pid, s.exe), nil
			case "stop":
				s.stops++
				s.managed, s.owner = false, ""
				return "", os.Remove(filepath.Join(h.proc, "81/exe"))
			}
		}
		t.Fatal("unexpected command")
		return "", os.ErrInvalid
	}
	return s
}

func TestTraySessionAndOwnership(t *testing.T) {
	h := testHost(t)
	gui := filepath.Join(h.releases, "2.2.0")
	if running, _, err := h.trayState(gui); err != nil || running {
		t.Fatal("headless fixture requires a bus")
	}
	s := mockTray(t, h, gui)
	if !h.trayReady(gui) {
		t.Fatal("registration not recognized")
	}
	s.item = ":1.570/StatusNotifierItem"
	if h.trayReady(gui) {
		t.Fatal("accepted similar owner")
	}
	s.item = trayName
	s.exe = filepath.Join(gui, "node-ui")
	if h.closeTray(gui) == nil || s.stops != 0 {
		t.Fatal("stopped wrong executable")
	}
	s.exe = filepath.Join(gui, "node-tray")
	if err := writeLocal(filepath.Join(h.proc, "83/cgroup"), []byte("tray"), 0600); err != nil {
		t.Fatal(err)
	}
	if h.closeTray(gui) == nil || s.stops != 0 {
		t.Fatal("stopped a shared window")
	}
	s.owner = ""
	if run, restarting, err := h.trayState(gui); err != nil || !run || !restarting {
		t.Fatal("lost pending restart")
	}
	if err := h.closeTray(gui); err != nil || s.stops != 1 {
		t.Fatal("supervisor not stopped")
	}
	if err := writeLocal(filepath.Join(h.proc, "83/cgroup"), []byte("ui"), 0600); err != nil {
		t.Fatal(err)
	}
	if h.launch(gui) != nil || h.launch(gui) != nil || s.starts != 1 {
		t.Fatal("reconnect was not idempotent")
	}
	s.managed = false
	h.terminate = func(pid int, owned func() bool) error {
		if pid != 81 || !owned() {
			t.Fatal("wrong unmanaged owner")
		}
		s.owner = ":1.61"
		if owned() {
			t.Fatal("ownership change was ignored")
		}
		s.owner = ""
		return nil
	}
	if err := h.closeTray(gui); err != nil || s.owner != "" || s.stops != 1 {
		t.Fatal("unmanaged close failed")
	}
}
