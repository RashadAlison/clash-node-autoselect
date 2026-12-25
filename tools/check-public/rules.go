package main

import (
	"bufio"
	"bytes"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

func privatePath(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.Contains(name, `\`) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return true
	}
	parts := strings.Split(strings.ToLower(name), "/")
	for _, dir := range parts[:len(parts)-1] {
		if strings.HasPrefix(dir, "backup-") {
			return true
		}
		switch dir {
		case "auths", "secrets", "backups", "profiles", "providers", ".ssh", "logs", "state", "native-releases", "releases", "build", "dist":
			return true
		}
	}
	base := parts[len(parts)-1]
	switch base {
	case "desktop.json", "cpa-watchdog-restarts.json", "manifest.json", "trigger.json", "owner.lock", "run.lock",
		"config.json", "config.local.json", "config.yaml", "config.yml", "clash-verge.yaml",
		"cpa-api-key", "state.json", "selections.json", "id_rsa", "id_ed25519", ".env":
		return true
	}
	if strings.HasPrefix(base, "config.") && strings.HasSuffix(base, ".local.json") ||
		strings.HasPrefix(base, "clash-native") && strings.HasSuffix(base, ".service") || strings.Contains(base, ".sqlite") {
		return true
	}
	if strings.HasPrefix(base, ".env.") && base != ".env.example" {
		return true
	}
	for _, suffix := range []string{".key", ".pem", ".pfx", ".p12", ".log", ".db", ".db-wal", ".db-shm", ".probes", ".transition", ".desktop", ".bundle", ".bak"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return finding([]byte("/"+name)) != ""
}

var (
	home  = regexp.MustCompile(`(?:^|[^\w.])[/\\](?:home|Users)[/\\]([\pL\pN_.-]+)`)
	rules = []struct {
		label string
		match *regexp.Regexp
	}{
		{"邮箱地址", regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}\b`)},
		{"私网地址", regexp.MustCompile(`\b(?:10\.\d{1,3}|172\.(?:1[6-9]|2[0-9]|3[01])|192\.168)\.\d{1,3}\.\d{1,3}\b`)},
		{"认证头", regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[a-z0-9._~+/=-]{10,}`)},
		{"带认证信息的网址", regexp.MustCompile(`(?i)https?://[^/\s"'@]+:[^/\s"'@]+@`)},
		{"带认证参数的网址", regexp.MustCompile(`(?i)https?://[^\s"']*[?&](?:token|api_key|access_token|secret)=[\w%.-]{8,}`)},
		{"身份字段", regexp.MustCompile(`(?i)["'](?:username|email|account)["']\s*:\s*["'][^"'\s+][^"']*["']`)},
		{"账号或认证信息", regexp.MustCompile(`(?i)\b(?:account_id|auth_index|project_id|(?:baseline_)?proxy_url|proxy_host|management_url|exit_listener_host|api[_-]?key|password|(?:access_|refresh_)?token|secret)\b["']?\s*[:=]\s*(?:["'][^"'\s+][^"']*["']|[a-z0-9_-]{10,})`)},
		{"候选规模或探测次数", regexp.MustCompile(`\d[\d,]*\s*个(?:候选|节点)|\d[\d,]*\s*次(?:延迟)?探测`)},
		{"本机内存实测", regexp.MustCompile(`\d+\.\d+\s*MiB\b`)},
		{"探测用量或状态摘要", regexp.MustCompile(`"(?:scheduled|last_full)"\s*:\s*\d+|今日常规探测\s*\d+|当前节点 .+，候选 \d+，策略组 \d+`)},
		{"私钥", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)},
		{"访问令牌", regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|sk-)[A-Za-z0-9_-]{20,}`)},
		{"代理链接", regexp.MustCompile(`(?i)(?:vmess|vless|ssr?|trojan|hysteria2?)://[^\s"']+`)},
	}
)

func finding(line []byte) string {
	if bytes.Contains(line, []byte(`\"`)) {
		line = bytes.ReplaceAll(line, []byte(`\"`), []byte(`"`))
	}
	if bytes.Contains(line, []byte(`\.`)) {
		line = bytes.ReplaceAll(line, []byte(`\.`), []byte("."))
	}
	for rest := line; ; {
		m := home.FindSubmatchIndex(rest)
		if m == nil {
			break
		}
		switch string(rest[m[2]:m[3]]) {
		case "demo", "-demo", "other", "root":
			rest = rest[m[1]:]
		default:
			return "个人主目录"
		}
	}
	for _, rule := range rules {
		if rule.match.Match(line) {
			return rule.label
		}
	}
	return ""
}

func (a *audit) scan(number int, data io.Reader) error {
	sc := bufio.NewScanner(data)
	// Bound memory per line. Scanner errors, including overlong input, fail the check.
	sc.Buffer(nil, 4<<20)
	for line := 1; sc.Scan(); line++ {
		text := sc.Bytes()
		if bytes.IndexByte(text, 0) >= 0 || !utf8.Valid(text) {
			a.report(number, 0, "二进制文件需要单独审核")
			_, err := io.Copy(io.Discard, data)
			return err
		}
		if label := finding(text); label != "" {
			a.report(number, line, "疑似含有"+label)
		}
	}
	return sc.Err()
}
