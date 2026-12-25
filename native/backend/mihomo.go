package backend

import (
	"bytes"
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/policy"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Proxy struct {
	Type, Now string
	All       []string
	History   []struct {
		Time  time.Time
		Delay int
	}
	Provider string `json:"provider-name"`
	Only     string `json:"-"`
}
type Inventory struct {
	Proxies           map[string]*Proxy
	Groups            []string
	Names             []string
	available         []string // Sorted names before applying the user's rules.
	metadata          []control.PoolMeta
	Choices           map[string]string
	Current, Revision string
	meter             *probeMeter // Shared only by the serial phases of one selection task.
}
type Backend interface {
	lineChecker
	Inventory(context.Context) (Inventory, error)
	Delay(context.Context, string, string, string, int) (int, error)
	Select(context.Context, string, string) error
	Rule(context.Context, bool) error
	Cleanup(context.Context, string, []string)
}

var redir = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type Mihomo struct {
	c           Config
	detected    atomic.Pointer[string]
	http, proxy *http.Client

	credential func() (string, error)
	readOnly   bool
}

func newMihomo(c Config, ro bool) *Mihomo {
	u, _ := url.Parse(c.Proxy)
	tr := func() *http.Transport {
		return &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 20 * time.Second}).DialContext, MaxIdleConns: 12, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 4 * time.Second, ResponseHeaderTimeout: 10 * time.Second}
	}
	proxy := tr()
	proxy.Proxy = http.ProxyURL(u)
	proxy.DisableKeepAlives = true
	m := &Mihomo{c: c, readOnly: ro, http: &http.Client{Transport: tr(), CheckRedirect: redir}, proxy: &http.Client{Transport: proxy, CheckRedirect: redir}}

	return m
}
func (m *Mihomo) close() { m.http.CloseIdleConnections(); m.proxy.CloseIdleConnections() }

var authFailed = errors.New("控制器鉴权材料不可用")
var controllerDown = errors.New("控制器不可用")

