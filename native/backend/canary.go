package backend

import (
	"bytes"
	"clash-node-autoselect/native/internal/localfile"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Slot struct {
	Group    string
	Listener string `json:"proxy_url"`
}
type Pinned struct {
	Key        string `json:"management_key_file"`
	Management string `json:"management_url"`
	Index      string `json:"auth_index"`
	Account    string `json:"account_id"`
	Model      string
	Proxy      string `json:"proxy_url"`
	Host       string `json:"proxy_host"`
	Baseline   string `json:"baseline_proxy_url"`
	Timeout    int    `json:"timeout_seconds"`
	Fallbacks  *int   `json:"max_baseline_fallbacks"`
}

// Permit a single explicitly configured bridge address in addition to loopback.
func (c Config) listener(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || raw != "http://"+u.Host || u.User != nil {
		return nil, false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.Is4() || (ip.String() != "127.0.0.1" && (!ip.IsPrivate() || ip.String() != c.ExitHost)) {
		return nil, false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return u, err == nil && port > 0 && len(u.Port()) >= 2 && len(u.Port()) <= 5 && u.Host == ip.String()+":"+u.Port()
}

func localService(address string) bool {
	u, e := url.Parse(address)
	if e != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	ip, e := netip.ParseAddr(u.Hostname())
	if e != nil || !ip.Is4() {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
}
func (c Config) management() string {
	if c.Canary != nil && c.Canary.Management != "" {
		return c.Canary.Management
	}
	return strings.TrimSuffix(strings.TrimRight(c.CPA, "/"), "/v1") + "/v0/management/api-call"
}
func (c Config) supported() bool {
	if c.Canary == nil && len(c.Exits) == 0 && c.Skip {
		return true
	}
	if !localService(c.CPA) || c.CanaryAttempts < 1 || c.CanaryAttempts > 5 || c.CanaryTimeout < 1 || c.CanaryTimeout > 90 || c.CanaryMax <= 0 {
		return false
	}
	groups, listeners := map[string]bool{}, map[string]bool{}
	for _, slot := range c.Exits {
		if slot.Group == "" || groups[slot.Group] || slices.Contains(c.Groups, slot.Group) || listeners[slot.Listener] || slot.Listener == c.Proxy {
			return false
		}
		if _, ok := c.listener(slot.Listener); !ok {
			return false
		}
		groups[slot.Group] = true
		listeners[slot.Listener] = true
	}
	if len(c.Exits) > 0 && (c.ExitLimit < 1 || c.ExitLimit > 64 || len(c.ExitURLs) == 0 || len(c.ExitChecks) == 0) {
		return false
	}
	p := c.Canary
	if p == nil {
		return len(c.Exits) == 0
	}
	host := p.Host
	if host == "" {
		base, _ := url.Parse(c.CPA)
		host = base.Hostname()
	}
	return localService(c.management()) && strings.HasSuffix(c.management(), "/api-call") && filepath.IsAbs(p.Key) && p.Index != "" && p.Model != "" && p.Account != "" && listeners[p.Baseline] && p.Proxy == "http://"+host+":7897" && localService(p.Proxy) && p.Timeout >= 0 && p.Timeout <= 90 && c.PrimaryTimeout > 0 && c.RecoveryTimeout > 0
}
func privateKey(path string) (string, error) {
	key, err := localfile.PrivateKey(path)
	if err != nil {
		return "", authFailed
	}
	return key, nil
}
func (m *Mihomo) cpaCall(ctx context.Context, addr, key string, payload any, timeout int) (int, []byte) {
	if m.readOnly || !localService(addr) || key == "" {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	method := "GET"
	var data []byte
	if payload != nil {
		method = "POST"
		data, _ = json.Marshal(payload)
	}
	req, e := http.NewRequestWithContext(ctx, method, addr, bytes.NewReader(data))
	if e != nil {
		return 0, nil
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	r, e := m.http.Do(req)
	if e != nil {
		return 0, nil
	}
	defer r.Body.Close()
	b, e := io.ReadAll(io.LimitReader(r.Body, 262145))
	if e != nil || len(b) > 262144 {
		return 0, nil
	}
	return r.StatusCode, b
}
func generated(body []byte) bool {
	var doc struct {
		Status string
		Output []struct{ Content []struct{ Type, Text string } }
	}
	if json.Unmarshal(body, &doc) != nil || doc.Status != "completed" {
		return false
	}
	for _, r := range doc.Output {
		for _, part := range r.Content {
			if part.Type == "output_text" && strings.TrimSpace(part.Text) != "" {
				return true
			}
		}
	}
	return false
}
func (m *Mihomo) generation(ctx context.Context, fast bool) string {
	c := m.c
	if !c.supported() || m.readOnly {
		return "inconclusive"
	}
	if c.Canary == nil {
		if c.Skip {
			return "success"
		}
		key, e := privateKey(c.CPAKey)
		if e != nil {
			return "auth"
		}
		result := "inconclusive"
		for range c.CanaryAttempts {
			start := time.Now()
			code, body := m.cpaCall(ctx, strings.TrimRight(c.CPA, "/")+"/responses", key, reply{"model": c.Model, "input": "Reply with exactly OK.", "max_output_tokens": 16, "stream": false}, c.CanaryTimeout)
			if code == 200 && generated(body) && time.Since(start) <= time.Duration(c.CanaryMax)*time.Second {
				return "success"
			}
			result = classifyStatus(code)
			if result != "network" && result != "upstream" {
				return result
			}
		}
		// The unpinned CPA route cannot establish a failure of the active LAN node.
		return "inconclusive"
	}
	p := c.Canary
	key, e := privateKey(p.Key)
	if e != nil {
		return "auth"
	}
	timeout := p.Timeout
	if timeout == 0 {
		timeout = c.PrimaryTimeout
	}
	if fast {
		timeout = min(timeout, c.RecoveryTimeout)
	}
	data, _ := json.Marshal(reply{"model": p.Model, "instructions": "Reply briefly.", "input": []reply{{"role": "user", "content": []reply{{"type": "input_text", "text": "Reply OK."}}}}, "stream": true, "store": false})
	probe := func(listener string) string {
		code, body := m.cpaCall(ctx, c.management(), key, reply{"auth_index": p.Index, "method": "POST", "url": "https://chatgpt.com/backend-api/codex/responses", "proxy_url": listener,
			"header": reply{"Authorization": "Bearer $TOKEN$", "Content-Type": "application/json", "Accept": "text/event-stream", "Originator": "codex_cli_rs", "Chatgpt-Account-Id": p.Account}, "data": string(data)}, timeout)
		var x struct {
			Status int `json:"status_code"`
			Body   string
		}
		if code != 200 || json.Unmarshal(body, &x) != nil {
			return "inconclusive"
		}
		if x.Status == 200 && strings.Contains(x.Body, "response.completed") && strings.Contains(x.Body, `"output_text"`) {
			return "success"
		}
		if x.Status == 0 || x.Status == 408 || x.Status == 504 {
			return "network"
		}
		return classifyStatus(x.Status)
	}
	result := probe(p.Proxy)
	if result != "network" {
		return result
	}
	maxOther := 1
	if p.Fallbacks != nil {
		maxOther = max(0, *p.Fallbacks)
	}
	baselines := []string{p.Baseline}
	for _, v := range c.Exits {
		if len(baselines) <= maxOther && v.Listener != p.Baseline {
			baselines = append(baselines, v.Listener)
		}
	}
	for _, base := range baselines {
		status := probe(base)
		if status == "success" {
			if fast {
				return "network"
			}
			return probe(p.Proxy)
		}
		if status != "network" && status != "upstream" {
			break
		}
	}
	return "inconclusive"
}

type credential struct{ Index, Project string }

func (m *Mihomo) credentials(ctx context.Context, key string) []credential {
	for attempt := 0; attempt < 2; attempt++ {
		if attempt != 0 && !wait(ctx, time.Second) {
			break
		}
		code, b := m.cpaCall(ctx, strings.TrimSuffix(m.c.management(), "/api-call")+"/auth-files", key, nil, 8)
		if code == 401 || code == 403 {
			break
		}
		var doc struct {
			Files []struct {
				Provider, Status, Account, Name string
				Disabled                        bool
				Index                           string `json:"auth_index"`
				Project                         string `json:"project_id"`
			}
		}
		if code != 200 || json.Unmarshal(b, &doc) != nil {
			continue
		}
		var active, other []credential
		for _, v := range doc.Files {
			if v.Provider != "antigravity" || v.Disabled || v.Index == "" || v.Status != "active" && v.Status != "error" {
				continue
			}
			project := strings.TrimSpace(v.Project)
			if project == "" {
				if _, suffix, ok := strings.Cut(v.Account, "("); ok && strings.HasSuffix(suffix, ")") {
					project = strings.TrimSuffix(suffix, ")")
				}
			}
			if project == "" && filepath.Base(v.Name) == v.Name && strings.HasSuffix(v.Name, ".json") {
				b, e := localfile.Read(filepath.Join(m.c.AuthDir, v.Name), 1<<20)
				var info struct {
					Project string `json:"project_id"`
				}
				if e == nil && json.Unmarshal(b, &info) == nil {
					project = info.Project
				}
			}
			if project != "" {
				entry := credential{v.Index, project}
				if v.Status == "active" {
					active = append(active, entry)
				} else {
					other = append(other, entry)
				}
			}
		}
		if len(active)+len(other) > 0 {
			all := append(active, other...)
			return all[:min(2, len(all))]
		}
	}
	return nil
}
func (m *Mihomo) gemini(ctx context.Context, listener string) (bool, error) {
	if m.c.Canary == nil {
		return false, inconclusive
	}
	key, e := privateKey(m.c.Canary.Key)
	if e != nil {
		return false, e
	}
	for _, v := range m.credentials(ctx, key) {
		data, _ := json.Marshal(reply{"project": v.Project, "model": "gemini-3-flash", "request": reply{"contents": []reply{{"role": "user", "parts": []reply{{"text": "Reply OK"}}}}, "generationConfig": reply{"maxOutputTokens": 4}}})
		code, b := m.cpaCall(ctx, m.c.management(), key, reply{"auth_index": v.Index, "method": "POST", "url": "https://daily-cloudcode-pa.googleapis.com/v1internal:generateContent", "proxy_url": listener,
			"header": reply{"Authorization": "Bearer $TOKEN$", "Content-Type": "application/json", "Connection": "close"}, "data": string(data)}, min(12, m.c.ValidationTimeout)+4)
		var response struct {
			Status      int `json:"status_code"`
			Body, Error string
		}
		if code != 200 || json.Unmarshal(b, &response) != nil {
			continue
		}
		if strings.Contains(strings.ToLower(response.Body+" "+response.Error), "user location is not supported") {
			return false, nil
		}
		switch response.Status {
		case 200, 429:
			return true, nil
		case 401, 403:
			continue
		case 0:
			return false, nil
		default:
			return false, inconclusive
		}
	}
	return false, inconclusive
}
