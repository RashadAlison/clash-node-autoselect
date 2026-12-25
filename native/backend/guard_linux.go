//go:build linux && cgo && linuxservice

package backend

import (
	"clash-node-autoselect/native/internal/localfile"
	"clash-node-autoselect/native/watch"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type supervisor struct {
	online         func() bool
	blocked        func() bool
	lock           func(func() error) error
	alive          func(context.Context) error
	egress         func(context.Context) bool
	owner, recycle func(context.Context) error
	failures       int
	last           time.Time
}

func (s *supervisor) tick(ctx context.Context, t time.Time) error {
	if !s.online() || s.blocked() {
		s.failures = 0
		return nil
	}
	failure := s.alive(ctx)
	if failure == nil || !errors.Is(failure, controllerDown) && !errors.Is(failure, context.DeadlineExceeded) {
		s.failures = 0
		return failure
	}
	s.failures++
	if s.failures < 3 || t.Sub(s.last) < 120*time.Second || ctx.Err() != nil {
		return nil
	}
	confirmed := false
	err := s.lock(func() error {
		if !s.online() || s.blocked() || s.egress(ctx) {
			return nil
		}
		err := s.alive(ctx)
		confirmed = errors.Is(err, controllerDown) || errors.Is(err, context.DeadlineExceeded)
		return nil
	})
	if err != nil || !confirmed || s.blocked() || !s.online() || ctx.Err() != nil {
		return err
	}
	// The owner helper and its systemd hooks acquire the same lifecycle lock.
	s.failures = 0
	s.last = t
	e := s.owner(ctx)
	after := s.alive(ctx)
	if after == nil || errors.Is(after, authFailed) || ctx.Err() != nil {
		return after
	}
	if s.blocked() || !s.online() || s.egress(ctx) {
		return e
	}
	if err = s.recycle(ctx); err != nil {
		return err
	}
	if err = s.alive(ctx); err != nil {
		return err
	}
	if !s.egress(ctx) {
		return inconclusive
	}
	return nil
}
func command(ctx context.Context, timeout int, name string, args ...string) error {
	child, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(child, name, args...)
	cmd.WaitDelay = time.Second
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8", "HOME=/root"}
	return cmd.Run()
}
func cpaIP(path string) (string, error) {
	b, e := localfile.Read(path, 1<<20)
	var cfg struct {
		Endpoint string `json:"cpa_base_url"`
	}
	if e != nil || json.Unmarshal(b, &cfg) != nil {
		return "", inconclusive
	}
	u, e := url.Parse(cfg.Endpoint)
	if e != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Port() != "8317" || strings.TrimRight(u.Path, "/") != "/v1" && strings.TrimRight(u.Path, "/") != "" {
		return "", inconclusive
	}
	addr, e := netip.ParseAddr(u.Hostname())
	if e != nil || !addr.Is4() || addr.IsUnspecified() || addr.IsMulticast() {
		return "", inconclusive
	}
	return addr.String(), nil
}

var validID = regexp.MustCompile("^[a-f0-9]{64}$")

func inspectCPA(ctx context.Context) (watch.Container, error) {
	child, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(child, "/usr/bin/docker", "inspect", "--format", `{"id":"{{.Id}}","state":{{json .State}}}`, "cli-proxy-api")
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root"}
	cmd.WaitDelay = time.Second
	b, e := cmd.Output()
	if e != nil || len(b) > 1<<20 {
		return watch.Container{}, inconclusive
	}
	var v struct {
		ID    string
		State struct {
			Status                      string
			StartedAt                   time.Time
			Paused, Restarting, Running bool
		}
	}
	if json.Unmarshal(b, &v) != nil || !validID.MatchString(v.ID) {
		return watch.Container{}, inconclusive
	}
	return watch.Container{ID: v.ID, StartedAt: v.State.StartedAt, Running: v.State.Running, Eligible: !v.State.Paused && !v.State.Restarting && v.State.Status == "running"}, nil
}
func cpaLoop(ctx context.Context, c Config) {
	path := c.home + "/.config/clash-node-autoselect/config.json"
	var l *watch.Liveness
	for wait(ctx, 30*time.Second) {
		ip, e := cpaIP(path)
		if e != nil || c.blocked() {
			l = nil
			continue
		}
		if l == nil || l.IP != ip {
			l = &watch.Liveness{IP: ip, BudgetPath: filepath.Join(filepath.Dir(c.State), "cpa-watchdog-restarts.json"), Inspect: inspectCPA,
				Guard: func(ctx context.Context, run func() error) error {
					return c.withLock(func() error {
						current, e := cpaIP(path)
						if e != nil || current != ip || c.blocked() {
							return changed
						}
						return run()
					})
				}, Restart: func(ctx context.Context, inst watch.Container) error {
					if !validID.MatchString(inst.ID) || c.blocked() {
						return changed
					}
					return command(ctx, 25, "/usr/bin/docker", "restart", "--time", "10", inst.ID)
				}}
		}
		result, e := l.Check(ctx)
		if e != nil || result == "restarted" || result == "limited" {
			log.Print("CPA 本地存活检查 ", result)
		}
	}
}

var validOwnerName = regexp.MustCompile("^[a-z_][a-z0-9_-]{0,31}$")

// The root-owned handover marker, never a user's configuration or HOME,
// selects the account allowed to run the recovery helper.
func guardOwner(home string, lookup func(string) (*user.User, error)) (string, error) {
	name := filepath.Base(home)
	if home != "/home/"+name || !validOwnerName.MatchString(name) {
		return "", errors.New("接管主目录无效")
	}
	account, e := lookup(name)
	if e != nil || account.Uid == "0" || account.Gid == "0" || account.Username != name || account.HomeDir != home {
		return "", errors.New("接管账号与系统记录不符")
	}
	return name, nil
}

func guard(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("守护进程未授权")
	}
	home, e := authorizedHome()
	if e != nil {
		return e
	}
	owner, e := guardOwner(home, user.Lookup)
	if e != nil {
		return e
	}
	c := linuxDefaults(home)
	m := linuxMihomo(c, false)
	defer m.close()
	s := supervisor{online: uplink, blocked: c.blocked, lock: c.withLock, alive: m.alive,
		egress: func(ctx context.Context) bool {
			for _, ch := range []Check{c.Checks[0], {"Cloudflare", "https://cp.cloudflare.com/generate_204", []int{204}}} {
				if m.directCheck(ctx, ch, 4*time.Second) == "success" {
					return true
				}
			}
			return false
		},
		owner: func(ctx context.Context) error {
			return command(ctx, 145, "/usr/sbin/runuser", "-u", owner, "--", "/usr/local/libexec/clash-mihomo-autostart", "--recover")
		},
		recycle: func(ctx context.Context) error {
			return command(ctx, 150, "/usr/bin/systemctl", "restart", "clash-verge-service.service")
		}}
	done := make(chan struct{})
	go func() { defer close(done); cpaLoop(ctx, c) }()
	for d := 30 * time.Second; wait(ctx, d); d = 10 * time.Second {
		if err := s.tick(ctx, time.Now()); err != nil && !errors.Is(err, authFailed) {
			log.Print("控制器守护复查未通过")
		}
	}
	<-done
	return nil
}
