//go:build !windows

package backend

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestPrivateExitListener(t *testing.T) {
	host := net.IPv4(10, 0, 0, 5).String()
	bridge := "http://" + host + ":8080"
	var c Config
	if _, ok := c.listener(bridge); ok {
		t.Fatal("bridge accepted by default")
	}
	c.ExitHost = host
	for _, raw := range []string{bridge, "http://127.0.0.1:8080"} {
		if _, ok := c.listener(raw); !ok {
			t.Error("valid listener rejected")
		}
	}
	for _, raw := range []string{bridge + "/", bridge + "?", bridge + "#", bridge + "0", "http://user@" + host + ":80", "http://" + net.IPv4(10, 0, 0, 6).String() + ":80", "http://127.0.0.2:80", "http://localhost:80"} {
		if _, ok := c.listener(raw); ok {
			t.Error("invalid listener accepted")
		}
	}
	c.ExitHost = "192.0.2.1"
	if _, ok := c.listener("http://192.0.2.1:80"); ok {
		t.Error("external host accepted")
	}
}

func TestControlCanaries(t *testing.T) {
	for _, test := range []struct {
		scenario, expected string
		count              int
	}{{"healthy", "success", 1}, {"common", "inconclusive", 2}, {"network", "network", 2}, {"quota", "rate_limit", 1}, {"auth", "auth", 1}, {"upstream", "upstream", 1}, {"retry", "success", 3}} {
		t.Run(test.scenario, func(t *testing.T) {
			c := desktopDefaults(t.TempDir())
			key := c.home + "/test"
			_ = os.WriteFile(key, []byte("synthetic"), 0600)
			c.Exits = []Slot{{"separate", "http://127.0.0.1:17888"}}
			p := &Pinned{Proxy: c.Proxy, Key: key, Baseline: c.Exits[0].Listener, Account: "fixture", Model: "test", Index: "0"}
			c.Canary = p
			count := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count++
				var req map[string]any
				_ = json.NewDecoder(r.Body).Decode(&req)
				if r.URL.Path != "/api-call" || r.Header.Get("Authorization") != "Bearer synthetic" {
					http.Error(w, "", 401)
					return
				}
				status := 200
				switch test.scenario {
				case "common":
					status = 0
				case "network", "retry":
					if count == 1 {
						status = 0
					}
				case "auth":
					status = 401
				case "upstream":
					status = 503
				case "quota":
					status = 429
				}
				if count == 2 && req["proxy_url"] != p.Baseline {
					t.Error("wrong baseline")
				}
				_ = json.NewEncoder(w).Encode(reply{"status_code": status, "body": `response.completed "output_text"`})
			}))
			defer server.Close()
			p.Management = server.URL + "/api-call"
			m := newMihomo(c, false)
			defer m.close()
			if got := m.generation(t.Context(), test.scenario != "retry"); got != test.expected || count != test.count {
				t.Fatal(got, count)
			}
			_ = os.Chmod(key, 0644)
			if m.generation(t.Context(), false) != "auth" {
				t.Fatal("unsafe token permissions")
			}
		})
	}
}
func TestCredentialDiscoveryAndGeo(t *testing.T) {
	for _, test := range []struct {
		code          int
		body          string
		want, unknown bool
	}{{401, "", false, true}, {429, "", true, false}, {200, "", true, false}, {400, "User location is not supported", false, false}, {503, "", false, true}} {
		c := desktopDefaults(t.TempDir())
		key := c.home + "/fixture"
		_ = os.WriteFile(key, []byte("synthetic"), 0600)
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/auth-files" {
				const active, inactive, project, account = "ok", "other", "fixture", "test (demo)"
				_ = json.NewEncoder(w).Encode(reply{"files": []reply{
					{"provider": "antigravity", "status": "error", "auth_index": inactive, "project_id": project},
					{"provider": "antigravity", "status": "active", "auth_index": active, "account": account}}})
				return
			}
			_ = json.NewEncoder(w).Encode(reply{"status_code": test.code, "body": test.body})
		}))
		c.Canary = &Pinned{Key: key, Management: s.URL + "/api-call"}
		m := newMihomo(c, false)
		creds := m.credentials(t.Context(), "synthetic")
		if !slices.Equal(creds, []credential{{"ok", "demo"}, {"other", "fixture"}}) {
			t.Fatal("wrong priority")
		}
		yes, e := m.gemini(t.Context(), "http://127.0.0.1:18999")
		if yes != test.want || (e != nil) != test.unknown {
			t.Fatal(test.code)
		}
		s.Close()
		m.close()
	}
}
func TestTrace(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", net.IPv4(10, 0, 1, 2).String(), "192.0.2.1", "::1", "100.64.1.2", "invalid"} {
		if traceIP("ip="+addr) != "" {
			t.Fatal(addr)
		}
	}
	if traceIP("ip=1.1.1.1\nloc=JP") != "1.1.1.1" || traceIP("ip=1.1.1.1\nloc=ZZ") != "" {
		t.Fatal("unexpected region")
	}
	if !generated([]byte(`{"status":"completed","output":[{"content":[{"type":"output_text","text":"ok"}]}]}`)) || generated([]byte("{}")) {
		t.Fatal()
	}
	c := desktopDefaults(t.TempDir())
	m := newMihomo(c, true)
	defer m.close()
	if code, _ := m.cpaCall(context.Background(), "http://127.0.0.1:8317", "test", nil, 1); code != 0 {
		t.Fatal("shadow wrote data")
	}
	if localService("https://outside.invalid/") || localService("http://"+strings.Repeat("x", 50)) {
		t.Fatal()
	}
}
