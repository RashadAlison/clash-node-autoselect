//go:build linux || darwin

package localfile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPrivateDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "state")
	if PrivateDir(dir) {
		t.Fatal("missing directory accepted")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if !PrivateDir(dir) {
		t.Fatal("owner-only directory rejected")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if PrivateDir(link) || PrivateDir(link+"/") {
		t.Fatal("followed a directory symlink")
	}
	for _, mode := range []os.FileMode{0750, 0701, 0500} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if PrivateDir(dir) {
			t.Fatalf("accepted directory with mode %o", mode)
		}
	}
}

func TestUnixPrivacy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private")
	if err := os.WriteFile(path, []byte("  fixture\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if k, err := PrivateKey(path); err != nil || k != "fixture" {
		t.Fatal("owner-only data rejected")
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	if k, err := PrivateKey(path); err == nil || k != "" {
		t.Fatal("group-readable data accepted")
	}
	if err := Persist(path, nil, true); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "lock")
	if err := WithLock(lock, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, lock} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("new file is not owner-only")
		}
	}
}

func TestNonblockingFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path, 1); err == nil {
		t.Fatal("FIFO accepted")
	}
	if err := WithLock(path, func() error { t.Fatal("FIFO locked"); return nil }); err == nil {
		t.Fatal("FIFO lock accepted")
	}
}
