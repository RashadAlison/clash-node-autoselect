//go:build linux

package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestHTTP(t *testing.T) {
	for _, status := range []int{200, 301, 400, 429, 500, 503} {
		n := 0
		err := httpResponse(t.Context(), "http://192.0.2.1:8317/v1/models", roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n++
			if r.Method != "GET" || r.URL.Host != "192.0.2.1:8317" {
				t.Fatal("unexpected target")
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{"Location": {"http://example.invalid/"}}}, nil
		}))
		if n != 1 || err != nil {
			t.Fatal(n, err)
		}
	}
	l := &Liveness{Assigned: func(string) bool { return true }}
	for _, ip := range []string{"", "proxy", "::1", "192.0.2.1:8317", "0.0.0.0", "224.0.0.1", "192.0.2.1@other", "192.0.2.01"} {
		l.IP = ip
		if _, err := l.target(); err == nil {
			t.Errorf("accepted %q", ip)
		}
	}
	l.IP = "192.0.2.1"
	l.Assigned = func(string) bool { return false }
	if _, err := l.target(); err == nil {
		t.Fatal("accepted unassigned IPv4")
	}
}

func TestLiveness(t *testing.T) {
	now := epoch
	instance := Container{ID: "one", StartedAt: now.Add(-time.Hour), Running: true, Eligible: true}
	inGuard, alive, recovered, changed := false, false, false, false
	restarts := 0
	budgetPath := filepath.Join(t.TempDir(), "budget.json")
	l := &Liveness{
		IP: "192.0.2.1", BudgetPath: budgetPath, Now: func() time.Time { return now },
		Assigned: func(string) bool { return true },
		Probe: func(_ context.Context, url string) error {
			if url != "http://192.0.2.1:8317/v1/models" {
				t.Fatal(url)
			}
			if alive || inGuard && recovered {
				return nil
			}
			return errors.New("transport error")
		},
		Inspect: func(context.Context) (Container, error) {
			obj := instance
			if inGuard && changed {
				obj.ID = "another"
			}
			return obj, nil
		},
		Guard: func(_ context.Context, fn func() error) error {
			inGuard = true
			defer func() { inGuard = false }()
			return fn()
		},
		Restart: func(_ context.Context, c Container) error {
			if !inGuard || c.ID != instance.ID {
				t.Fatal("unguarded restart")
			}
			if _, err := os.Stat(budgetPath); err != nil {
				t.Fatal("budget not durable before restart")
			}
			restarts++
			return nil
		},
	}
	step := func(want string) {
		t.Helper()
		got, err := l.Check(t.Context())
		if err != nil || got != want {
			t.Fatalf("got %s %v want %s", got, err, want)
		}
	}
	triple := func(want string) { t.Helper(); step("failed"); step("failed"); step(want) }
	step("failed")
	alive = true
	step("alive")
	alive = false
	instance.StartedAt = now.Add(-180 * time.Second)
	step("ineligible")
	instance.StartedAt = now.Add(-181 * time.Second)
	step("failed")
	instance.ID = "second"
	changed = true
	triple("changed")
	changed = false
	recovered = true
	triple("alive")
	recovered = false
	triple("restarted")
	triple("limited")
	now = now.Add(600 * time.Second)
	triple("restarted")
	now = now.Add(600 * time.Second)
	triple("limited")
	now = epoch.Add(time.Hour)
	triple("restarted")
	if restarts != 3 {
		t.Fatal(restarts)
	}
	info, err := os.Stat(budgetPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("mode", err)
	}
	l.Restart = func(context.Context, Container) error { return errors.New("test failure") }
	now = now.Add(time.Hour)
	step("failed")
	step("failed")
	if _, err = l.Check(t.Context()); err == nil {
		t.Fatal("restart failure lost")
	}
	triple("limited")
}

func TestBudget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "budget")
	for _, invalid := range []string{
		"", "null", "{}", `{"version":2,"attempts":[]}`, `{"version":1,"attempts":null}`,
		`{"version":1,"attempts":["1"]}`, `{"version":1,"attempts":[null]}`,
		`{"version":1,"attempts":[-1]}`, `{"version":1,"attempts":[1900000000]}`,
		`{"version":1,"attempts":[],"attempts":[]}`, `{"version":1,"attempts":[]}{}`,
		`{"version":1,"attempts":[],"extra":true}`,
		fmt.Sprintf(`{"version":1,"attempts":[%s1]}`, strings.Repeat("1,", 100)),
		strings.Repeat(" ", maxBudgetBytes) + `{"version":1,"attempts":[]}`,
	} {
		if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if allowed, err := reserveAttempt(path, epoch); err == nil || allowed {
			t.Fatalf("invalid budget accepted (%d bytes)", len(invalid))
		}
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"attempts":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{path, path + ".link"}, {dir, dir + ".link"}} {
		link := pair[1]
		if pair[0] == dir {
			link = filepath.Join(dir, "loop")
		}
		if err := os.Symlink(pair[0], link); err != nil {
			t.Fatal(err)
		}
		if pair[0] == dir {
			link = filepath.Join(link, "budget")
		}
		if allowed, err := reserveAttempt(link, epoch); err == nil || allowed {
			t.Fatal("symlink accepted")
		}
	}
	if allowed, err := reserveAttempt(path, epoch); err != nil || !allowed {
		t.Fatal("valid budget rejected", err)
	}
}