func (m *Mihomo) call(ctx context.Context, method, path string, body, out any) error {
	if m.readOnly && (method != "GET" || strings.Contains(path, "/delay?") || strings.Contains(path, "/healthcheck?")) {
		return errors.New("只读实例禁止此请求")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if m.credential == nil {
		return authFailed
	}
	secret, e := m.credential()
	if e != nil || secret == "" {
		return authFailed
	}
	var data []byte
	if body != nil {
		data, e = json.Marshal(body)
		if e != nil {
			return e
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(m.c.Controller, "/")+path, bytes.NewReader(data))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, e := m.http.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return controllerDown
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return authFailed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("controller %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 12<<20))
	if e != nil {
		return controllerDown
	}
	if out != nil {
		if json.Unmarshal(b, out) != nil {
			return controllerDown
		}
	}
	return nil
}
func (m *Mihomo) alive(ctx context.Context) error {
	var v struct{ Version string }
	if e := m.call(ctx, "GET", "/version", nil, &v); e != nil {
		return e
	}
	if v.Version == "" {
		return controllerDown
	}
	return nil
}
func leaf(p map[string]*Proxy, start string) string {
	seen := map[string]bool{}
	for n := start; !seen[n]; {
		seen[n] = true
		item := p[n]
		if item == nil {
			return ""
		}
		switch item.Type {
		case "Selector", "URLTest", "Fallback", "LoadBalance":
			n = item.Now
		default:
			return n
		}
	}
	return ""
}
func (m *Mihomo) Inventory(ctx context.Context) (Inventory, error) {
	var inv Inventory
	if e := m.call(ctx, "GET", "/proxies", nil, &inv); e != nil {
		return inv, e
	}
	var pv struct {
		Providers map[string]struct{ Proxies []json.RawMessage }
	}
	if e := m.call(ctx, "GET", "/providers/proxies", nil, &pv); e != nil {
		return inv, e
	}
	if len(inv.Proxies) == 0 {
		return inv, controllerDown
	}
	for _, provider := range slices.Sorted(maps.Keys(pv.Providers)) {
		for _, v := range pv.Providers[provider].Proxies {
			var n struct {
				Name string
				Proxy
			}
			if json.Unmarshal(v, &n) != nil || n.Name == "" || inv.Proxies[n.Name] != nil {
				continue
			}
			n.Only = provider
			n.Provider = provider
			inv.Proxies[n.Name] = &n.Proxy
		}
	}
	c := m.c
	if len(c.Groups) > 0 {
		return inventory(c, inv.Proxies)
	}
	// Pin discovery for this host. A subscription refresh must not silently
	// move write authority to an unrelated selector.
	if g := m.detected.Load(); g != nil {
		c.Groups = []string{*g}
		return inventory(c, inv.Proxies)
	}
	// A restart must not silently transfer a saved selection policy to
	// another group when a provider is temporarily missing.
	if s, err := loadState(c.State); err == nil && len(s.Observed) == 1 {
		c.Groups = slices.Collect(maps.Keys(s.Observed))
		if slices.ContainsFunc(c.Exits, func(slot Slot) bool { return slot.Group == c.Groups[0] }) {
			return Inventory{}, selectGroup
		}
	} else if err != nil && !os.IsNotExist(err) {
		return Inventory{}, err
	}
	i, err := inventory(c, inv.Proxies)
	if err != nil {
		return Inventory{}, selectGroup
	}
	group := i.Groups[0]
	if !m.detected.CompareAndSwap(nil, &group) && *m.detected.Load() != group {
		return Inventory{}, changed
	}
	return i, nil
}
func (m *Mihomo) routeGroup() string {
	if len(m.c.Groups) > 0 {
		return m.c.Groups[0]
	}
	if group := m.detected.Load(); group != nil {
		return *group
	}
	return ""
}
func (m *Mihomo) Select(ctx context.Context, group, node string) error {
	path := "/proxies/" + url.PathEscape(group)
	if e := m.call(ctx, "PUT", path, map[string]string{"name": node}, nil); e != nil {
		return e
	}
	var item Proxy
	if e := m.call(ctx, "GET", path, nil, &item); e != nil {
		return e
	}
	if item.Now != node {
		return errors.New("选择读回不一致")
	}
	return nil
}
func (m *Mihomo) Rule(ctx context.Context, fix bool) error {
	var mode struct{ Mode string }
	if e := m.call(ctx, "GET", "/configs", nil, &mode); e != nil {
		return e
	}
	if strings.EqualFold(mode.Mode, "rule") {
		return nil
	}
	if fix && m.c.EnforceRule {
		if e := m.call(ctx, "PATCH", "/configs", map[string]string{"mode": "rule"}, nil); e != nil {
			return e
		}
		return m.Rule(ctx, false)
	}
	return errors.New("非规则模式")
}
func (m *Mihomo) Delay(ctx context.Context, n, provider, endpoint string, timeout int) (int, error) {
	path := "/proxies/" + url.PathEscape(n) + "/delay"
	if provider != "" {
		path = "/providers/proxies/" + url.PathEscape(provider) + "/" + url.PathEscape(n) + "/healthcheck"
	}
	path += "?timeout=" + strconv.Itoa(timeout) + "&url=" + url.QueryEscape(endpoint)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout+750)*time.Millisecond)
	defer cancel()
	var r struct{ Delay int }
	e := m.call(ctx, "GET", path, nil, &r)
	if e != nil {
		return 0, e
	}
	return max(0, r.Delay), nil
}

type Connection struct {
	ID       string
	Chains   []string
	Metadata struct {
		SourcePort any
		Host       string
	}
}

func (m *Mihomo) connections(ctx context.Context) ([]Connection, error) {
	var r struct{ Connections []Connection }
	e := m.call(ctx, "GET", "/connections", nil, &r)
	return r.Connections, e
}
func (m *Mihomo) Cleanup(ctx context.Context, old string, groups []string) {
	if old == "" {
		return
	}
	cs, e := m.connections(ctx)
	if e != nil {
		return
	}
	for _, c := range cs {
		if c.ID == "" || !slices.Contains(c.Chains, old) {
			continue
		}
		for _, g := range groups {
			if slices.Contains(c.Chains, g) {
				_ = m.call(ctx, "DELETE", "/connections/"+url.PathEscape(c.ID), nil, nil)
				break
			}
		}
	}
}
func classifyStatus(code int) string {
	switch code {
	case 401, 403:
		return "auth"
	case 429:
		return "rate_limit"
	case 0:
		return "network"
	}
	if code >= 500 {
		return "upstream"
	}
	return "inconclusive"
}
func (m *Mihomo) directCheck(ctx context.Context, ch Check, limit time.Duration) string {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "GET", ch.URL, nil)
	if e != nil {
		return "invalid"
	}
	r, e := m.proxy.Do(req)
	if e != nil {
		return "network"
	}
	defer r.Body.Close()
	if slices.Contains(ch.Statuses, r.StatusCode) {
		return "success"
	}
	return classifyStatus(r.StatusCode)
}
func (m *Mihomo) Validate(ctx context.Context, target string, reuse, fast bool) string {
	if m.readOnly {
		return "inconclusive"
	}
	attempts, seconds := m.c.Attempts, m.c.ValidationTimeout
	if fast {
		attempts = 1
		seconds = min(seconds, 3)
	}
	for _, ch := range m.c.Checks {
		for i := 0; i < attempts; i++ {
			if v := m.directCheck(ctx, ch, time.Duration(seconds)*time.Second); v != "success" {
				return v
			}
		}
	}
	if target != "" {
		return m.verifyRoute(ctx, target, reuse)
	}
	return "success"
}
func (m *Mihomo) verifyRoute(ctx context.Context, target string, reuse bool) string {
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	tr := m.proxy.Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = false
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: redir}
	var first string
	for i := 0; i < 2; i++ {
		if i == 1 {
			if !reuse {
				break
			}
			select {
			case <-ctx.Done():
				return "network"
			case <-time.After(time.Second):
			}
		}
		var port string
		var reused bool
		trace := &httptrace.ClientTrace{GotConn: func(x httptrace.GotConnInfo) {
			_, port, _ = net.SplitHostPort(x.Conn.LocalAddr().String())
			reused = x.Reused
		}}
		req, e := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "GET", "https://chatgpt.com/cdn-cgi/trace", nil)
		if e != nil {
			return "invalid"
		}
		r, e := client.Do(req)
		if e != nil {
			return "network"
		}
		if r.StatusCode != 200 {
			r.Body.Close()
			return classifyStatus(r.StatusCode)
		}
		if i == 0 {
			first = port
			cs, err := m.connections(ctx)
			matches := 0
			correct := false
			for _, v := range cs {
				if fmt.Sprint(v.Metadata.SourcePort) == port && strings.EqualFold(v.Metadata.Host, "chatgpt.com") {
					matches++
					group := m.routeGroup()
					correct = group != "" && slices.Contains(v.Chains, target) && slices.Contains(v.Chains, group)
				}
			}
			if err != nil || port == "" || !correct || matches != 1 {
				r.Body.Close()
				return "inconclusive"
			}
		} else if first != port || !reused {
			r.Body.Close()
			return "network"
		}
		length, e := io.Copy(io.Discard, io.LimitReader(r.Body, 4097))
		r.Body.Close()
		if e != nil || length > 4096 {
			return "network"
		}
	}
	return "success"
}

