package backend

import (
	"context"
	"io"
	"maps"
	"os"
	"slices"
	"sync"
)

// RunDemo serves the desktop protocol with a simulated controller. It uses
// the normal decision engine and switch journal, isolated to this session.
func RunDemo(ctx context.Context, in io.Reader, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "node-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	c := desktopDefaults(dir)
	c.Source = "Demo"
	c.Groups = []string{c.Source}
	c.URLs = []string{"demo-a", "demo-b"}
	// JP and SG are close enough that automatic scans keep either selection.
	m := &demoController{
		c:       c,
		current: "JP Demo",
		delays:  map[string]int{"JP Demo": 48, "SG Demo": 52, "US Demo": 160},
	}
	a := &Agent{
		c: c, m: m, line: &lineHealth{}, store: newMemoryHistory(),
		online: func() bool { return true },
	}
	i, err := a.inventory(ctx)
	if err != nil {
		return err
	}
	initial := &State{Current: i.Current, Selected: i.Current, Observed: i.Choices, Linked: true}
	if err = a.saveStable(ctx, i, initial, true); err != nil {
		return err
	}
	// Seed the first status with genuine policy output and simulated samples.
	if err = a.run(ctx, Request{Op: "full"}); err != nil {
		return err
	}
	return a.runService(ctx, m, func(ctx context.Context) error {
		return a.control().Serve(ctx, in, out)
	}, nil)
}

type demoController struct {
	c      Config
	delays map[string]int // Immutable after construction.

	mu      sync.Mutex
	current string
}

func (m *demoController) Inventory(ctx context.Context) (Inventory, error) {
	if err := ctx.Err(); err != nil {
		return Inventory{}, err
	}
	m.mu.Lock()
	current := m.current
	m.mu.Unlock()
	names := slices.Sorted(maps.Keys(m.delays))
	proxies := map[string]*Proxy{
		m.c.Source: {Type: "Selector", Now: current, All: names},
	}
	for _, name := range names {
		proxies[name] = &Proxy{Type: "Demo", Provider: "Demo"}
	}
	return inventory(m.c, proxies)
}

func (m *demoController) Delay(ctx context.Context, name, _, _ string, _ int) (int, error) {
	return m.delays[name], ctx.Err()
}

func (m *demoController) Select(ctx context.Context, group, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if group != m.c.Source || m.delays[name] == 0 {
		return rejected
	}
	m.current = name
	return nil
}

func (m *demoController) Validate(ctx context.Context, target string, _, _ bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil || target != "" && target != m.current {
		return "inconclusive"
	}
	// US passes the delay precheck but fails only after the selector is changed.
	if m.current == "US Demo" {
		return "network"
	}
	return "success"
}

func (*demoController) alive(ctx context.Context) error           { return ctx.Err() }
func (*demoController) Rule(ctx context.Context, _ bool) error    { return ctx.Err() }
func (*demoController) Cleanup(context.Context, string, []string) {}
