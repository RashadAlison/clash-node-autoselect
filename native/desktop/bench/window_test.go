//go:build linux && cgo && desktopbench

package bench

import (
	"image"
	"maps"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDashboard(t *testing.T) {
	s := isolated(t)
	s.serve(normal)
	p, win := s.start()
	s.shot("dashboard")
	if os.Getenv("QUICK") == "" {
		s.click(515, 29)
		s.shot("history")
		s.click(395, 30)
		s.click(855, 355)
		s.confirm("confirm")
		s.shot("protected")
		s.check(s.protected(), "switch did not protect manual choice")
		s.click(859, 205)
		s.confirm("resume")
		s.shot("restored")
		s.check(!s.protected(), "resume did not release manual choice")
	}
	s.Log("requests", s.ops())
	s.closeUI(p, win)
}

func TestKeys(t *testing.T) {
	s := isolated(t)
	s.serve(normal)
	p, win := s.start()
	s.x("windowfocus", win, "key", "ctrl+f")
	s.x("type", "Tokyo")
	time.Sleep(600 * time.Millisecond)
	s.x("key", "Escape")
	time.Sleep(500 * time.Millisecond)
	s.check(p.alive(), "first Escape should clear the search")
	s.shot("escape-clears")
	s.x("key", "Escape")
	s.exited(p, 4)
	s.readOnly()
}

func TestFilters(t *testing.T) {
	s := isolated(t)
	s.serve(normal)
	p, win := s.start()
	s.x("windowfocus", win)
	for _, x := range []int{667, 762, 866} {
		s.click(x, 205)
		s.x("key", "Home", "Down", "Down", "Return")
		time.Sleep(180 * time.Millisecond)
	}
	s.x("mousemove", 3, 740)
	time.Sleep(400 * time.Millisecond)
	s.shot("filtered")
	s.x("windowsize", win, 770, 535)
	time.Sleep(500 * time.Millisecond)
	s.frame("narrow", 770, 535)
	s.closeUI(p, win)
	s.readOnly()
}

// Match region text, ignoring alternating backgrounds and focus highlights.
func rowMask(frame *image.RGBA, row int) string {
	var mask strings.Builder
	for y := 287 + 58*row; y < 320+58*row; y++ {
		for x := 350; x < 422; x++ {
			c := frame.RGBAAt(x, y)
			gray := (299*int(c.R) + 587*int(c.G) + 114*int(c.B) + 500) / 1000
			if gray < 136 {
				mask.WriteByte(1)
			} else {
				mask.WriteByte(0)
			}
		}
	}
	return mask.String()
}

func TestRates(t *testing.T) {
	s := isolated(t)
	s.data["nodes"] = s.nodes[:6]
	long := make([]int, 40)
	for i := 8; i < len(long); i++ {
		long[i] = 140
	}
	for i, samples := range [][]int{long, {100, 100, 100, 100, 100}, {0, 0, 220}, {0, -1}, {}, {210, 0, 180}} {
		n := s.nodes[i]
		n["samples"], n["standby"], n["at"] = samples, false, s.now-int64(60*i)
	}
	s.serve(normal)
	p, win := s.start()
	s.click(515, 29)
	s.click(395, 30)
	capture := func(name string) *image.RGBA {
		s.x("mousemove", 4, 747)
		time.Sleep(450 * time.Millisecond)
		return s.frame(name, 940, 725)
	}
	initial := capture("rates-full")
	refs := map[string]string{}
	for i, region := range strings.Fields("SG HK DE JP US TW") {
		refs[rowMask(initial, i)] = region
	}
	s.check(len(refs) == 6, "region labels not distinguishable")
	verify := func(x int, want, name string) {
		s.Helper()
		s.click(x, 256)
		frame := capture(name)
		var rows []string
		for i := range 6 {
			rows = append(rows, refs[rowMask(frame, i)])
		}
		s.check(strings.Join(rows, " ") == want, "visible order %v, want %s", rows, want)
	}
	verify(688, "HK SG DE JP TW US", "rates-high")
	verify(688, "TW JP DE SG HK US", "rates-low")
	verify(782, "HK SG DE JP US TW", "")
	verify(120, "SG HK JP TW US DE", "")
	// The dropdown and column headings must share the same sort direction.
	s.click(850, 205)
	s.x("key", "Home", "Down", "Down", "Down", "Down", "Down", "Return")
	time.Sleep(300 * time.Millisecond)
	verify(688, "TW JP DE SG HK US", "")
	s.x("windowsize", win, 770, 535)
	time.Sleep(500 * time.Millisecond)
	s.frame("rates-small", 770, 535)
	s.closeUI(p, win)
	s.readOnly()
}

func pixels(im *image.RGBA, box image.Rectangle) string {
	var b strings.Builder
	for y := box.Min.Y; y < box.Max.Y; y++ {
		b.Write(im.Pix[im.PixOffset(box.Min.X, y):im.PixOffset(box.Max.X, y)])
	}
	return b.String()
}

func TestHealth(t *testing.T) {
	s := isolated(t)
	for i, row := range []struct {
		samples          []int
		age, ms, lastAge int64
	}{
		{[]int{124, 98, 151, 87, 0}, 620, 87, 1200},
		{[]int{105, 0}, 35, 105, 120},
		{[]int{79, 80}, 7500, 80, 7500},
		{[]int{0, 0}, 120, 0, s.now},
	} {
		n := s.nodes[i]
		n["samples"], n["at"], n["last_ms"], n["last_at"] = row.samples, s.now-row.age, row.ms, s.now-row.lastAge
	}
	current := s.nodes[0]
	health := s.data["health"].(object)
	oldName := health["node"].(string)
	s.serve(normal)
	p, win := s.start()
	capture := func(name string, update func()) *image.RGBA {
		s.Helper()
		if update != nil {
			s.Lock()
			update()
			count := len(s.log)
			s.Unlock()
			s.x("windowfocus", win, "key", "F5")
			s.wait(4, "health refresh", func() bool { return p.alive() && s.count() > count })
		}
		s.x("mousemove", 4, 740)
		time.Sleep(380 * time.Millisecond)
		if name == "narrow" {
			return s.frame("health-narrow", 770, 535)
		}
		if name != "" {
			name = "health-" + name
		}
		return s.frame(name, 940, 725)
	}
	// Coordinates in the 96 dpi Adwaita Xvfb session.
	badge, route := image.Rect(44, 81, 463, 106), image.Rect(433, 282, 515, 320)
	probe, delay := image.Rect(520, 286, 730, 320), image.Rect(536, 109, 650, 140)
	delayTime, rowTime := image.Rect(536, 141, 650, 164), image.Rect(733, 305, 826, 327)
	using := image.Rect(838, 284, 895, 321)
	good := capture("normal", nil)
	mismatch := capture("mismatch", func() { health["node"] = oldName + " · 其他线路" })
	legacy := capture("legacy", func() { delete(s.data, "health") })
	for _, area := range []image.Rectangle{badge, route} {
		s.check(pixels(mismatch, area) == pixels(legacy, area) && pixels(legacy, area) != pixels(good, area), "mismatched route accepted at %v", area)
	}
	undated := capture("", func() { s.data["health"] = health; health["node"], health["at"] = oldName, 0 })
	s.check(pixels(undated, route) == pixels(legacy, route), "undated health was trusted")
	seen := map[string]bool{}
	var expired *image.RGBA
	for _, state := range strings.Fields("normal degraded checking down stale unknown offline paused inconclusive") {
		name := ""
		if state == "down" || state == "degraded" || state == "checking" {
			name = state
		}
		frame := capture(name, func() { health["state"], health["at"], health["reason"] = state, s.now-3, "" })
		seen[pixels(frame, badge)] = true
		for _, area := range []image.Rectangle{using, probe, rowTime} {
			s.check(pixels(frame, area) == pixels(good, area), "%s changed unrelated region %v", state, area)
		}
		if state == "stale" {
			expired = frame
		}
	}
	s.check(len(seen) == 9, "only %d distinct route badges", len(seen))
	stale := capture("", func() { health["state"], health["at"] = "normal", s.now-90 })
	s.check(pixels(stale, route) == pixels(expired, route), "old route not marked stale")
	// A failed probe must not retimestamp the last valid measurement.
	failed := capture("", func() {
		health["state"], health["at"], health["reason"] = "normal", time.Now().Unix(), "出口复核通过"
		current["samples"], current["at"] = []int{124, 98, 151, 87, 0, 0}, s.now-2
	})
	s.check(pixels(failed, probe) != pixels(good, probe), "failed probe not rendered")
	for _, area := range []image.Rectangle{route, delay, delayTime, rowTime, using} {
		s.check(pixels(failed, area) == pixels(good, area), "failed probe changed region %v", area)
	}
	older := capture("older", func() { current["last_at"] = s.now - 7400 })
	s.check(pixels(older, delay) == pixels(good, delay) && pixels(older, delayTime) != pixels(good, delayTime), "delay and timestamp not independent")
	missing := capture("no-valid-delay", func() { delete(current, "last_at"); delete(current, "last_ms") })
	s.check(pixels(missing, delay) != pixels(good, delay) && pixels(missing, route) == pixels(good, route), "missing delay altered route")
	capture("", func() {
		current["last_at"], current["last_ms"] = s.now-1200, 87
		health["state"], health["reason"] = "checking", "一次出口检查未通过，正在复核"
	})
	s.x("windowsize", win, 770, 535)
	capture("narrow", nil)
	s.x("windowsize", win, 940, 725)
	first := capture("", nil)
	s.x("mousemove", 200, 490, "click", "--repeat", 5, "--delay", 60, 5)
	scrolled := capture("", nil)
	refreshed := capture("", func() { health["state"], health["at"] = "normal", time.Now().Unix() })
	names := image.Rect(42, 283, 307, 672)
	s.check(pixels(first, names) != pixels(scrolled, names) && pixels(scrolled, names) == pixels(refreshed, names), "refresh lost scroll position")
	s.closeUI(p, win)
	s.readOnly()
}

// Exercise hidden candidates, category matching, bulk edits and exception precedence.
func TestPool(t *testing.T) {
	s := isolated(t)
	const hidden = "Alpha 线路 <A&B>"
	current := s.data["current"].(string)
	names := []string{hidden, "Beta Express", "Delta 优选", "Gamma", current, "未分类 01"}
	meta := []object{
		{"region": "US", "source": "专线 01"}, {"region": "HK", "source": "主订阅"},
		{"region": "US", "source": "主订阅"}, {"region": "JP", "source": "主订阅"},
		{"region": "SG", "source": "专线 01"}, {"region": "ZZ", "source": ""},
	}
	pool := object{"mode": "exclude", "names": []string{hidden, "Offline"}, "available": names, "metadata": meta}
	s.data["nodes"] = s.nodes[:1]
	s.savePool = func(edit object) object {
		expected := object{"mode": "exclude", "names": []any{hidden, "Offline"}, "regions": []any{"US"},
			"sources": []any{"专线 01"}, "keywords": []any{"ALPHA", "beta"}, "match_all": true, "exceptions": []any{hidden}}
		switch s.data["revision"] {
		case "42":
			s.data["revision"] = "43"
			for k, v := range edit {
				pool[k] = v
			}
		case "43":
			expected["mode"], expected["names"] = "include", []any{hidden}
			delete(expected, "match_all")
			s.data["revision"] = "44"
			// A subscription update left the saved rule without any candidates.
			updated := maps.Clone(edit)
			updated["available"] = []string{}
			s.data["pool"], s.data["nodes"] = updated, []object{}
		default:
			expected = object{"mode": "all", "names": []any{}}
		}
		if !reflect.DeepEqual(edit, expected) {
			t.Errorf("unexpected rule: %v, want %v", edit, expected)
		}
		if edit["mode"] == "all" {
			return object{"v": 1, "ok": false, "message": "候选范围已变化，请重新确认"}
		}
		return object{"v": 1, "ok": true}
	}
	s.serve(normal)
	p, win := s.start()
	s.click(730, 29)
	s.check(len(s.windows()) == 1, "old backend exposed editor")
	for _, writable := range []bool{false, true} {
		s.Lock()
		s.data["pool"], s.data["monitoring"] = pool, writable
		s.Unlock()
		s.x("windowfocus", win, "key", "F5")
		time.Sleep(350 * time.Millisecond)
		if !writable {
			s.click(730, 29)
			s.check(len(s.windows()) == 1, "read-only backend exposed editor")
		}
	}
	open := func() {
		s.click(730, 29)
		s.wait(4, "pool editor", func() bool { return len(s.windows()) == 2 })
		s.x("windowfocus", s.windows()[1])
	}
	save := func() {
		before := s.count()
		s.click(814, 614)
		s.wait(4, "refresh after save", func() bool { return s.count() >= before+2 })
		time.Sleep(300 * time.Millisecond)
	}
	search := func(tab int, text string) {
		s.click(tab, 156)
		s.click(210, 203)
		s.x("type", text)
	}
	badge := func() string {
		time.Sleep(150 * time.Millisecond)
		return pixels(s.frame("", 940, 725), image.Rect(785, 140, 860, 168))
	}
	open()
	initial := badge()
	search(207, "us")
	s.click(110, 242)
	search(290, "01")
	s.click(110, 242)
	s.click(375, 156)
	s.click(219, 256)
	s.x("type", "  ALPHA, Alpha, beta ")
	s.check(badge() != initial, "union did not change the preview")
	s.click(91, 500)
	s.check(badge() == initial, "intersection should leave only Alpha excluded")
	search(455, "alpha")
	s.click(252, 241)
	s.check(badge() != initial, "exception did not override the explicit choice")
	s.shot("pool")
	save()
	open()
	s.click(213, 110)
	s.x("key", "Home", "Down", "Return")
	s.click(814, 614)
	s.check(len(s.windows()) == 2, "unavailable selection carried over into a different mode")
	search(124, "offline")
	s.click(188, 242)
	s.click(814, 614)
	s.check(len(s.windows()) == 2, "empty candidate set was accepted")
	s.click(92, 500)
	save()
	open()
	s.click(817, 111)
	save()
	s.check(s.ops() == "status,status,status"+strings.Repeat(",set_pool,status", 3), "unexpected retry: %s", s.ops())
	s.closeUI(p, win)
}

func TestProbes(t *testing.T) {
	s := isolated(t)
	settings := object{"daily_limit": 5000, "interval_minutes": 60, "standby_seconds": 150, "full_hours": 18}
	const scheduled = 2000 // Synthetic usage below the configured limit.
	probes := object{"settings": settings, "day": time.Now().Format(time.DateOnly), "scheduled": scheduled,
		"standby": 500, "recovery": 8, "manual": 2, "last_full": s.now - 3600, "deferred": 7}
	s.saveProbes = func(edit object) object {
		want := object{"daily_limit": 0.0, "interval_minutes": 30.0, "standby_seconds": 120.0, "full_hours": 12.0}
		if !reflect.DeepEqual(edit, want) {
			t.Errorf("got settings %v, want %v", edit, want)
		}
		return object{"v": 1, "ok": false, "message": "探测设置已变化，请重新确认"}
	}
	s.serve(normal)
	p, win := s.start()
	s.click(470, 698)
	s.check(len(s.windows()) == 1, "old backend exposed probe settings")
	for _, writable := range []bool{false, true} {
		s.Lock()
		s.data["probes"], s.data["monitoring"] = probes, writable
		s.Unlock()
		s.x("windowfocus", win, "key", "F5")
		time.Sleep(350 * time.Millisecond)
		s.click(470, 698)
		s.wait(4, "probe editor", func() bool { return len(s.windows()) == 2 })
		s.x("windowfocus", s.windows()[1])
		if !writable {
			s.click(650, 610)
			s.wait(3, "close read-only dialog", func() bool { return len(s.windows()) == 1 })
			s.readOnly()
		}
	}
	s.shot("probes")
	s.click(280, 570)
	s.click(520, 355)
	s.x("key", "ctrl+a", "0")
	s.click(650, 613)
	s.wait(4, "refresh after stale write", func() bool { return strings.HasSuffix(s.ops(), "set_probes,status") })
	s.shot("probe-stale")
	s.closeUI(p, win)
	s.check(s.ops() == "status,status,status,set_probes,status", "unexpected requests: %s", s.ops())
}
