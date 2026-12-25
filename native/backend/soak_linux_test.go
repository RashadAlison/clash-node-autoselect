//go:build linux && cgo && linuxservice

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func usage() (int, int, string, float64) {
	var r syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r)
	cpu := float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
	f, _ := os.ReadDir("/proc/self/fd")
	b, _ := os.ReadFile("/proc/self/smaps_rollup")
	lines := []string{}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "Rss:") || strings.HasPrefix(l, "Pss:") {
			lines = append(lines, strings.Join(strings.Fields(l), " "))
		}
	}
	return len(f), runtime.NumGoroutine(), strings.Join(lines, " "), cpu
}
func TestServiceSoak(t *testing.T) {
	if os.Getenv("NODE_SOAK") != "1" {
		t.Skip("set NODE_SOAK=1 for extended run")
	}
	a, f := makeTest(t)
	f.populate(fixtureSize)
	a.c = f.c
	// Let listen create its own 0700 directory regardless of the test process umask.
	path := t.TempDir() + "/ipc/s"
	if len(path) > 102 {
		t.Fatal("test socket path too long")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// makeTest supplies a queue for direct tests. The daemon owns a separate worker.
	owner := *a
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- owner.daemon(ctx, f, path) }()
	for !exists(path) {
		select {
		case err := <-done:
			t.Fatal("daemon startup", err)
		case <-time.After(5 * time.Millisecond):
			if time.Since(start) > 5*time.Second {
				t.Fatal("daemon did not create its socket")
			}
		}
	}
	t.Log("listen", time.Since(start))
	status := func() {
		conn, e := net.DialTimeout("unix", path, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_ = json.NewEncoder(conn).Encode(reply{"v": 1, "op": "status"})
		var data struct {
			OK    bool
			Nodes []json.RawMessage
		}
		if e = json.NewDecoder(conn).Decode(&data); e != nil || !data.OK || len(data.Nodes) != fixtureSize {
			t.Fatal("bad status", e)
		}
	}
	status()
	time.Sleep(6 * time.Second)
	count, g, mem, cpu := usage()
	t.Log(count, g, mem)
	then := time.Now()
	for j := 0; j < 36; j++ {
		time.Sleep(5 * time.Second)
		if j%12 == 11 {
			fd, gr, m, c := usage()
			t.Log("s", time.Since(then), "CPU%", 100*(c-cpu)/time.Since(then).Seconds(), fd, gr, m, "delay calls", f.calls.Load())
		}
	}
	for range 500 {
		status()
	}
	time.Sleep(time.Second)
	fd, gr, m, _ := usage()
	t.Log(fd, gr, m)
	cancel()
	if err := <-done; err != nil || fd > count+3 || gr > g+3 || f.peak.Load() > int32(a.c.Parallel) {
		t.Fatal("leak", err)
	}
}
func TestDailyVolume(t *testing.T) {
	if os.Getenv("NODE_DAILY_VOLUME") != "1" {
		t.Skip("run on tmpfs with NODE_DAILY_VOLUME=1")
	}
	synctest.Test(t, simulateDay)
}

func simulateDay(t *testing.T) {
	// Start at local midnight, independent of the test host's UTC offset.
	now := time.Now()
	time.Sleep(time.Until(time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())))
	a, f := makeTest(t)
	f.populate(largePool)
	a.c, f.delays["A"] = f.c, 20
	// Simulate a partial outage affecting the second half of the pool.
	for n := largePool / 2; n < largePool; n++ {
		f.delays[fmt.Sprintf("node-%03d", n)] = 0
	}
	ctx := t.Context()
	count, g, mem, cpu := usage()
	t.Log("start", count, g, mem)
	for minute := 0; minute < 1440; minute += 2 {
		if minute > 0 {
			time.Sleep(2 * time.Minute)
		}
		if minute%30 == 0 {
			if err := a.dispatch(ctx, Request{Op: "full"}); err != nil {
				t.Fatal(minute, err)
			}
		}
		if err := a.dispatch(ctx, Request{Op: "standby"}); err != nil {
			t.Fatal(minute, err)
		}
		if minute%120 == 0 {
			a.online = func() bool { return false }
			if err := a.dispatch(ctx, Request{Op: "primary"}); !errors.Is(err, offline) {
				t.Fatal("offline", minute, err)
			}
			a.online = func() bool { return true }
		}
		if minute%360 == 358 {
			runtime.GC()
			fd, gr, m, c := usage()
			t.Log(minute+2, "minutes", "fd", fd, "goroutines", gr, m, "CPU seconds", c-cpu, "delay calls", f.calls.Load())
		}
	}
	fd, gr, _, _ := usage()
	p := readProbeStatus(t, a)
	if p.Scheduled != 2*fullCalls+46*sampleCalls || p.Standby != 720*12 || p.Scheduled+p.Standby != int(f.calls.Load()) || p.Deferred != largePool/2 {
		t.Fatal("unexpected daily volume", p)
	}
	time.Sleep(2 * time.Minute)
	if p := readProbeStatus(t, a); p.Standby+p.Scheduled != 0 {
		t.Fatal("midnight did not reset usage")
	}
	if fd > count+3 || gr > g+3 || f.active.Load() != 0 || f.peak.Load() > int32(a.c.Parallel) {
		t.Fatal("leak")
	}
}
