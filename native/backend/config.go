package backend

import (
	"bytes"
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/internal/localfile"
	"clash-node-autoselect/native/policy"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Version identifies the Linux release and corresponding desktop backend.
const Version = "2.4.0"

type Check struct {
	Name     string
	URL      string
	Statuses []int
}
type Config struct {
	Trigger         string   `json:"recovery_trigger_file"`
	ExitIP          string   `json:"exit_ip_url"`
	ExitRegex       string   `json:"exit_candidate_regex"`
	ExitURLs        []string `json:"exit_probe_urls"`
	ExitChecks      []Check  `json:"exit_validation_urls"`
	ExitLimit       int      `json:"exit_pool_candidate_limit"`
	ExitHost        string   `json:"exit_listener_host"`
	AuthDir         string   `json:"cpa_auth_dir"`
	CPALog          string   `json:"cpa_log_file"`
	CanaryTimeout   int      `json:"chatgpt_canary_timeout_seconds"`
	CanaryMax       int      `json:"chatgpt_canary_max_success_seconds"`
	CanaryAttempts  int      `json:"chatgpt_canary_attempts"`
	PrimaryTimeout  int      `json:"primary_canary_timeout_seconds"`
	RecoveryTimeout int      `json:"recovery_canary_timeout_seconds"`

	Controller                     string   `json:"controller_url"`
	Proxy                          string   `json:"mixed_proxy"`
	Clash                          string   `json:"clash_config"`
	State                          string   `json:"state_file"`
	Selections                     string   `json:"selections_file"`
	Lock                           string   `json:"lock_file"`
	Mode                           string   `json:"selection_mode"`
	Source                         string   `json:"manual_source_group"`
	Groups                         []string `json:"groups"`
	Pattern                        string   `json:"candidate_regex"`
	URLs                           []string `json:"probe_urls"`
	Checks                         []Check  `json:"validation_urls"`
	Attempts                       int      `json:"validation_attempts"`
	ValidationTimeout              int      `json:"validation_timeout_seconds"`
	ProbeTimeout                   int      `json:"probe_timeout_ms"`
	Fast                           int      `json:"fast_timeout_ms"`
	Parallel                       int      `json:"concurrency"`
	First                          int      `json:"stage1_repeats"`
	Second                         int      `json:"stage2_repeats"`
	Shortlist                      int      `json:"stage2_candidates"`
	Minimum                        float64  `json:"minimum_success_rate"`
	Gain                           float64  `json:"switch_improvement"`
	Confirm                        int      `json:"confirmations_required"`
	Cooldown                       float64  `json:"cooldown_minutes"`
	Protect                        float64  `json:"manual_override_minutes"`
	Standby                        int      `json:"standby_size"`
	TTL                            int      `json:"standby_ttl_seconds"`
	Recent                         int      `json:"recent_window_seconds"`
	History                        int      `json:"history_size"`
	Steps                          []int    `json:"isolation_minutes"`
	Wave                           int      `json:"recovery_candidate_limit"`
	FullCooldown                   int      `json:"recovery_full_scan_cooldown_minutes"`
	EnforceRule                    bool     `json:"enforce_rule_mode"`
	PreventDirect                  bool     `json:"prevent_global_direct"`
	Exits                          []Slot   `json:"exit_pool"`
	Canary                         *Pinned  `json:"primary_codex_canary"`
	Skip                           bool     `json:"skip_unpinned_codex_canary"`
	CPA                            string   `json:"cpa_base_url"`
	CPAKey                         string   `json:"cpa_api_key_file"`
	Model                          string   `json:"chatgpt_canary_model"`
	re, exclude                    *regexp.Regexp
	home, gate, marker, configPath string
}

func baseDefaults() Config {
	return Config{
		ExitIP: "https://www.cloudflare.com/cdn-cgi/trace", ExitRegex: `美国|\bUS\b|United States`, ExitURLs: []string{"https://www.google.com/generate_204", "https://www.gstatic.com/generate_204", "https://cp.cloudflare.com/generate_204"},
		ExitChecks: []Check{{"Google", "https://www.google.com/generate_204", []int{204}}, {"Gemini", "https://gemini.google.com/app", []int{200}}}, ExitLimit: 16,
		Model: "example-model", CanaryTimeout: 30, CanaryMax: 20, CanaryAttempts: 2, PrimaryTimeout: 20, RecoveryTimeout: 10,
		Controller:        "http://127.0.0.1:9097",
		Proxy:             "http://127.0.0.1:7897",
		Mode:              "linked",
		URLs:              []string{"https://api.openai.com/cdn-cgi/trace", "https://cp.cloudflare.com/generate_204"},
		Checks:            []Check{{"ChatGPT", "https://chatgpt.com/cdn-cgi/trace", []int{200}}, {"Codex", "https://chatgpt.com/backend-api/codex/responses", []int{405}}},
		Attempts:          2,
		ValidationTimeout: 10,
		ProbeTimeout:      5000,
		Fast:              2000,
		Parallel:          6,
		First:             1,
		Second:            3,
		Shortlist:         6,
		Minimum:           .9,
		Gain:              .2,
		Confirm:           2,
		Cooldown:          30,
		Protect:           30,
		Standby:           6,
		TTL:               240,
		Recent:            3600,
		History:           6,
		Steps:             []int{2, 5, 15, 30, 60},
		Wave:              3,
		FullCooldown:      30,
		EnforceRule:       true,
		PreventDirect:     true,
		CPA:               "http://127.0.0.1:8317/v1",
	}
}

func desktopDefaults(dir string) Config {
	c := baseDefaults()
	c.home = dir
	c.State = filepath.Join(dir, "state.json")
	c.Selections = filepath.Join(dir, "selections.json")
	c.Lock = filepath.Join(dir, "run.lock")
	c.Trigger = filepath.Join(dir, "trigger.json")
	c.Clash = filepath.Join(dir, "controller.key")
	c.CPAKey = filepath.Join(dir, "cpa-api-key")
	c.AuthDir = filepath.Join(dir, "auths")
	c.CPALog = filepath.Join(dir, "gateway.log")
	c.marker = filepath.Join(dir, "maintenance")
	c.gate = filepath.Join(dir, "lifecycle-pending")
	c.Skip = true
	return c
}

func readConfig(path string, c Config) (Config, error) {
	home := c.home
	c.configPath = path
	b, err := localfile.Read(path, 1<<20)
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(b, &c); err != nil || !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return c, errors.New("配置格式错误")
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(b, &fields)
	if string(fields["groups"]) == "null" {
		return c, errors.New("groups 应为策略组名称数组")
	}
	for _, k := range []string{"skip_unpinned_codex_canary", "enforce_rule_mode", "prevent_global_direct"} {
		if string(fields[k]) == "null" {
			return c, errors.New("配置布尔值无效")
		}
	}
	for _, p := range []*string{&c.Clash, &c.State, &c.Selections, &c.Lock, &c.CPAKey, &c.Trigger, &c.CPALog} {
		if strings.HasPrefix(*p, "~/") {
			*p = filepath.Join(home, (*p)[2:])
		}
		if !filepath.IsAbs(*p) {
			return c, errors.New("需要绝对路径")
		}
	}
	for _, base := range []string{c.Controller, c.Proxy} {
		u, e := url.Parse(base)
		if e != nil || u.Scheme != "http" || u.User != nil || !slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, u.Hostname()) {
			return c, errors.New("控制器和代理必须为本机地址")
		}
	}
	if len(c.Groups) == 0 && c.Source != "" {
		c.Groups = []string{c.Source}
	}
	for _, list := range [][]string{c.Groups, c.URLs} {
		seen := map[string]bool{}
		for _, v := range list {
			if v == "" || seen[v] || strings.ContainsAny(v, "\r\n\x00") {
				return c, errors.New("配置存在空项或重复项")
			}
			seen[v] = true
		}
	}
	for _, x := range c.Checks {
		u, e := url.Parse(x.URL)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(x.Statuses) == 0 {
			return c, errors.New("无效的核验目标")
		}
	}
	if len(c.URLs) < 2 ||
		len(c.Checks) < 1 ||
		!slices.Contains([]string{"linked", "independent", "automatic"}, c.Mode) ||
		c.ProbeTimeout < 100 ||
		c.ProbeTimeout > 20000 ||
		c.Fast < 500 ||
		c.Fast > 5000 ||
		c.Parallel < 1 ||
		c.Parallel > 32 ||
		c.Minimum <= 0 ||
		c.Minimum > 1 ||
		c.Gain <= 0 ||
		c.Gain >= 1 ||
		c.Standby < 2 ||
		c.Standby > 12 ||
		c.TTL < 30 ||
		c.TTL > 900 ||
		c.Recent < 300 ||
		c.Recent > 21600 ||
		c.Wave < 1 ||
		c.Wave > 12 ||
		len(c.Steps) == 0 ||
		len(c.Steps) > 10 ||
		c.Steps[0] < 1 ||
		!slices.IsSorted(c.Steps) ||
		c.Steps[len(c.Steps)-1] > 1440 ||
		c.Attempts < 1 ||
		c.Attempts > 5 ||
		c.ValidationTimeout < 1 ||
		c.ValidationTimeout > 30 ||
		c.First < 1 ||
		c.Second < 1 ||
		c.First+c.Second > 20 ||
		c.Shortlist < 1 ||
		c.Confirm < 1 ||
		c.History < 1 ||
		c.Cooldown < 0 ||
		c.Protect < 0 {
		return c, errors.New("配置超出安全范围")
	}
	if len(c.Groups) > 0 {
		if c.Mode == "independent" {
			c.Groups = c.Groups[:1]
			c.Source = c.Groups[0]
		} else if c.Source == "" {
			c.Source = c.Groups[0]
		} else if !slices.Contains(c.Groups, c.Source) {
			return c, errors.New("手选来源必须属于受管组")
		}
	}
	// Translate a leading negative lookahead into two linear RE2 passes.
	pat := c.Pattern
	if strings.HasPrefix(pat, "^(?!.*") {
		prefix, rest, ok := strings.Cut(pat[6:], ")")
		if !ok || len(prefix) == 0 || strings.ContainsAny(prefix, "()|") {
			return c, errors.New("不支持此排除表达式")
		}
		c.exclude, err = regexp.Compile("(?i)^.*" + prefix)
		if err != nil {
			return c, err
		}
		pat = "^" + rest
	}
	if c.Canary != nil && strings.HasPrefix(c.Canary.Key, "~/") {
		c.Canary.Key = filepath.Join(home, c.Canary.Key[2:])
	}
	if strings.HasPrefix(c.AuthDir, "~/") {
		c.AuthDir = filepath.Join(home, c.AuthDir[2:])
	}
	c.re, err = regexp.Compile("(?i)" + pat)
	return c, err
}
func (c Config) policy() policy.Config {
	return policy.Config{MinSuccess: c.Minimum, Improvement: c.Gain, Cooldown: c.Cooldown * 60, FreshFor: float64(c.TTL), RecentFor: float64(c.Recent), Confirmations: c.Confirm, StandbyCount: c.Standby, HistoryLimit: c.History, StepMinutes: c.Steps}
}
func now() float64 { return float64(time.Now().UnixMilli()) / 1000 }

