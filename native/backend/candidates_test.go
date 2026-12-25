package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/policy"
	"errors"
	"os"
	"slices"
	"testing"
)

func TestDiscoverCandidates(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/desktop.json", []byte(`{"groups":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := desktopConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"US-1", "plain", "德国", "美国", "🇺🇸"}
	p := map[string]*Proxy{
		"自选":         {Type: "Selector", Now: "plain", All: append(slices.Clone(want), "plain", "DIRECT", "reject", "auto", "missing")},
		"DIRECT":     {Type: "Direct"},
		"reject":     {Type: "RejectDrop"},
		"auto":       {Type: "URLTest", Now: "plain", All: want},
		"unattached": {Type: "Trojan", Only: "demo"},
	}
	for _, n := range want {
		p[n] = &Proxy{Type: "Trojan"}
	}
	check := func() {
		t.Helper()
		i, err := inventory(c, p)
		if err != nil || !slices.Equal(i.Groups, []string{"自选"}) || !slices.Equal(i.Names, want) {
			t.Fatal(err, i.Groups, i.Names)
		}
	}
	check()
	p["GLOBAL"] = &Proxy{Type: "Selector", Now: "plain", All: []string{"自选", "plain"}}
	check()
	p["其它"] = &Proxy{Type: "Selector", Now: "美国", All: []string{"美国"}}
	if _, err = inventory(c, p); !errors.Is(err, selectGroup) {
		t.Fatal("ambiguous selectors", err)
	}
	p["GLOBAL"].Now = "自选"
	check()
	p["自选"].All = []string{"auto"}
	p["自选"].Now = "auto"
	if _, err = inventory(c, p); !errors.Is(err, selectGroup) {
		t.Fatal("wrong selector while the active group is empty", err)
	}
}

func TestWritableGroups(t *testing.T) {
	a, f := makeTest(t)
	f.p["AI"].All = []string{"main"}
	f.p["GLOBAL"].All = []string{"A", "B", "B"}
	i, err := f.Inventory(t.Context())
	if err != nil || !slices.Equal(i.Names, []string{"A", "B"}) {
		t.Fatal(err, i.Names)
	}
	if err = a.run(t.Context(), request(t, a, "switch", "B")); err != nil || !slices.Equal(f.writes, []string{"main", "GLOBAL"}) {
		t.Fatal(err, f.writes)
	}
	delete(f.p, "AI")
	delete(f.p, "GLOBAL")
	f.c.Groups, f.c.Source = nil, ""
	a.c = f.c
	f.fail["C"] = "network"
	if err = a.run(t.Context(), request(t, a, "switch", "C")); !errors.Is(err, rejected) || f.p["main"].Now != "B" || exists(a.journal()) {
		t.Fatal("auto-group rollback", err)
	}
}

func TestCandidateScope(t *testing.T) {
	a, f := makeTest(t)
	ctx := t.Context()
	set := func(mode string, names ...string) error {
		r := request(t, a, "set_pool", "")
		r.Pool = &control.Pool{Mode: mode, Names: append([]string{}, names...)}
		return a.run(ctx, r)
	}
	before := request(t, a, "switch", "B")
	if err := set("exclude", "B"); err != nil {
		t.Fatal(err)
	}
	out, err := a.status(ctx)
	if err != nil || len(out["nodes"].([]reply)) != 2 || len(out["pool"].(control.PoolStatus).Available) != 3 || len(f.writes) != 0 {
		t.Fatal("status after exclusion", err)
	}
	if !errors.Is(a.run(ctx, before), changed) || !errors.Is(a.run(ctx, request(t, a, "switch", "B")), rejected) ||
		!errors.Is(set("include", "new"), changed) || !errors.Is(set("exclude", "A", "B", "C"), emptyCandidates) {
		t.Fatal("invalid selection accepted")
	}
	if err = set("include", "C"); err != nil {
		t.Fatal(err)
	}
	if err = a.run(ctx, Request{Op: "standby"}); err != nil || !slices.Equal(mustState(t, a).Pool, []string{"C"}) {
		t.Fatal("standby ignored scope", err)
	}
	delete(f.p, "C")
	for _, op := range []string{"standby", "full", "primary"} {
		if !errors.Is(a.run(ctx, Request{Op: op}), emptyCandidates) || len(f.writes) != 0 {
			t.Fatal("silently widened scope", op)
		}
	}
	out, err = a.status(ctx)
	if err != nil || len(out["nodes"].([]reply)) != 0 || len(out["pool"].(control.PoolStatus).Available) != 2 {
		t.Fatal("cannot edit stale selection", err)
	}
	f.p["C"] = &Proxy{Type: "Trojan"}
	f.health = "network"
	if err = a.run(ctx, Request{Op: "primary"}); err != nil || mustState(t, a).Current != "C" {
		t.Fatal("recovery ignored scope", err)
	}
	if err = set("all"); err != nil || mustState(t, a).scope().Mode != "all" {
		t.Fatal("reset failed", err)
	}
}

