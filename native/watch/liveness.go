//go:build linux

// Package watch correlates proxy log events and checks the local proxy's health.
// Neither watcher runs commands. All container actions are supplied by the host.
package watch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// Container is the host's view of the instance bound to the probe address.
// Eligible means it meets all host-specific restart policy checks.
type Container struct {
	ID        string
	StartedAt time.Time
	Running   bool
	Eligible  bool
}

func (c Container) eligible(now time.Time) bool {
	return c.Running && c.Eligible && c.ID != "" && !c.StartedAt.IsZero() &&
		now.Sub(c.StartedAt) > 180*time.Second
}

func (c Container) same(other Container) bool {
	return c.ID == other.ID && c.StartedAt.Equal(other.StartedAt)
}

// Liveness counts consecutive transport failures for one running instance.
// The zero values of Assigned, Probe and Now use local interfaces, direct HTTP
// and the system clock. Guard must call its callback synchronously at most once.
// Restart must target the inspected container by ID. Do not copy after use.
type Liveness struct {
	IP         string
	BudgetPath string
	Inspect    func(context.Context) (Container, error)
	Guard      func(context.Context, func() error) error
	Restart    func(context.Context, Container) error
	Assigned   func(string) bool
	Probe      func(context.Context, string) error
	Now        func() time.Time

	mu       sync.Mutex
	previous Container
	failures int
}

func assignedLocalIP(ip string) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.String() == ip {
			return true
		}
	}
	return false
}

func (l *Liveness) target() (string, error) {
	ip, err := netip.ParseAddr(l.IP)
	if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() || l.IP == "255.255.255.255" {
		return "", errors.New("probe requires a numeric local IPv4 address")
	}
	assigned := l.Assigned
	if assigned == nil {
		assigned = assignedLocalIP
	}
	if !assigned(l.IP) {
		return "", errors.New("probe IPv4 address is not assigned locally")
	}
	return "http://" + ip.String() + ":8317/v1/models", nil
}

func directHTTP(ctx context.Context, target string) error {
	// A single RoundTrip never follows redirects, even those with malformed
	// Location headers. Do not use environment proxies or pooled connections.
	return httpResponse(ctx, target, &http.Transport{DisableKeepAlives: true})
}

func httpResponse(ctx context.Context, target string, transport http.RoundTripper) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		resp.Body.Close()
		return nil // An HTTP error status still proves liveness.
	}
	return err
}

func (l *Liveness) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *Liveness) checkHTTP(ctx context.Context) (bool, error) {
	target, err := l.target()
	if err != nil {
		return false, err
	}
	probe := l.Probe
	if probe == nil {
		probe = directHTTP
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	err = probe(ctx, target)
	return err == nil, ctx.Err() // Caller cancellation is never a probe failure.
}

// Check returns alive, failed, ineligible, changed, limited, or restarted.
// A failed transport probe is a normal observation. Errors mean the host
// should report a configuration, inspection, guard, budget, or restart failure.
func (l *Liveness) Check(ctx context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Inspect == nil || l.Guard == nil || l.Restart == nil || l.BudgetPath == "" {
		return "failed", errors.New("liveness requires Inspect, Guard, Restart and BudgetPath")
	}
	alive, err := l.checkHTTP(ctx)
	if err != nil || alive {
		l.failures = 0
		if err != nil {
			return "failed", err
		}
		return "alive", nil
	}
	instance, err := l.Inspect(ctx)
	if err != nil {
		l.failures = 0
		return "failed", err
	}
	if !instance.eligible(l.now()) {
		l.failures = 0
		return "ineligible", nil
	}
	if !l.previous.same(instance) {
		l.previous, l.failures = instance, 0
	}
	l.failures++
	if l.failures < 3 {
		return "failed", nil
	}
	l.failures = 0
	result := "failed"
	err = l.Guard(ctx, func() error {
		alive, err := l.checkHTTP(ctx)
		if err != nil {
			return err
		}
		if alive {
			result = "alive"
			return nil
		}
		current, err := l.Inspect(ctx)
		if err != nil {
			return err
		}
		if !current.same(instance) {
			result = "changed"
			return nil
		}
		now := l.now()
		if !current.eligible(now) {
			result = "ineligible"
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		allowed, err := reserveAttempt(l.BudgetPath, now)
		if err != nil {
			return err
		}
		if !allowed {
			result = "limited"
			return nil
		}
		// Reserve before restarting. A failed command must also spend budget.
		if err := l.Restart(ctx, current); err != nil {
			return err
		}
		result = "restarted"
		return nil
	})
	return result, err
}
