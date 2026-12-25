package localfile

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestReadBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input")
	if _, err := Read(path, 1); !os.IsNotExist(err) {
		t.Fatalf("missing input: %v", err)
	}
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cap := range []int64{-1, 0, 2, 3, 4, math.MaxInt64} {
		data, err := Read(path, cap)
		if cap < 3 && (err == nil || len(data) != 0) || cap >= 3 && (err != nil || string(data) != "abc") {
			t.Fatalf("unexpected result for limit %d", cap)
		}
	}
	if _, err := Read(filepath.Dir(path), 1<<16); err == nil {
		t.Fatal("directory accepted")
	}
}

func TestPersistReplacesCompleteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	for i, durable := range []bool{false, true} {
		if err := Persist(path, []int{i}, durable); err != nil {
			t.Fatal(err)
		}
	}
	if err := Persist(path, make(chan int), true); err == nil {
		t.Fatal("invalid payload accepted")
	}
	got, err := Read(path, 3)
	if err != nil || string(got) != "[1]" {
		t.Fatal("failed write changed the last complete version")
	}
	if err := Persist(dir, []int{2}, true); err == nil {
		t.Fatal("directory overwritten")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("temporary files were not removed")
	}
}

func TestNoFollow(t *testing.T) {
	dir := t.TempDir()
	path, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("Windows symlink privilege unavailable")
		}
		t.Fatal(err)
	}
	if _, err := Read(link, 100); err == nil {
		t.Fatal("symlink read")
	}
	if _, err := PrivateKey(link); err == nil {
		t.Fatal("symlink used as a private file")
	}
	if err := Persist(link, nil, true); err == nil {
		t.Fatal("symlink replaced")
	}
	if err := WithLock(link, func() error { t.Fatal("locked through symlink"); return nil }); err == nil {
		t.Fatal("symlink lock accepted")
	}
}

func TestPrivateKeyContent(t *testing.T) {
	for _, invalid := range []string{"", "  \n", "first\nsecond", "first\rsecond", strings.Repeat("x", (16<<10)+1)} {
		path := filepath.Join(t.TempDir(), "fixture")
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if value, err := PrivateKey(path); value != "" || err == nil || strings.Contains(err.Error(), path) {
			t.Fatal("invalid private data accepted or path exposed")
		}
	}
}

func TestInterprocessLock(t *testing.T) {
	const key = "LOCALFILE_TEST_CONTENDER"
	if path := os.Getenv(key); path != "" {
		if err := WithLock(path, func() error { t.Fatal("second process entered"); return nil }); !errors.Is(err, ErrBusy) {
			t.Fatalf("expected a busy lock, got %v", err)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "run.lock")
	want := errors.New("callback result")
	err := WithLock(path, func() error {
		if err := WithLock(path, func() error { t.Fatal("nested lock entered"); return nil }); !errors.Is(err, ErrBusy) {
			t.Fatalf("nested lock: %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		other := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInterprocessLock$")
		other.Env = append(os.Environ(), key+"="+path)
		if out, err := other.CombinedOutput(); err != nil {
			t.Fatalf("contending process: %v, %s", err, out)
		}
		return want
	})
	if err != want {
		t.Fatalf("callback error was lost: %v", err)
	}
	if err := WithLock(path, func() error { return nil }); err != nil {
		t.Fatalf("could not reacquire after callback error: %v", err)
	}
}