func TestFullScopePreservesHistory(t *testing.T) {
	a, f := makeTest(t)
	s := mustState(t, a)
	s.History["B"] = []policy.History{{Timestamp: now(), MedianMS: 42}}
	s.Pending, s.Pool = "B", []string{"B"}
	i, err := f.Inventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.setPool(i, &control.Pool{Mode: "include", Names: []string{"C"}}); err != nil {
		t.Fatal(err)
	}
	if s.Pending != "" || len(s.Pool) > 0 || s.save(a.c.State) != nil {
		t.Fatal("stale standby or proposal")
	}
	if err := a.run(t.Context(), Request{Op: "full"}); err != nil {
		t.Fatal(err)
	}
	s = mustState(t, a)
	if s.Current != "C" || len(s.History["B"]) != 1 || f.calls.Load() != int32((a.c.First+a.c.Second)*len(a.c.URLs)) {
		t.Fatal("wrong scan scope", s.Current, f.calls.Load())
	}
}

func TestDynamicRules(t *testing.T) {
	const spare = "美国 02"
	p := map[string]*Proxy{
		"自选":      {Type: "Selector", Now: "日本 A", All: []string{"美国 Fast", spare, "日本 A", "线路 B"}},
		"美国 Fast": {Type: "Trojan", Provider: "alpha"},
		spare:     {Type: "Trojan", Provider: "beta"},
		"日本 A":    {Type: "Trojan", Provider: "alpha"},
		"线路 B":    {Type: "Trojan"},
	}
	inventoryNow := func() Inventory {
		i, err := inventory(Config{}, p)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	s := &State{}
	rule := control.Pool{Mode: "exclude", Names: []string{}, Regions: []string{"US"}, Exceptions: []string{spare}}
	i := inventoryNow()
	if err := s.setPool(i, &rule); err != nil {
		t.Fatal(err)
	}
	p["自选"].All = append(p["自选"].All, "US-03", "JP-04")
	p["US-03"], p["JP-04"] = &Proxy{Type: "Trojan"}, &Proxy{Type: "Trojan"}
	i = inventoryNow()
	if got := i.filtered(s.scope()); !slices.Equal(got, []string{"JP-04", "日本 A", "线路 B", spare}) {
		t.Fatal("subscription refresh", got)
	}
	rule = control.Pool{Mode: "include", Names: []string{"线路 B"}, Regions: []string{"US"}, Sources: []string{"alpha"}, Keywords: []string{"FAST", "备用"}, MatchAll: true}
	if got := i.filtered(rule); !slices.Equal(got, []string{"线路 B", "美国 Fast"}) {
		t.Fatal("match all with explicit picks", got)
	}
	rule.MatchAll = false
	rule.Exceptions = []string{"线路 B", "美国 Fast"}
	if got := i.filtered(rule); !slices.Equal(got, []string{"US-03", "日本 A", spare}) {
		t.Fatal("match any with exceptions", got)
	}
	if got := i.filtered(control.Pool{Mode: "include", Names: []string{}, Regions: []string{"ZZ"}}); !slices.Equal(got, []string{"线路 B"}) {
		t.Fatal("unclassified region", got)
	}
}

func TestProviderChangedDuringSwitch(t *testing.T) {
	a, f := makeTest(t)
	f.p["B"].Provider = "alpha"
	r := request(t, a, "set_pool", "")
	r.Pool = &control.Pool{Mode: "include", Names: []string{}, Sources: []string{"alpha"}}
	f.p["B"].Provider = "beta"
	if !errors.Is(a.run(t.Context(), r), changed) {
		t.Fatal("accepted stale source")
	}
	f.p["B"].Provider = "alpha"
	if err := a.run(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	f.change = func() { f.p["B"].Provider = "beta" }
	if err := a.run(t.Context(), request(t, a, "switch", "B")); !errors.Is(err, changed) || f.p["main"].Now != "A" || f.p["GLOBAL"].Now != "A" || exists(a.journal()) {
		t.Fatal("source change did not roll back", err)
	}
}
