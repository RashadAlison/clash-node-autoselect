package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	builder "clash-node-autoselect/native/release"
)

// Isolate all automatic path discovery, even for a focused go test -run.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "node-deploy-offline-")
	if err != nil {
		panic(err)
	}
	orig, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR", "TMP", "TEMP", "PATH"} {
		path := filepath.Join(dir, key)
		if os.Mkdir(path, 0700) != nil || os.Setenv(key, path) != nil {
			panic("cannot isolate test directories")
		}
	}
	for _, key := range []string{"DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "NODE_SOCKET", "NODE_DEPLOY_SOURCE"} {
		os.Unsetenv(key)
	}
	if err = os.Chdir(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	if os.Chdir(orig) != nil || os.RemoveAll(dir) != nil {
		code = 1
	}
	os.Exit(code)
}

func testHost(t *testing.T) *host {
	t.Helper()
	root := t.TempDir()
	h := layout(root, builder.Identity{User: "demo", Group: "demo", Home: filepath.Join(root, "home/demo")})
	h.rootUID = h.uid
	for _, path := range []string{h.state, h.proc, h.releases, h.system, filepath.Dir(h.owner), filepath.Dir(h.marker)} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(h.state, "run.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h.run = func(args ...string) (string, error) {
		t.Fatalf("unexpected command %q", args)
		return "", os.ErrPermission
	}
	h.write = func(path string, data []byte, mode os.FileMode) error {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil || dir != filepath.Dir(path) || !strings.HasPrefix(filepath.Clean(path), root+"/") {
			t.Fatal("deployment attempted a write outside its fixture")
		}
		return writeLocal(path, data, mode)
	}
	h.terminate = func(int, func() bool) error { t.Fatal("unexpected signal"); return os.ErrPermission }
	h.wait = func(check func() bool) error {
		if !check() {
			return errors.New("not ready")
		}
		return nil
	}
	h.status = func() (selection, error) { t.Fatal("unexpected socket access"); return selection{}, os.ErrPermission }
	h.changeGate = func(create bool) error { return editGate(h.marker, h.token, os.Getgid(), create) }
	return h
}

func TestOfflineFixture(t *testing.T) {
	h := testHost(t)
	wd, _ := os.Getwd()
	for _, p := range []string{h.state, h.home, h.proc, h.socket, h.system, h.marker, h.releases, os.TempDir(), os.Getenv("HOME"), os.Getenv("PATH")} {
		if !strings.HasPrefix(p, wd+"/") {
			t.Fatal("unisolated path")
		}
	}
	if _, err := os.Stat(filepath.Join(h.home, ".config")); !os.IsNotExist(err) {
		t.Fatal("live config visible")
	}
}

func TestGateOwnership(t *testing.T) {
	h := testHost(t)
	if err := h.gate(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(h.marker)
	if err != nil || st.Mode().Perm() != 0660 {
		t.Fatal("gate permissions")
	}
	if h.changeGate(true) == nil {
		t.Fatal("exclusive creation failed")
	}
	if editGate(h.marker, nonce(), os.Getgid(), false) == nil || absent(h.marker) {
		t.Fatal("deleted another transaction's gate")
	}
	if err = h.changeGate(false); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(h.root, "foreign")
	if os.WriteFile(target, []byte(h.token), 0600) != nil || os.Symlink(target, h.marker) != nil {
		t.Fatal("fixture")
	}
	if h.gate() == nil || h.changeGate(false) == nil || absent(target) {
		t.Fatal("followed maintenance symlink")
	}
}

func TestCommandsAndStatus(t *testing.T) {
	for _, argv := range []string{"--rollback x", "--check-rollback x", "--upgrade x", "--migrate x --previous y", "--upgrade x --previous y --check x", "--check x --check y", "--previous x"} {
		if _, err := parse(strings.Fields(argv)); err == nil {
			t.Fatalf("accepted %q", argv)
		}
	}
	if o, err := parse([]string{"--previous", "./m", "--upgrade=./2.1.0"}); err != nil || !filepath.IsAbs(o.path) || !filepath.IsAbs(o.previous) {
		t.Fatal("valid upgrade rejected")
	}
	good := `{"v":1,"ok":true,"nodes":[{}],"current":"A","choices":{"G":"A"}}`
	if s, e := parseStatus(strings.NewReader(good + "\n")); e != nil || s.Current != "A" || s.Choices["G"] != "A" {
		t.Fatal("status rejected", e)
	}
	for _, line := range []string{good, good + " garbage\n", strings.Replace(good, "1", "2", 1) + "\n", "{}\n"} {
		if _, err := parseStatus(strings.NewReader(line)); err == nil {
			t.Fatal("invalid status accepted")
		}
	}
	msg := diagnostic(errors.Join(&os.PathError{Path: "private-input", Err: os.ErrPermission}, errors.New("已恢复")))
	if strings.Contains(msg, "private-input") || !strings.Contains(msg, "已恢复") {
		t.Fatal("unsafe or incomplete diagnostic")
	}
}
