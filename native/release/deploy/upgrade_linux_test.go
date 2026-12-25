package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"clash-node-autoselect/native/internal/localfile"
)

type serviceFixture struct {
	*host
	t               *testing.T
	dir             string
	active          map[string]bool
	starts, changes int
	failStart       int
}

func installation(t *testing.T) *serviceFixture {
	t.Helper()
	h := testHost(t)
	t.Setenv("NODE_DEPLOY_SOURCE", h.root)
	f := &serviceFixture{h, t, filepath.Join(h.state, "native-releases"), map[string]bool{units[0]: true, units[1]: true}, 0, 0, 0}
	h.run = f.command
	h.status = func() (selection, error) { return selection{"A", map[string]string{"G": "A"}}, nil }
	const version = "2.0.3"
	dir := filepath.Join(h.releases, version)
	r := record{Current: version, Hashes: testPackage(t, h, dir)}
	if err := os.Remove(filepath.Join(dir, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	for _, name := range units {
		// Earlier Go releases used the default restart steps and runtime lifetime.
		p := filepath.Join(dir, name)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		old := strings.NewReplacer("Restart=always", "Restart=on-failure", "RestartSteps=4\n", "", "RuntimeDirectoryPreserve=restart\n", "").Replace(string(raw))
		if err = os.WriteFile(p, []byte(old), 0600); err != nil {
			t.Fatal(err)
		}
		r.Hashes[name] = sumHex([]byte(old))
		if err := os.Link(p, filepath.Join(h.system, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range h.desktopEntries() {
		if err := os.MkdirAll(filepath.Dir(e.path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.launchers(version, dir, true); err != nil {
		t.Fatal(err)
	}
	if err := h.write(h.owner, h.ownerContent(version), 0644); err != nil {
		t.Fatal(err)
	}
	if err := h.save(r); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *serviceFixture) command(a ...string) (string, error) {
	last := a[len(a)-1]
	switch a[0] {
	case "go", "node", "systemd-analyze", "desktop-file-validate":
		return "", nil
	case "systemctl":
		if slices.Contains(retiredUnits, last) && a[1] == "show" {
			return "LoadState=not-found\nActiveState=inactive\nJob=\nUnitFileState=\n", nil
		}
		if !slices.Contains(units, last) {
			break
		}
		if a[1] == "is-enabled" {
			return "enabled\n", nil
		}
		if a[1] != "show" {
			break
		}
		if strings.Contains(a[2], "Restart") {
			data, err := os.ReadFile(f.owner)
			if err != nil {
				return "", err
			}
			if bytes.Equal(data, f.ownerContent("2.0.3")) {
				return "MainPID=321\nNeedDaemonReload=no\nRestart=on-failure\nRestartSteps=0\nRestartPreventExitStatus=\nRuntimeDirectoryPreserve=no", nil
			}
			preserve := "no"
			if last == units[1] {
				preserve = "restart"
			}
			return "MainPID=321\nNeedDaemonReload=no\nRestart=always\nRestartSteps=4\nRestartPreventExitStatus=\nRuntimeDirectoryPreserve=" + preserve, nil
		}
		state := "inactive"
		if f.active[last] {
			state = "active"
		}
		return "ActiveState=" + state + "\nJob=", nil
	case "sudo":
		switch a[2] {
		case "readlink":
			data, e := os.ReadFile(f.owner)
			return strings.Split(string(data), "\n")[0], e
		case "install":
			if strings.HasPrefix(last, f.root+"/") {
				return "", os.MkdirAll(last, 0755)
			}
		case "rm", "rmdir":
			for _, p := range a[4:] {
				if !strings.HasPrefix(filepath.Clean(p), f.releases+"/") || !absent(f.marker) {
					f.t.Fatal("unverified cleanup")
				}
				if err := os.Remove(p); err != nil {
					return "", err
				}
			}
			return "", nil
		case "systemctl":
			f.changes++
			data, err := os.ReadFile(f.marker)
			if err != nil || string(data) != f.token {
				f.t.Fatal("service mutation outside maintenance")
			}
			if e := localfile.WithLock(filepath.Join(f.state, "run.lock"), func() error { return nil }); !errors.Is(e, localfile.ErrBusy) {
				f.t.Fatal("selector lock not held")
			}
			if a[3] == "daemon-reload" {
				return "", nil
			}
			if !slices.Contains(units, last) {
				break
			}
			switch a[3] {
			case "start":
				f.starts++
				if f.starts == f.failStart || f.failStart < 0 {
					return "", errors.New("injected failure")
				}
				f.active[last] = true
				return "", nil
			case "stop":
				f.active[last] = false
				if last == units[1] {
					return "", os.RemoveAll(filepath.Dir(f.marker))
				}
				return "", nil
			}
		}
	default:
		if filepath.Base(a[0]) == "node-agent" && strings.HasPrefix(a[0], f.root+"/") {
			switch last {
			case "--version":
				return filepath.Base(filepath.Dir(a[0])), nil
			case "--status":
				return `{"current":"A","choices":{"G":"A"}}`, nil
			case "--preflight":
				return "", nil
			}
		}
	}
	f.t.Fatalf("unexpected command %q", a)
	return "", os.ErrInvalid
}

func (f *serviceFixture) upgrade(v string) options {
	folder := filepath.Join(f.root, v)
	testPackage(f.t, f.host, folder)
	return options{"--upgrade", folder, f.dir}
}

func (f *serviceFixture) assertActive(current, prev string) {
	f.t.Helper()
	r, err := f.load(f.dir)
	if err != nil || r.Current != current || (prev == "") != (r.Previous == nil) || prev != "" && r.Previous.Version != prev || !absent(f.marker) {
		f.t.Fatal("unexpected version or gate", r.Current, err)
	}
	if _, err = f.binding(r); err != nil || !f.active[units[0]] || !f.active[units[1]] {
		f.t.Fatal("broken installation", err)
	}
}

func TestUpgradeAndSingleRollback(t *testing.T) {
	f := installation(t)
	first := f.upgrade("2.2.0")
	check := first
	check.op = "--check-upgrade"
	if _, err := f.execute(check); err != nil || f.changes != 0 || !absent(filepath.Join(f.releases, "2.2.0")) {
		t.Fatal("preflight changed host", err)
	}
	if _, err := f.execute(first); err != nil {
		t.Fatal(err)
	}
	f.assertActive("2.2.0", "2.0.3")
	if _, err := f.execute(f.upgrade("2.3.0")); err != nil {
		t.Fatal(err)
	}
	f.assertActive("2.3.0", "2.2.0")
	if !onlyReleaseFiles(f.releases, []string{"2.2.0", "2.3.0"}) {
		t.Fatal("stale release")
	}
	back := options{"--check-rollback-upgrade", f.dir, ""}
	changes := f.changes
	if _, err := f.execute(back); err != nil || f.changes != changes {
		t.Fatal("rollback preflight", err)
	}
	back.op = "--rollback-upgrade"
	if _, err := f.execute(back); err != nil {
		t.Fatal(err)
	}
	f.assertActive("2.2.0", "")
	if _, err := f.execute(back); err == nil || !onlyReleaseFiles(f.releases, []string{"2.2.0"}) {
		t.Fatal("second rollback or stale release")
	}
}

func TestCompensation(t *testing.T) {
	for _, fault := range []string{"write", "start", "policy", "gate", "interrupt", "restore"} {
		t.Run(fault, func(t *testing.T) {
			f := installation(t)
			op := f.upgrade("2.2.0")
			old, _ := os.ReadFile(filepath.Join(f.dir, "manifest.json"))
			switch fault {
			case "write":
				write := f.write
				f.write = func(path string, b []byte, mode os.FileMode) error {
					if path == f.owner && bytes.Equal(b, f.ownerContent("2.2.0")) {
						return os.ErrPermission
					}
					return write(path, b, mode)
				}
			case "start":
				f.failStart = 2
			case "policy":
				f.run = func(args ...string) (string, error) {
					out, err := f.command(args...)
					if f.starts == 2 {
						out = strings.ReplaceAll(out, "Restart=always", "Restart=no")
					}
					return out, err
				}
			case "gate":
				gate := f.changeGate
				f.changeGate = func(create bool) error {
					if !create && f.starts == 2 {
						return os.ErrPermission
					}
					return gate(create)
				}
			case "interrupt":
				f.interrupted = func() bool { return f.starts > 0 }
			case "restore":
				f.failStart = -1
			}
			if _, err := f.execute(op); err == nil || f.changes == 0 {
				t.Fatal("failure injection missed")
			}
			if fault == "restore" {
				data, err := os.ReadFile(f.marker)
				if err != nil || string(data) != f.token {
					t.Fatal("failed restoration opened gate")
				}
				return
			}
			f.assertActive("2.0.3", "")
			restored, _ := os.ReadFile(filepath.Join(f.dir, "manifest.json"))
			if !bytes.Equal(old, restored) {
				t.Fatal("original manifest not restored")
			}
		})
	}
}

func TestRejectUnsafeUpgrade(t *testing.T) {
	for _, reason := range []string{"selection", "integrity", "pending", "locked", "legacy", "busy", "query", "missing", "launcher"} {
		t.Run(reason, func(t *testing.T) {
			f := installation(t)
			o := f.upgrade("2.2.0")
			switch reason {
			case "selection":
				f.status = func() (selection, error) { return selection{"B", map[string]string{"G": "B"}}, nil }
			case "integrity", "pending", "launcher":
				path := map[string]string{"integrity": filepath.Join(f.releases, "2.0.3", "node-agent"), "pending": filepath.Join(f.state, "state.json.transition"), "launcher": f.desktopEntries()[1].path}[reason]
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "locked":
				err := localfile.WithLock(filepath.Join(f.state, "run.lock"), func() error { _, err := f.execute(o); return err })
				if !errors.Is(err, localfile.ErrBusy) {
					t.Fatal("expected lock contention", err)
				}
				return
			default:
				f.run = func(a ...string) (string, error) {
					if a[len(a)-1] == retiredUnits[0] {
						switch reason {
						case "legacy":
							return "LoadState=loaded\nActiveState=inactive\nUnitFileState=enabled", nil
						case "busy":
							return "LoadState=not-found\nActiveState=inactive\nJob=42", nil
						case "missing":
							return "LoadState=not-found\nActiveState=inactive\nUnitFileState=", nil
						default:
							return "", os.ErrPermission
						}
					}
					return f.command(a...)
				}
			}
			if _, err := f.execute(o); err == nil || f.changes != 0 || !absent(f.marker) {
				t.Fatal("unsafe upgrade")
			}
		})
	}
}

func TestFailedRollbackKeepsInstalledPair(t *testing.T) {
	f := installation(t)
	if _, err := f.execute(f.upgrade("2.2.0")); err != nil {
		t.Fatal(err)
	}
	f.failStart = f.starts + 1
	if _, err := f.execute(options{"--rollback-upgrade", f.dir, ""}); err == nil {
		t.Fatal("ignored failed rollback")
	}
	f.assertActive("2.2.0", "2.0.3")
	if !onlyReleaseFiles(f.releases, []string{"2.0.3", "2.2.0"}) {
		t.Fatal("release lost")
	}
}

func TestTrayStopFailureLeavesServicesUntouched(t *testing.T) {
	f := installation(t)
	gui := filepath.Join(f.releases, "2.0.3")
	tray := mockTray(t, f.host, gui)
	run := f.run
	stopped := false
	f.run = func(args ...string) (string, error) {
		if args[0] == "env" && args[4] == "stop" {
			stopped = true
			return "", os.ErrPermission
		}
		if args[0] == "gdbus" || args[0] == "env" {
			return run(args...)
		}
		return f.command(args...)
	}
	if _, err := f.execute(f.upgrade("2.2.0")); err == nil || !stopped || tray.starts != 0 || f.changes != 0 {
		t.Fatal("invalid service transition", err)
	}
	f.assertActive("2.0.3", "")
}
