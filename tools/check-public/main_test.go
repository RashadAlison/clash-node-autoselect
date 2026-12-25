package main

import (
	"bufio"
	"bytes"
	"clash-node-autoselect/native/backend"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestPrivatePaths(t *testing.T) {
	bad := []string{
		"desktop.json", "state.json.transition", "owner.lock", "run.lock", "config.json",
		"config.local.json", "config.yaml", "config.yml", "clash-verge.yaml", "cpa-api-key",
		"state.json", "selections.json", "id_rsa", "id_ed25519", ".env", ".env.local",
		".ssh/config", "Auths/foo", "profiles/foo", "providers/foo", "backups/foo", "SECRETS/foo",
		"file.KEY", "file.pem", "file.pfx", "file.p12", "file.log", "file.db", "file.db-wal",
		"file.sqlite", "file.sqlite3", "file.bundle", "file.bak", "../escape", "bad\nline",
		"state.json.probes", "custom.probes", "cpa-watchdog-restarts.json", "native-releases/info",
		"backup-native-test/data", "backup-ui-test/file", "manifest.json", "trigger.json", "state/meta",
		"config.demo.local.json", "history.db-shm", "cache.sqlite3-wal", "clash-native-guard.service",
		"clash-native.service", "ui.desktop", "releases/v/data", "dist/artifact", "logs/out", "build/output",
		"bad\xff", `windows\path`, "ghp_" + strings.Repeat("x", 20),
	}
	for i, name := range bad {
		if !privatePath("example/" + name) {
			t.Errorf("missed private path %d", i)
		}
	}
	for _, name := range []string{"config.example.json", "docs/.env.example", "native/release/clash-native.service.in", "tray.desktop.in", "notes/示例 文件.md", "testdata/decisions.jsonl"} {
		if privatePath(name) {
			t.Errorf("rejected public fixture %q", name)
		}
	}
}

func TestSensitiveLiterals(t *testing.T) {
	token := strings.Repeat("x", 20)
	for i, sample := range []string{
		"person" + "@example.invalid", "192.168." + "1.1", "172." + "18.0.1", "10." + "0.0.1",
		`"proxy_url":` + `"http://example.invalid/"`, `"account":` + `"fixture"`,
		"Authorization: Bearer " + token, "Basic " + token, "https://user:" + token + "@example.invalid/",
		"\"account_id\":\"" + token + "\"", "api_key: " + token, "\"scheduled\":" + "7", "今日常规探测 " + "1/2 次",
		"以 " + "100" + " 个候选为例", "100" + " 个节点", "100" + " 次延迟探测", "1.25" + " MiB",
		`{\"scheduled\":` + "7}",
		"/home/" + "测试用户", "当前节点 demo，候选 " + "1，策略组 1",
	} {
		if finding([]byte(sample)) == "" {
			t.Errorf("missed sensitive sample %d", i)
		}
	}
	for _, prefix := range []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "sk-"} {
		if finding([]byte(prefix+token)) != "访问令牌" {
			t.Error("missed access token")
		}
	}
	for _, scheme := range []string{"vmess", "VLESS", "ss", "ssr", "trojan", "hysteria", "hysteria2"} {
		if finding([]byte(scheme+"://"+token)) != "代理链接" {
			t.Error("missed proxy link")
		}
	}
	for _, param := range []string{"token", "api_key", "ACCESS_TOKEN", "secret"} {
		if finding([]byte("https://example.invalid/?a=1&"+param+"="+token)) != "带认证参数的网址" {
			t.Error("missed URL credential")
		}
	}
	for _, kind := range []string{"", "RSA ", "OPENSSH ", "ENCRYPTED "} {
		if finding([]byte("-----BEGIN "+kind+"PRIVATE KEY-----")) != "私钥" {
			t.Error("missed private key")
		}
	}
	for _, prefix := range []string{"/home/", "/Users/", `C:\Users\`, "/home/demo /home/"} {
		if finding([]byte(prefix+"fictional-user/file")) != "个人主目录" {
			t.Error("missed home path")
		}
	}
	for _, text := range []string{"/home/demo/example", "/home/other", "/home/root/.cache", "https://example.invalid/home/" + "demo-user", "普通文本"} {
		if finding([]byte(text)) != "" {
			t.Error("rejected public sample")
		}
	}
}

func TestHistoryRedaction(t *testing.T) {
	mail := "fixture" + "@users.noreply.github.com"
	identity := "fixture <" + mail + "> 1 +0000"
	private := "private" + "@example.invalid"
	for _, tc := range []struct {
		author, committer, message string
		blocked                    bool
	}{
		{identity, identity, "public", false},
		{strings.Replace(identity, mail, private, 1), identity, "public", true},
		{identity, "private <" + mail + "> 1 +0000", "public", true},
		{identity, identity, "message\n" + private, true},
	} {
		var out bytes.Buffer
		a := audit{out: &out, commit: 1}
		raw := "author " + tc.author + "\ncommitter " + tc.committer + "\n\n" + tc.message
		if err := a.metadata([]byte(raw)); err != nil || a.found != tc.blocked || strings.ContainsAny(out.String(), "@<") || strings.Contains(out.String(), "private") {
			t.Error("incorrect commit metadata check or disclosure")
		}
	}
}

func TestIndexValidation(t *testing.T) {
	oid := strings.Repeat("a", 40)
	for _, raw := range []string{"", "bad\x00", "100644 " + oid + " 0\tfile", "100644 wrong 0\tf\x00", "100644 " + oid + " 0\t\x00"} {
		if _, err := (&audit{}).entries([]byte(raw)); err == nil {
			t.Error("malformed index accepted")
		}
	}
	for _, header := range []string{"100644 " + oid + " 2", "120000 " + oid + " 0", "160000 " + oid + " 0"} {
		a := audit{out: io.Discard}
		rows, err := a.entries([]byte(header + "\tfile\x00"))
		if err != nil || !a.found || len(rows) != 0 {
			t.Error("unmerged entry, link or submodule accepted")
		}
	}
	a := audit{out: io.Discard}
	rows, err := a.entries([]byte("100755 " + strings.Repeat("b", 64) + " 0\tfile with spaces\x00"))
	if err != nil || a.found || len(rows) != 1 {
		t.Error("executable or SHA-256 object rejected")
	}
}

func TestBatchFraming(t *testing.T) {
	oid := strings.Repeat("a", 40)
	batch := func(data string, rows ...blob) (string, error) {
		var out bytes.Buffer
		a := audit{out: &out}
		err := a.readBatch(bufio.NewReader(strings.NewReader(data)), rows)
		return out.String(), err
	}
	for _, raw := range []string{
		"", "other blob 1\nx\n", oid + " missing\n", oid + " tree 1\nx\n",
		oid + " blob -1\n", oid + " blob abc\n", oid + " blob 50\nx\n",
		oid + " blob 1\nx", oid + " blob 1\nx\nextra",
	} {
		if _, err := batch(raw, blob{1, oid}); err == nil {
			t.Error("truncated, mismatched or extra response accepted")
		}
	}
	frame := func(body string) string { return fmt.Sprintf("%s blob %d\n%s\n", oid, len(body), body) }
	data := frame("binary\x00\n"+strings.Repeat("x", 8192)) + frame("invalid\xff") + frame("ok\n"+"ghp_"+strings.Repeat("z", 20))
	log, err := batch(data, blob{1, oid}, blob{2, oid}, blob{3, oid})
	if err != nil || strings.Count(log, "二进制") != 2 || !strings.Contains(log, "条目 3 第 2 行疑似含有访问令牌") || strings.Contains(log, "ghp_") {
		t.Fatal("binary handling, alignment or redaction failed")
	}
}

func TestConfigurationExamples(t *testing.T) {
	for _, name := range []string{"config.example.json", "native/desktop.example.json"} {
		b, err := os.ReadFile("../../" + name)
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err != nil || dec.Decode(&backend.Config{}) != nil || !publicExample(name, b) {
			t.Errorf("invalid configuration example %s", name)
		}
		for _, mutation := range []string{strings.Replace(string(b), "127.0.0.1", "example.invalid", 1), strings.Replace(string(b), "[]", `["fake"]`, 1), strings.Replace(string(b), "{", `{"extra":true,`, 1), strings.Replace(string(b), "{", `{"groups":[],`, 1), string(b) + "{}"} {
			if publicExample(name, []byte(mutation)) {
				t.Error("non-public template accepted")
			}
		}
	}
}
