package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesktopUpgradeAndRecovery(t *testing.T) {
	h := testHost(t)
	const version = "2.2.0"
	base := filepath.Join(h.releases, version)
	testPackage(t, h, base)
	s := mockTray(t, h, base)
	entries := h.desktopEntries()
	for _, item := range entries {
		if err := os.MkdirAll(filepath.Dir(item.path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.launchers(version, base, true); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	var sums strings.Builder
	for _, name := range desktopFiles {
		data := []byte("new " + name)
		if err := writeLocal(filepath.Join(folder, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		sums.WriteString(sumHex(data) + "  " + name + "\n")
	}
	if err := writeLocal(filepath.Join(folder, "SHA256SUMS"), []byte(sums.String()), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		gui, err := h.location(version)
		if err != nil || gui != want || h.launchers(version, want, false) != nil || !h.trayReady(want) {
			t.Fatal("wrong desktop or tray after update")
		}
	}

	// The first launcher has already switched when the second write fails.
	write := h.write
	h.write = func(path string, data []byte, mode os.FileMode) error {
		if path == entries[1].path {
			h.write = write
			return os.ErrPermission
		}
		return write(path, data, mode)
	}
	if _, _, err := h.updateDesktop(version, folder); !errors.Is(err, os.ErrPermission) {
		t.Fatal("partial installation accepted")
	}
	check(base)
	dest, backup, err := h.updateDesktop(version, folder)
	if err != nil || dest == base {
		t.Fatal("desktop not updated", err)
	}
	check(dest)
	original, _ := os.ReadFile(filepath.Join(base, "tray.desktop"))
	if got, e := h.privateRecordFile(backup, "000"); e != nil || !bytes.Equal(got, original) {
		t.Fatal("launcher backup mismatch")
	}
	if _, err = h.privateRecordFile(backup, "manifest.json"); err != nil {
		t.Fatal("missing private backup receipt")
	}

	h.interrupted = func() bool { return filepath.Dir(s.exe) == base }
	if _, _, err = h.updateDesktop(version, base); !errors.Is(err, errDesktopInterrupted) {
		t.Fatal("update ignored interruption after tray startup")
	}
	check(dest)
	h.interrupted = func() bool { return false }

	// A failed panel registration also restores both launchers and the tray.
	s.failGUI = base
	if _, _, err = h.updateDesktop(version, base); err == nil {
		t.Fatal("unregistered tray accepted")
	}
	check(dest)
	if err = h.closeTray(dest); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.updateDesktop(version, base); err != nil || s.owner != "" {
		t.Fatal("exited tray was started")
	}
	// Opting in must also avoid accumulating desktop packages and backups.
	if err = writeLocal(filepath.Join(h.state, "current-only"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, b, e := h.updateDesktop(version, folder); e != nil || b != "" {
		t.Fatal("unexpected persistent backup", e)
	}
	if _, b, e := h.updateDesktop(version, base); e != nil || b != "" || !absent(dest) {
		t.Fatal("stale desktop", e)
	}
	if _, _, e := h.updateDesktop(version, folder); e != nil {
		t.Fatal(e)
	}
	// A window from the overlay can outlive the tray.
	if err = os.Symlink(filepath.Join(dest, "node-ui"), filepath.Join(h.proc, "81/exe")); err != nil {
		t.Fatal(err)
	}
	if _, _, e := h.updateDesktop(version, base); e != nil || !onlyReleaseFiles(dest, desktopFiles) {
		t.Fatal("removed a running desktop", e)
	}
	if err = writeLocal(filepath.Join(dest, "node-ui"), []byte("modified"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = h.stageDesktop(version, folder); err == nil {
		t.Fatal("changed overlay accepted")
	}
	if err = writeLocal(filepath.Join(folder, "node-tray"), []byte("modified"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = h.stageDesktop(version, folder); err == nil {
		t.Fatal("incorrect checksums accepted")
	}
}