type Samples map[string]map[string][]int

func (s Samples) results() map[string]policy.Result {
	r := map[string]policy.Result{}
	for n, v := range s {
		r[n] = policy.Measure(v)
	}
	return r
}
func (a *Agent) probe(ctx context.Context, inv Inventory, names []string, repeat, timeout int, s Samples) error {
	if !a.online() {
		return offline
	}
	type job struct {
		node, url string
		index     int
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	for _, n := range names {
		if s[n] == nil {
			s[n] = map[string][]int{}
		}
		for _, u := range a.c.URLs {
			s[n][u] = append(s[n][u], make([]int, repeat)...)
		}
	}
	var auth, down bool
	var calls atomic.Int32
	var mu sync.Mutex
	for i := 0; i < min(a.c.Parallel, len(names)*len(a.c.URLs)*repeat); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				if ctx.Err() != nil {
					return
				}
				calls.Add(1)
				v, e := a.m.Delay(ctx, j.node, inv.Proxies[j.node].Only, j.url, timeout)
				if errors.Is(e, authFailed) || errors.Is(e, controllerDown) {
					mu.Lock()
					auth = auth || errors.Is(e, authFailed)
					down = true
					mu.Unlock()
				}
				s[j.node][j.url][j.index] = v
			}
		}()
	}
outer:
	for _, n := range names {
		for _, u := range a.c.URLs {
			for k := 0; k < repeat; k++ {
				select {
				case jobs <- job{n, u, len(s[n][u]) - repeat + k}:
				case <-ctx.Done():
					break outer
				}
			}
		}
	}
	close(jobs)
	wg.Wait()
	if inv.meter != nil {
		*inv.meter.active += int(calls.Load())
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if auth {
		return authFailed
	}
	if down {
		return controllerDown
	}
	if !a.online() {
		return offline
	}
	return nil
}
