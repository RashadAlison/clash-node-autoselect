//go:build linux && cgo && desktopbench

package bench

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Only the explicit "supervised" scenario uses the user's systemd manager.
// A fresh, nested bus lets the tray observe logout without ending the test bus.
func TestSupervised(t *testing.T) {
	s := isolated(t)
	s.serve(normal)
	s.supervised(false)
	s.supervised(true)
}

func (s *session) supervised(duringRestart bool) {
	runtimeDir := fmt.Sprintf("/run/user/%d", os.Getuid())
	info, err := os.Stat(runtimeDir + "/bus")
	s.check(err == nil && info.Mode()&os.ModeSocket != 0, "supervised requires a user systemd manager")
	exe, err := filepath.Abs("./node-tray")
	s.must(err)
	real, err := filepath.EvalSymlinks(exe)
	s.must(err)
	s.check(real == exe && !strings.HasPrefix(exe, "/opt/") && !strings.HasPrefix(exe, "/usr/") &&
		!strings.HasPrefix(exe, runtimeDir+"/"), "use a separate desktop test build")
	cmd := exec.Command("dbus-daemon", "--config-file=test-session.conf", "--nofork", "--print-address=1")
	pipe, err := cmd.StdoutPipe()
	s.must(err)
	desktop := s.spawn(cmd)
	defer desktop.stop()
	line, err := bufio.NewReader(pipe).ReadString('\n')
	s.must(err)
	bus := strings.TrimSpace(line)
	s.check(privateBus(bus) && bus != os.Getenv("DBUS_SESSION_BUS_ADDRESS"), "expected a fresh test bus")
	s.Setenv("DBUS_SESSION_BUS_ADDRESS", bus)
	env := append(os.Environ(), "XDG_RUNTIME_DIR="+runtimeDir)
	manager := append(slices.Clone(env), "DBUS_SESSION_BUS_ADDRESS=unix:path="+runtimeDir+"/bus")
	digest := sha256.Sum256([]byte(bus))
	unit := fmt.Sprintf("clash-node-tray-%x.service", digest[:8])
	service := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "systemctl", append(append([]string{"--user"}, args...), unit)...)
		command.Env = manager
		out, err := command.Output()
		return strings.TrimSpace(string(out)), err
	}
	unused := func() bool {
		state, err := service("show", "-p", "LoadState", "--value")
		exit, ok := err.(*exec.ExitError)
		return state == "not-found" && (err == nil || ok && exit.ExitCode() == 4)
	}
	pid := func() int {
		out, err := service("show", "-p", "MainPID", "--value")
		s.must(err)
		return s.number(out)
	}
	s.check(unused(), "transient unit already exists or manager unavailable")
	seen, reject := s.home+"/seen", s.home+"/reject-once"
	interrupt := func(sig syscall.Signal) int {
		old := pid()
		s.check(old > 1, "tray has no MainPID")
		fd, err := openPID(old)
		s.must(err)
		defer syscall.Close(fd)
		proc := fmt.Sprintf("/proc/%d/", old)
		actual, err := os.Readlink(proc + "exe")
		s.must(err)
		environ := strings.Split(s.read(proc+"environ"), "\x00")
		group := strings.TrimSpace(s.read(proc + "cgroup"))
		s.check(actual == exe && slices.Contains(environ, "DBUS_SESSION_BUS_ADDRESS="+bus) &&
			slices.Contains(environ, "CLASH_NODE_TRAY_UNIT="+unit) &&
			slices.Contains(environ, "NODE_SOCKET="+s.sock) && strings.HasSuffix(group, "/"+unit),
			"refusing to interrupt an unverified tray process")
		s.must(os.Remove(seen))
		s.must(signalPID(fd, sig))
		return old
	}

	if exists(seen) {
		s.must(os.Remove(seen))
	}
	if !duringRestart {
		s.must(os.WriteFile(reject, nil, 0600))
	}
	watcher := s.watcher()
	defer func() { watcher.stop() }()
	// The unit name was unused before we launched the isolated copy. Limit
	// cleanup to that exact transient unit even when an assertion fails.
	defer func() {
		desktop.stop()
		if !unused() {
			if _, err := service("stop"); err != nil && !unused() {
				s.Errorf("cannot clean up test unit: %v", err)
			}
		}
	}()
	s.command(env, exe)
	s.registered(10)
	if duringRestart {
		interrupt(syscall.SIGKILL)
		desktop.stop()
		s.wait(10, "logout during tray restart", unused)
		return
	}
	first := pid()
	s.check(!exists(reject) && first > 1, "failed registration was not retried")
	s.command(env, exe)
	s.check(pid() == first, "duplicate tray launch replaced the singleton")
	watcher.stop()
	s.must(os.Remove(seen))
	watcher = s.watcher()
	s.registered(10)
	s.check(pid() == first, "panel replacement restarted tray")

	s.menu(3)
	win, ui := s.page(true, "")
	s.wait(10, "status in supervised window", func() bool { return s.count() > 0 })
	for _, sig := range []syscall.Signal{syscall.SIGKILL, syscall.SIGTERM} {
		begin := time.Now()
		old := interrupt(sig)
		s.registered(18)
		next := pid()
		s.check(next > 1 && next != old, "tray did not restart after %v", sig)
		s.page(true, ui)
		s.Logf("%s: re-registered in %.2fs", sig, time.Since(begin).Seconds())
	}
	s.menu(2)
	s.wait(10, "intentional tray exit", unused)
	s.page(true, ui)
	s.dismiss(win, ui)
	s.readOnly()
	s.must(os.Remove(seen))
	s.command(env, exe)
	s.registered(10)
	desktop.stop()
	s.wait(10, "logout", unused)
}
