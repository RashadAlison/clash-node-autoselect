package backend

import (
	"clash-node-autoselect/native/policy"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopFixture(t *testing.T) {
	if os.Getenv("NODE_UI_BENCH") != "1" {
		t.Skip("run desktop/bench.sh backend")
	}
	root := os.Getenv("HOME")
	path := os.Getenv("NODE_SOCKET")
	if root == "" || filepath.Dir(path) != root || filepath.Base(path) != "sock" {
		t.Fatal("private socket required")
	}
	a, f := makeTest(t)
	f.populate(fixtureSize)
	a.c = f.c
	s := mustState(t, a)
	s.Pool = []string{"B", "C"}
	s.PoolAt = now()
	s.Quality = map[string]policy.Quality{"B": {OK: true, At: now()}, "C": {OK: true, At: now()}}
	if e := s.save(a.c.State); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	l, e := listen(path)
	if e != nil {
		t.Fatal(e)
	}
	go func() {
		for wait(ctx, 75*time.Millisecond) {
			if exists(root + "/stop") {
				cancel()
				return
			}
		}
	}()
	if e = a.serve(ctx, l); e != nil {
		t.Fatal(e)
	}
	s = mustState(t, a)
	events, e := a.store.events()
	if e != nil || s.Hold != 0 || s.Current == "A" || len(events) != 1 || events[0].New != s.Current || events[0].Kind != "手动切换" || events[0].Result != "成功" || len(f.clean) != 0 || len(f.writes) != 2 {
		t.Fatal("integration check failed")
	}
}
