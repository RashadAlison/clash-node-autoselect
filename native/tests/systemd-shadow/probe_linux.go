package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type controller struct{ inventory, providers, unexpected atomic.Bool }

func (c *controller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.RequestURI {
	case "GET /proxies":
		c.inventory.Store(true)
		io.WriteString(w, `{"proxies":{"demo":{"type":"Selector","now":"A","all":["A","B"]},"A":{"type":"Vless"},"B":{"type":"Trojan"}}}`)
	case "GET /providers/proxies":
		c.providers.Store(true)
		io.WriteString(w, `{"providers":{}}`)
	default:
		c.unexpected.Store(true)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (c *controller) readOnly() bool {
	return c.inventory.Load() && c.providers.Load() && !c.unexpected.Load()
}

func configure(root, url string) {
	settings, err := json.Marshal(map[string]any{
		"controller_url": url, "mixed_proxy": url, "cpa_base_url": url,
		"groups": []string{"demo"}, "manual_source_group": "demo", "candidate_regex": "^[AB]$",
		"skip_unpinned_codex_canary": true, "clash_config": root + "/secret.yaml",
		"state_file": root + "/state", "lock_file": root + "/lock", "selections_file": root + "/selection",
		"recovery_trigger_file": root + "/trigger",
	})
	require(err == nil && os.WriteFile(root+"/secret.yaml", []byte("secret: synthetic\n"), 0600) == nil &&
		os.WriteFile(root+"/state", []byte("{}"), 0600) == nil && os.WriteFile(root+"/settings", settings, 0600) == nil, "cannot create synthetic configuration")
}

type response struct {
	V                 int
	OK                *bool
	Revision, Current string
	Nodes             []json.RawMessage
}

func (f *fixture) checkAgent(ctx context.Context, pid int) bool {
	path := f.root + "/test.sock"
	request := func(data map[string]any) *response {
		conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil
		}
		require(err == nil, "cannot connect to shadow")
		defer conn.Close()
		require(conn.SetDeadline(time.Now().Add(3*time.Second)) == nil, "cannot limit socket timeout")
		raw, err := conn.(*net.UnixConn).SyscallConn()
		var peer *syscall.Ucred
		require(err == nil && raw.Control(func(fd uintptr) {
			peer, _ = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		}) == nil && peer != nil && int(peer.Pid) == pid && int(peer.Uid) == os.Getuid(), "unexpected socket peer")
		require(json.NewEncoder(conn).Encode(data) == nil, "cannot send shadow request")
		line, err := bufio.NewReaderSize(conn, 65536).ReadSlice('\n')
		var reply response
		require(err == nil && json.Unmarshal(line, &reply) == nil && reply.V == 1 && reply.OK != nil, "invalid shadow response")
		return &reply
	}
	s := request(map[string]any{"v": 1, "op": "status"})
	if s == nil {
		return false
	}
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	require(err == nil && exe == f.binary, "wrong shadow executable")
	info, err := os.Lstat(path)
	require(err == nil && info.Mode() == os.ModeSocket|0600, "wrong socket permissions")
	_, err = hex.DecodeString(s.Revision)
	require(*s.OK && len(s.Nodes) == 2 && s.Current == "A" && len(s.Revision) == 64 && err == nil, "unexpected shadow inventory")
	for _, data := range []map[string]any{
		{"v": 1, "op": "switch", "target": "B", "revision": s.Revision},
		{"v": 1, "op": "resume", "revision": s.Revision},
		{"v": 1, "op": "speed"},
	} {
		reply := request(data)
		require(reply != nil && !*reply.OK, "cannot verify shadow rejected mutation")
	}
	return true
}

func markerExists(runtime string) bool {
	info, err := os.Lstat(runtime + "/marker")
	return err == nil && info.Mode().IsRegular()
}

// The guard substitute records starts outside RuntimeDirectory. Only the
// first start may create a marker, so a lost marker cannot be hidden.
func stub(ctx context.Context, runtime, name string) int {
	root, err := os.Getwd()
	parent, role := filepath.Dir(root), filepath.Base(root)
	dir := runtime + "/" + name
	require(err == nil && (role == "guard" || role == "errors") && fixtureName.MatchString(name) &&
		filepath.Dir(parent) == runtime && strings.HasPrefix(filepath.Base(parent), "node-shadow-") &&
		privateDir(parent) && privateDir(root) && privateDir(dir), "invalid guard fixture")
	b, err := os.ReadFile("starts")
	require(err == nil, "missing start log")
	count := strings.Count(string(b), "\n")
	if count == 0 {
		file, err := os.OpenFile(dir+"/marker", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		require(err == nil && file.Close() == nil, "cannot create marker")
	}
	require(markerExists(dir), "guard marker lost")
	code, label := -1, "None"
	if role == "errors" && count < 3 {
		code = []int{0, 23, 23}[count]
		label = strconv.Itoa(code)
	}
	log, err := os.OpenFile("starts", os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	require(err == nil, "cannot open start log")
	_, err = fmt.Fprintf(log, "%d %s\n", os.Getpid(), label)
	require(log.Close() == nil && err == nil, "cannot record guard start")
	if code >= 0 {
		return code
	}
	<-ctx.Done()
	return 0
}