type manualEvent struct {
	At  float64 `json:"at"`
	Old string  `json:"old"`
	New string  `json:"new"`
}
type State struct {
	Commit string `json:"native_commit,omitempty"`
	policy.State
	Current       string                 `json:"current"`
	Selected      string                 `json:"selected"`
	Observed      map[string]string      `json:"observed_selections"`
	Hold          float64                `json:"manual_override_until"`
	PendingAt     float64                `json:"pending_at"`
	Pool          []string               `json:"standby"`
	Candidates    *control.Pool          `json:"candidate_pool,omitempty"`
	ProbeSettings *control.ProbeSettings `json:"probe_settings,omitempty"`
	Sampling      policy.Sampling        `json:"sampling"`
	PoolAt        float64                `json:"standby_at"`
	LastRun       float64                `json:"last_run"`
	LastFull      float64                `json:"last_recovery_full_scan"`
	LastSoft      float64                `json:"last_soft_attempt"`
	Decision      map[string]any         `json:"last_decision"`
	Linked        bool                   `json:"link_initialized"`
	Link          map[string]string      `json:"pending_link"`
	Manual        []manualEvent          `json:"desktop_switches,omitempty"`
	raw           map[string]json.RawMessage
}

func loadState(path string) (*State, error) {
	b, e := localfile.Read(path, 16<<20)
	if e != nil {
		return nil, e
	}
	var s State
	if json.Unmarshal(b, &s) != nil || json.Unmarshal(b, &s.raw) != nil || s.raw == nil {
		return nil, errors.New("状态文件损坏，拒绝写入")
	}

	var caps map[string]struct {
		Supported bool
		Tested    float64 `json:"tested_at"`
	}
	if json.Unmarshal(s.raw["codex_capabilities"], &caps) == nil {
		s.VerifiedUntil = map[string]float64{}
		for n, v := range caps {
			if v.Supported && v.Tested <= now() {
				s.VerifiedUntil[n] = v.Tested + 72*3600
			}
		}
	}
	if s.Hold < 0 || s.LastSwitch < 0 || s.PendingAt < 0 || s.Confirmations < 0 || s.Rotation < 0 || s.Sampling.LastFull < 0 {
		return nil, errors.New("状态值无效")
	}
	if _, present := s.raw["candidate_pool"]; present && (s.Candidates == nil || !s.Candidates.Valid()) {
		return nil, errors.New("候选范围无效，暂停选点")
	}
	if _, present := s.raw["probe_settings"]; present && (s.ProbeSettings == nil || !s.ProbeSettings.Valid()) {
		return nil, errors.New("探测设置无效，暂停选点")
	}
	// Before sampling was introduced, every completed scheduled run was a sweep.
	if _, present := s.raw["sampling"]; !present && s.LastRun > 0 && len(s.Quality) > 0 {
		s.Sampling.LastFull = int64(s.LastRun)
		s.Sampling.Nodes = make(map[string]policy.Trial, len(s.Quality))
		for name, q := range s.Quality {
			s.Sampling.Nodes[name] = policy.Trial{At: int64(q.At)}
		}
	}
	if s.History == nil {
		s.History = map[string][]policy.History{}
	}
	if s.Quality == nil {
		s.Quality = map[string]policy.Quality{}
	}
	if s.Isolation == nil {
		s.Isolation = map[string]policy.Isolation{}
	}
	if s.Pool == nil {
		s.Pool = []string{}
	}
	if s.Blacklist == nil {
		s.Blacklist = map[string]float64{}
	}
	return &s, nil
}
func (s *State) save(path string) error {
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	m := maps.Clone(s.raw)
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	if e = json.Unmarshal(b, &m); e != nil {
		return e
	}
	if s.Link == nil {
		delete(m, "pending_link")
	}
	return localfile.Persist(path, m, true)
}
func hash(v any) string        { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func exists(p string) bool     { _, e := os.Lstat(p); return !os.IsNotExist(e) }
func (c Config) blocked() bool { return exists(c.gate) || exists(c.marker) }

var lockBusy = localfile.ErrBusy

func (c Config) withLock(fn func() error) error {
	return localfile.WithLock(c.Lock, func() error {
		if c.blocked() {
			return errors.New("维护或生命周期操作中")
		}
		return fn()
	})
}
