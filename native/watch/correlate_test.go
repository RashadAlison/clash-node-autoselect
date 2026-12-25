package watch

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

const (
	codex    = "upstream execution failed: provider=codex, model=gpt-test, status=0, err=Post failed: "
	gem      = "upstream execution failed: provider=antigravity, model=gemini-pro, "
	location = "user location is not supported"
	socket   = "responses websocket: downstream_out event=error " + location
)

var epoch = time.Unix(1800000000, 123456000)

func event(id, message string) string {
	return "[2026-01-01 03:04:05] [" + id + "] [warn] [conductor.go:535] " + message
}

func gin(id string, status int) string {
	return fmt.Sprintf("[2026-01-01 03:04:06] [%s] [info] [gin_logger.go:92] %d | 1s | POST", id, status)
}

func outcome(c *Correlator, now time.Time, id, message string, status int) []Signal {
	c.Feed(now, event(id, message))
	return c.Feed(now, gin(id, status))
}

func check(t *testing.T, got []Signal, kind string, count int) {
	t.Helper()
	if kind == "" && len(got) == 0 {
		return
	}
	if len(got) != 1 || got[0].Kind != kind || got[0].Count != count {
		t.Fatalf("got %+v, expected %s %d", got, kind, count)
	}
}

func TestClassify(t *testing.T) {
	for _, tc := range []struct{ message, kind string }{
		{codex + "unexpected EOF", "chatgpt"},
		{codex + "bad record MAC", "chatgpt"},
		{codex + "HTTP 520", "chatgpt"},
		{codex + "HTTP 527", ""},
		{codex + "status=429 stream disconnected", ""},
		{codex + "quota exceeded: unexpected EOF", ""},
		{codex + "context canceled: timeout", ""},
		{codex + "invalid account: timeout", ""},
		{"upstream execution failed: provider=codex model=foo err=Get https://chatgpt.com/api: timeout", "chatgpt"},
		{"upstream execution failed: provider=codex model=foo err=Get https://chatgpt.com.attacker/api: timeout", ""},
		{"upstream execution failed: provider=other model=gpt-test status=503", ""},
		{gem + "status=503", ""},
		{gem + "status=503 url=https://cloudcode-pa.googleapis.com/v1", "gemini"},
		{gem + "status=0 err=i/o timeout", "gemini"},
		{gem + "status=400 err=" + location, "location"},
		{socket, "location"},
		{"responses websocket: downstream_out event=error other", ""},
		{codex + location, ""},
	} {
		if got := Classify(event("one", tc.message)); got != tc.kind {
			t.Errorf("%s got %q want %q", tc.message, got, tc.kind)
		}
	}
}

func TestOutcomes(t *testing.T) {
	c := NewCorrelator()
	for _, code := range []int{200, 400, 401, 403, 429, 499} {
		check(t, outcome(c, epoch, "x", codex+"unexpected EOF", code), "", 0)
		check(t, c.Feed(epoch, gin("x", 503)), "", 0)
	}
	for _, last := range []string{codex + "quota", codex + "invalid", "upstream execution succeeded", "upstream execution failed: provider=other"} {
		c.Feed(epoch, event("x", codex+"unexpected EOF"))
		check(t, outcome(c, epoch, "x", last, 503), "", 0)
	}
	c.Feed(epoch, event("a", codex+"unexpected EOF"))
	c.Feed(epoch, event("b", codex+"stream disconnected"))
	check(t, c.Feed(epoch, gin("unknown", 503)), "", 0)
	check(t, c.Feed(epoch, gin("b", 503)), "", 0)
	check(t, c.Feed(epoch, gin("a", 503)), "chatgpt", 2)
	check(t, outcome(c, epoch, "a", codex+"unexpected EOF", 503), "", 0)
	check(t, outcome(c, epoch, "c", codex+"connection reset by peer", 503), "stream", 3)
	check(t, outcome(c, epoch, "d", codex+"bad record mac", 503), "", 0)
	for i := range 2 {
		check(t, outcome(c, epoch.Add(300*time.Second), fmt.Sprint(i), codex+"stream disconnected", 503), []string{"", "chatgpt"}[i], 2*i)
	}
	check(t, outcome(c, epoch.Add(300*time.Second), "3", codex+"bad record mac", 503), "stream", 3)
}

func TestWindows(t *testing.T) {
	c := NewCorrelator()
	check(t, outcome(c, epoch, "x", socket, 503), "", 0)
	check(t, outcome(c, epoch, "y", gem+location, 400), "location", 1)
	check(t, outcome(c, epoch, "z", socket, 400), "", 0)
	check(t, outcome(c, epoch.Add(time.Minute), "z", socket, 400), "location", 1)
	check(t, outcome(c, epoch, "x", gem+"timeout", 503), "", 0)
	check(t, outcome(c, epoch.Add(901*time.Second), "y", gem+"timeout", 503), "", 0)
	check(t, outcome(c, epoch.Add(902*time.Second), "z", gem+"timeout", 503), "gemini", 2)
	c = NewCorrelator()
	for range 4 {
		c.Feed(epoch, event("a", codex+"timeout"))
	}
	check(t, c.Feed(epoch, gin("a", 500)), "chatgpt", 4)
	for range 4 {
		c.Feed(epoch.Add(time.Minute), event("b", codex+"timeout"))
	}
	check(t, c.Feed(epoch.Add(time.Minute), gin("b", 200)), "", 0)
	check(t, outcome(c, epoch.Add(time.Minute), "c", codex+"timeout", 500), "", 0)
	check(t, outcome(c, epoch.Add(362*time.Second), "d", codex+"timeout", 500), "", 0)
}

func TestBounds(t *testing.T) {
	c := NewCorrelator()
	for i := range maxPending + 1 {
		c.Feed(epoch, event(fmt.Sprint(i), codex+"timeout"))
	}
	if len(c.pending) != maxPending || c.pending["0"] != nil {
		t.Fatal("pending eviction")
	}
	c.Flush(epoch.Add(pendingTTL))
	if c.order.Len() != 0 || len(c.pending) != 0 {
		t.Fatal("expiry")
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { outcome(c, epoch, fmt.Sprint(i), codex+"timeout", 503); c.Flush(epoch) })
	}
	wg.Wait()
}
