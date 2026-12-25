package backend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRouteViaLocalTLS(t *testing.T) {
	// Only the loopback tunnel endpoint is dialled. The CONNECT authority is never resolved.
	var code atomic.Int32
	code.Store(200)
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(code.Load()))
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()
	var mu sync.Mutex
	port := ""
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "chatgpt.com:443" {
			http.Error(w, "unexpected", 403)
			return
		}
		dst, e := net.DialTimeout("tcp", origin.Listener.Addr().String(), time.Second)
		if e != nil {
			http.Error(w, "", 502)
			return
		}
		defer dst.Close()
		src, buf, e := w.(http.Hijacker).Hijack()
		if e != nil {
			return
		}
		defer src.Close()
		mu.Lock()
		_, port, _ = net.SplitHostPort(src.RemoteAddr().String())
		mu.Unlock()
		_, _ = fmt.Fprint(buf, "HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = buf.Flush()
		both := make(chan struct{})
		go func() { _, _ = io.Copy(dst, src); dst.Close(); close(both) }()
		_, _ = io.Copy(src, dst)
		src.Close()
		<-both
	}))
	defer proxy.Close()
	var wrong, duplicate atomic.Bool
	ctl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/connections" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		v := port
		mu.Unlock()
		if wrong.Load() {
			v = "12"
		}
		connection := reply{"chains": []string{"B", "main", "AI"}, "metadata": reply{"sourcePort": v, "host": "chatgpt.com"}}
		list := []reply{connection}
		if duplicate.Load() {
			list = append(list, connection)
		}
		_ = json.NewEncoder(w).Encode(reply{"connections": list})
	}))
	defer ctl.Close()
	c := desktopDefaults(t.TempDir())
	c.Controller = ctl.URL
	c.Proxy = proxy.URL
	c.Groups = []string{"AI", "main"}
	m := newMihomo(c, false)
	m.credential = func() (string, error) { return "fixture", nil }
	defer m.close()
	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	tr := m.proxy.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}
	if !strings.HasPrefix(c.Proxy, "http://127.0.0.1:") {
		t.Fatal("non-local proxy")
	}
	if got := m.verifyRoute(t.Context(), "B", true); got != "success" {
		t.Fatal("same tunnel", got)
	}
	for _, kind := range []string{"other", "port", "duplicate"} {
		wrong.Store(kind == "port")
		duplicate.Store(kind == "duplicate")
		node := "B"
		if kind == "other" {
			node = "C"
		}
		if got := m.verifyRoute(t.Context(), node, false); got != "inconclusive" {
			t.Fatal(kind, got)
		}
	}
	for status, want := range map[int32]string{401: "auth", 403: "auth", 429: "rate_limit", 502: "upstream"} {
		code.Store(status)
		if got := m.verifyRoute(t.Context(), "B", false); got != want {
			t.Fatal(status, got)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := m.verifyRoute(ctx, "B", false); got == "success" {
		t.Fatal()
	}
}
