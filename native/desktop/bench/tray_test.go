//go:build linux && cgo && desktopbench

package bench

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Run the watcher in a separate process so the panel can disappear and return.
func TestWatcher(t *testing.T) {
	s := isolated(t)
	cwd, err := os.Getwd()
	s.must(err)
	s.check(cwd == s.home, "watcher working directory must be the disposable HOME")
	runWatcher()
}

func (s *session) watcher() *child {
	self, err := os.Executable()
	s.must(err)
	cmd := exec.Command(self, "-test.run=^TestWatcher$")
	cmd.Dir = s.home
	return s.spawn(cmd)
}

func (s *session) registered(seconds int) {
	s.wait(seconds, "panel registration", func() bool { return exists(s.home + "/seen") })
}

func (s *session) call(path, method string, args ...string) string {
	cmd := []string{"call", "--session", "--dest", "org.clashnode.Tray", "--object-path", path, "--method", method}
	return s.command(nil, "gdbus", append(cmd, args...)...)
}

func (s *session) menu(action int) {
	s.call("/Menu", "com.canonical.dbusmenu.Event", fmt.Sprint(action), "clicked", "<0>", "0")
}

func (s *session) page(history bool, expectedPID string) (string, string) {
	s.Helper()
	title := "节点优选"
	if history {
		title += " · 切换记录"
	}
	var win string
	s.wait(10, title, func() bool {
		ids := s.windows()
		if len(ids) != 1 {
			return false
		}
		win = ids[0]
		return s.x("getwindowname", win) == title
	})
	pid := s.x("getwindowpid", win)
	s.check(expectedPID == "" || pid == expectedPID, "UI process changed: %s → %s", expectedPID, pid)
	return win, pid
}

func (s *session) dismiss(win, pid string) {
	s.x("windowfocus", win, "key", "ctrl+w")
	s.wait(10, "UI process and window to exit", func() bool { return !exists("/proc/"+pid) && len(s.windows()) == 0 })
}

func (s *session) tray() *child {
	s.serve(normal)
	s.watcher()
	tray := s.spawn(exec.Command("./node-tray"))
	s.registered(10)
	s.command(nil, "./node-tray")
	listing := s.call("/Menu", "com.canonical.dbusmenu.GetLayout", "0", "2", "[]")
	open, history, quit := strings.Index(listing, "打开节点优选"), strings.Index(listing, "切换记录"), strings.Index(listing, "退出托盘")
	s.check(open >= 0 && open < history && history < quit, "incorrect tray menu ordering")
	return tray
}

func TestMenu(t *testing.T) {
	s := isolated(t)
	tray := s.tray()
	props := s.call("/Menu", "com.canonical.dbusmenu.GetGroupProperties", "[3]", "[]")
	s.check(strings.Contains(props, "切换记录"), "missing history menu item")
	s.menu(3)
	win, pid := s.page(true, "")
	s.wait(10, "initial status", func() bool { return s.count() > 0 })
	s.shot("menu-history")
	s.menu(1)
	s.page(false, pid)
	s.menu(3)
	s.page(true, pid)
	for _, args := range [][]string{{"--history"}, {}, {"--history"}} {
		s.command(nil, "./node-ui", args...)
		s.page(len(args) > 0, pid)
	}
	s.call("/StatusNotifierItem", "org.kde.StatusNotifierItem.Activate", "0", "0")
	s.page(false, pid)
	s.click(855, 355)
	s.wait(10, "confirmation", func() bool { return len(s.windows()) == 2 })
	var dialog string
	for _, w := range s.windows() {
		if w != win {
			dialog = w
		}
	}
	s.command(nil, "./node-ui", "--history")
	s.check(len(s.windows()) == 2 && strings.Contains(s.x("getwindowname", win), "切换记录"), "lost confirmation on re-entry")
	s.x("windowfocus", dialog, "key", "Escape")
	s.page(true, pid)
	s.readOnly()
	s.dismiss(win, pid)
	s.menu(3)
	win, next := s.page(true, "")
	s.check(next != pid, "window process was not recreated")
	s.dismiss(win, next)
	s.menu(2)
	s.exited(tray, 5)
}

func (s *session) cpu(p *child) float64 {
	stat := s.read(fmt.Sprintf("/proc/%d/stat", p.cmd.Process.Pid))
	fields := strings.Fields(stat[strings.LastIndex(stat, ")")+1:])
	return float64(s.number(fields[11])+s.number(fields[12])) / ticksPerSecond()
}

func TestLifecycle(t *testing.T) {
	s := isolated(t)
	tray := s.tray()
	s.stats(tray)
	p, win := s.start()
	s.command(nil, "./node-ui")
	s.check(len(s.windows()) == 1, "more than one UI window")
	time.Sleep(800 * time.Millisecond)
	measure := func(period time.Duration, want int) {
		begin, uiCPU, trayCPU := s.count(), s.cpu(p), s.cpu(tray)
		time.Sleep(period)
		polls := s.count() - begin
		s.Logf("%s: UI %.3f CPU s, tray %.3f CPU s, %d polls", period, s.cpu(p)-uiCPU, s.cpu(tray)-trayCPU, polls)
		s.check(polls == want, "expected %d status polls, got %d", want, polls)
	}
	measure(16300*time.Millisecond, 1)
	s.stats(p)
	s.x("windowunmap", win)
	time.Sleep(300 * time.Millisecond)
	measure(16200*time.Millisecond, 0)
	s.x("windowmap", win)
	time.Sleep(500 * time.Millisecond)
	s.closeUI(p, win)
	begin := s.count()
	s.menu(1)
	s.wait(10, "status after reopening", func() bool { return s.count() > begin })
	s.dismiss(s.page(false, ""))
	s.menu(2)
	s.exited(tray, 5)
	s.readOnly()
}
