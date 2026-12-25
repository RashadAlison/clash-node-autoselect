//go:build linux && cgo && desktopbench

package bench

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestBackend(t *testing.T) {
	s := isolated(t)
	fixture := s.spawn(exec.Command("./fixture", "-test.run=^TestDesktopFixture$", "-test.v"))
	s.wait(5, "Go fixture socket", func() bool {
		s.check(fixture.alive(), "fixture exited before listen")
		info, err := os.Stat(s.sock)
		return err == nil && info.Mode()&os.ModeSocket != 0
	})
	status := func() object {
		conn, err := net.DialTimeout("unix", s.sock, 3*time.Second)
		s.must(err)
		defer conn.Close()
		s.must(conn.SetDeadline(time.Now().Add(3 * time.Second)))
		s.must(json.NewEncoder(conn).Encode(object{"v": 1, "op": "status"}))
		var reply object
		s.must(json.NewDecoder(conn).Decode(&reply))
		return reply
	}
	before := status()
	s.check(before["current"] == "A" && len(before["nodes"].([]any)) == 64, "bad initial fixture")
	p, win := s.start()
	s.click(855, 355)
	s.confirm("")
	after := status()
	s.check(after["until"].(float64) > float64(time.Now().Unix()) && after["current"] != "A", "manual switch not protected")
	s.check(after["events"].([]any)[0].(object)["new"] == after["current"], "missing switch event")
	s.click(859, 205)
	s.confirm("")
	s.check(status()["until"] == float64(0), "resume did not clear protection")
	s.closeUI(p, win)
	s.check(status()["revision"] != before["revision"], "unchanged revision after closing UI")
	s.must(os.WriteFile(s.home+"/stop", nil, 0600))
	s.exited(fixture, 8)
	s.Log("GTK → Unix socket → Go → SQLite; daemon remained responsive after window closed")
}

func TestErrors(t *testing.T) {
	s := isolated(t)
	p, win := s.start()
	s.x("windowfocus", win)
	s.shot("offline")
	s.serve(badReplies)
	for range 3 {
		s.x("key", "F5")
		time.Sleep(500 * time.Millisecond)
	}
	s.check(s.count() == 3, "expected 3 retries, got %s", s.ops())
	s.x("key", "ctrl+f")
	s.x("type", "sg")
	time.Sleep(300 * time.Millisecond)
	s.shot("search")
	s.x("key", "F5")
	s.wait(3, "pending status request", func() bool { return s.count() == 4 })
	begin := time.Now()
	s.closeUI(p, win)
	s.readOnly()
	s.Logf("closed with pending RPC in %d ms after malformed, incompatible and fragmented replies", time.Since(begin).Milliseconds())
}

func TestOperations(t *testing.T) { delayedCommit(isolated(t), false) }
func TestTimeout(t *testing.T)    { delayedCommit(isolated(t), true) }

func delayedCommit(s *session, timeout bool) {
	mode, prefix := slowSwitch, "commit"
	if timeout {
		mode, prefix = stalledSwitch, "timeout"
	}
	s.serve(mode)
	p, win := s.start()
	s.click(855, 355)
	s.confirm("")
	s.wait(3, "switch", func() bool { return s.count() >= 2 })
	s.check(s.ops() == "status,switch", "unexpected requests: %s", s.ops())
	s.x("windowfocus", win, "key", "F5")
	s.command(nil, "./node-ui", "--history")
	s.check(strings.Contains(s.x("getwindowname", win), "切换记录"), "history activation failed")
	s.command(nil, "./node-ui")
	s.check(s.x("getwindowname", win) == "节点优选", "dashboard activation failed")
	s.Lock()
	start := s.log[1].at
	s.Unlock()
	time.Sleep(time.Until(start.Add(13100 * time.Millisecond)))
	s.check(p.alive() && s.count() == 2, "overlapping request while switch pending: %s", s.ops())
	s.shot(prefix + "-waiting")
	s.wait(47, "status after switch", func() bool { return s.count() >= 3 })
	elapsed := s.elapsed(2).Seconds()
	s.Logf("status follow-up after %.2f seconds", elapsed)
	s.check(s.ops() == "status,switch,status", "unexpected follow-up: %s", s.ops())
	s.Lock()
	committed := s.committed
	s.Unlock()
	if timeout {
		s.check(!committed && elapsed >= 54.8 && elapsed < 58.5, "wrong timeout or unexpected commit")
		s.shot("timeout-result")
	} else {
		s.check(committed && elapsed >= 16.4 && elapsed < 20.5, "unexpected switch result")
		s.shot("commit-result")
		s.click(859, 205)
		s.confirm("")
		s.wait(10, "resume follow-up", func() bool { return s.count() >= 5 })
		s.check(strings.HasPrefix(s.ops(), "status,switch,status,resume,status") && !s.protected(), "resume did not finish: %s", s.ops())
		s.shot("commit-resumed")
	}
	s.check(strings.Count(s.ops(), "switch") == 1, "duplicate switch")
	s.closeUI(p, win)
}
