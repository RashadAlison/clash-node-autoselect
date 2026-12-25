package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The same fixture represents a built package or, without SHA256SUMS, an installation.
func testPackage(t *testing.T, h *host, folder string) map[string]string {
	t.Helper()
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	version := filepath.Base(folder)
	hashes := make(map[string]string)
	var sums strings.Builder
	for _, name := range releaseFiles {
		data := []byte(name + " " + version)
		mode := os.FileMode(0600)
		if releaseExecutable(name) {
			mode = 0700
		}
		if strings.HasSuffix(name, ".service") || strings.HasSuffix(name, ".desktop") {
			var err error
			data, err = h.render(name, version)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(folder, name), data, mode); err != nil {
			t.Fatal(err)
		}
		hashes[name] = sumHex(data)
		sums.WriteString(hashes[name] + "  ./" + name + "\n")
	}
	if err := os.WriteFile(filepath.Join(folder, "SHA256SUMS"), []byte(sums.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return hashes
}

func TestStageVerifiedFiles(t *testing.T) {
	h := testHost(t)
	folder := filepath.Join(h.root, "2.2.0")
	dest := filepath.Join(h.releases, "2.2.0")
	hashes := testPackage(t, h, folder)
	h.run = func(args ...string) (string, error) {
		switch {
		case args[1] == "--version":
			return filepath.Base(filepath.Dir(args[0])) + "\n", nil
		case args[0] == "systemd-analyze" && args[1] == "verify":
			return "", nil
		case args[0] == "sudo" && args[2] == "install" && strings.HasPrefix(args[len(args)-1], h.root+"/"):
			return "", os.MkdirAll(args[len(args)-1], 0755)
		default:
			t.Fatalf("unexpected command %q", args)
			return "", os.ErrInvalid
		}
	}
	if err := h.stage(folder, hashes); err != nil {
		t.Fatal(err)
	}
	if got, err := h.installed("2.2.0", hashes); err != nil || !maps.Equal(got, hashes) {
		t.Fatal("invalid staging", err)
	}
	h.write = func(string, []byte, os.FileMode) error { t.Fatal("rewrote installed file"); return os.ErrInvalid }
	if err := h.stage(folder, hashes); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "node-agent"), nil, 0700); err != nil {
		t.Fatal(err)
	}
	if h.checkStage(folder, hashes) == nil {
		t.Fatal("conflicting staged file accepted")
	}
	if _, err := h.installed("2.2.0", hashes); err == nil {
		t.Fatal("installed file change ignored")
	}
	h.username = "different"
	if _, err := h.candidate(folder); err == nil {
		t.Fatal("wrong service account accepted")
	}
	h.username = "demo"
	src := filepath.Join(folder, "node-agent")
	if err := os.Rename(src, src+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(src+".saved", src); err != nil {
		t.Fatal(err)
	}
	if _, err := h.candidate(folder); err == nil {
		t.Fatal("symlink package member accepted")
	}
}

func TestKeepUnrecognizedOrRunningRelease(t *testing.T) {
	h := testHost(t)
	h.run = func(args ...string) (string, error) {
		if len(args) != 2 || args[1] != "--version" {
			t.Fatal("unexpected cleanup command")
		}
		return filepath.Base(filepath.Dir(args[0])), nil
	}
	dir := filepath.Join(h.releases, "2.1.0")
	old := release{"2.1.0", testPackage(t, h, dir), "2.1.0", false}
	current := record{"2.2.0", testPackage(t, h, filepath.Join(h.releases, "2.2.0")), nil}
	if err := h.save(current); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.owner, h.ownerContent(current.Current), 0644); err != nil {
		t.Fatal(err)
	}
	// The staged directory should never contain a ninth file, even a checksum.
	if h.retire(old, current) == nil {
		t.Fatal("unexpected file did not prevent cleanup")
	}
	if err := os.Remove(filepath.Join(dir, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	proc := filepath.Join(h.proc, "100")
	if err := os.Mkdir(proc, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "node-ui"), filepath.Join(proc, "exe")); err != nil {
		t.Fatal(err)
	}
	if h.retire(old, current) == nil || !onlyReleaseFiles(dir, releaseFiles) {
		t.Fatal("running UI did not prevent cleanup")
	}
}
