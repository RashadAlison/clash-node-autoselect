//go:build linux && cgo && desktopbench

package bench

import (
	"context"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type session struct {
	*testing.T
	home, sock string
	*mock
}

// Never inject events into the caller's desktop or connect to its tray.
func isolated(t *testing.T) *session {
	t.Helper()
	home, sock := os.Getenv("HOME"), os.Getenv("NODE_SOCKET")
	self, err := os.Executable()
	if err != nil || os.Getenv("NODE_UI_BENCH") != "1" || os.Getenv("XDG_RUNTIME_DIR") != home ||
		!filepath.IsAbs(home) || filepath.Dir(home) != filepath.Dir(self) ||
		!exists(home+"/.desktop-bench") || exists(home+"/bus") || sock != home+"/sock" ||
		!strings.HasPrefix(os.Getenv("DISPLAY"), ":") || !privateBus(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) {
		t.Fatal("use bench.sh with a private HOME, session bus and display")
	}
	return &session{t, home, sock, synthetic()}
}

func privateBus(bus string) bool {
	return !strings.Contains(bus, ";") && (strings.HasPrefix(bus, "unix:path=/tmp/dbus-") ||
		strings.HasPrefix(bus, "unix:abstract=/tmp/dbus-"))
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return !os.IsNotExist(err)
}

func (s *session) must(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

func (s *session) check(ok bool, msg string, args ...any) {
	s.Helper()
	if !ok {
		s.Fatalf(msg, args...)
	}
}

func (s *session) wait(seconds int, what string, ready func() bool) {
	s.Helper()
	end := time.Now().Add(time.Duration(seconds) * time.Second)
	for !ready() {
		s.check(time.Now().Before(end), "timeout waiting for %s", what)
		time.Sleep(40 * time.Millisecond)
	}
}

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func (s *session) spawn(cmd *exec.Cmd) *child {
	s.Helper()
	if cmd.Stdout == nil {
		cmd.Stdout = os.Stdout
	}
	cmd.Stderr = os.Stderr
	s.must(cmd.Start())
	p := &child{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	s.Cleanup(p.stop)
	return p
}

func (p *child) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *child) stop() {
	if !p.alive() {
		return
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
	}
}

func (s *session) exited(p *child, seconds int) {
	s.Helper()
	s.wait(seconds, p.cmd.Path+" to exit", func() bool { return !p.alive() })
	s.must(p.err)
}

func (s *session) command(env []string, name string, args ...string) string {
	s.Helper()
	ctx, cancel := context.WithTimeout(s.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	// No matching visible windows is a normal xdotool search result.
	if err != nil && !(name == "xdotool" && args[0] == "search" && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1) {
		s.Fatalf("%s %v: %v", name, args, err)
	}
	return strings.TrimSpace(string(out))
}

func (s *session) x(args ...any) string {
	s.Helper()
	words := make([]string, len(args))
	for i, a := range args {
		words[i] = fmt.Sprint(a)
	}
	return s.command(nil, "xdotool", words...)
}

func (s *session) windows() []string {
	return strings.Fields(s.x("search", "--onlyvisible", "--class", "node-ui"))
}

func (s *session) click(x, y int) { s.x("mousemove", x, y, "click", 1) }

func (s *session) frame(name string, w, h int) *image.RGBA {
	s.Helper()
	im := grab(w, h)
	s.check(im != nil, "could not capture 24-bit Xvfb screen")
	if name != "" {
		f, err := os.OpenFile(name+".png", os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0600)
		s.must(err)
		err = png.Encode(f, im)
		s.must(f.Close())
		s.must(err)
	}
	return im
}

func (s *session) shot(name string) {
	time.Sleep(350 * time.Millisecond)
	s.frame(name, 940, 725)
}

func (s *session) read(path string) string {
	s.Helper()
	data, err := os.ReadFile(path)
	s.must(err)
	return string(data)
}

func (s *session) number(value string) int {
	s.Helper()
	num, err := strconv.Atoi(value)
	s.must(err)
	return num
}

func (s *session) stats(p *child) {
	values := map[string]int{}
	for _, line := range strings.Split(s.read(fmt.Sprintf("/proc/%d/smaps_rollup", p.cmd.Process.Pid)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		switch key {
		case "Rss", "Pss", "Private_Clean", "Private_Dirty":
			values[key] = s.number(fields[1])
		}
	}
	s.Logf("%s KiB %v USS %d", p.cmd.Path, values, values["Private_Clean"]+values["Private_Dirty"])
}

func (s *session) start() (*child, string) {
	s.Helper()
	begin := time.Now()
	p := s.spawn(exec.Command("./node-ui"))
	var win string
	s.wait(10, "node-ui window", func() bool {
		s.check(p.alive(), "node-ui exited before mapping")
		ids := strings.Fields(s.x("search", "--onlyvisible", "--name", "节点优选"))
		if len(ids) == 0 {
			return false
		}
		win = ids[len(ids)-1]
		return true
	})
	s.Logf("mapped %d ms %s", time.Since(begin).Milliseconds(), s.x("getwindowgeometry", win))
	time.Sleep(600 * time.Millisecond)
	s.stats(p)
	return p, win
}

func (s *session) closeUI(p *child, win string) {
	s.Helper()
	s.x("windowfocus", win, "key", "ctrl+w")
	s.exited(p, 3)
}

func (s *session) confirm(shot string) {
	s.Helper()
	s.wait(5, "confirmation dialog", func() bool { return len(s.windows()) == 2 })
	geometry := s.x("getwindowgeometry", "--shell", s.windows()[1])
	fields := map[string]int{}
	for _, line := range strings.Fields(geometry) {
		k, v, _ := strings.Cut(line, "=")
		fields[k] = s.number(v)
	}
	if shot != "" {
		s.shot(shot)
	}
	s.click(fields["X"]+fields["WIDTH"]*3/4, fields["Y"]+fields["HEIGHT"]-22)
	s.x("mousemove", 5, 740)
	time.Sleep(500 * time.Millisecond)
}
