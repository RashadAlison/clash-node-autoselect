// Command systemd-shadow checks packaged restart policies in disposable user
// units. Run explicitly from native/ with an absolute node-agent path.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A failed assertion unwinds all registered stops before reporting a safe
// message. Never print command output, controller replies or private paths.
type failure string

func require(ok bool, message string) {
	if !ok {
		panic(failure(message))
	}
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			message, ok := r.(failure)
			if !ok {
				message = "unexpected fixture failure"
			}
			fmt.Fprintln(os.Stderr, message)
			os.Exit(1)
		}
	}()
	require(os.Getuid() != 0 && os.Getuid() == os.Geteuid(), "requires an unprivileged user")
	syscall.Umask(0077)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	runtime := "/run/user/" + strconv.Itoa(os.Getuid())
	if len(os.Args) == 3 && os.Args[1] == "--stub" {
		os.Exit(stub(ctx, runtime, os.Args[2]))
	}
	run(ctx, runtime, os.Args[1:])
}

func privateDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode().Perm() == 0700 && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid())
}

func run(ctx context.Context, runtime string, args []string) {
	templates := slices.Index(args, "--templates")
	if templates >= 0 {
		args = slices.Delete(args, templates, templates+1)
	}
	require(len(args) == 1 && filepath.IsAbs(args[0]), "usage: systemd-shadow [--templates] /absolute/path/to/node-agent")
	binary, err := filepath.EvalSymlinks(args[0])
	require(err == nil && filepath.Base(binary) == "node-agent" && !strings.ContainsAny(binary, "%$\r\n"), "unsafe candidate path")
	info, err := os.Stat(binary)
	require(err == nil && info.Mode().IsRegular() && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()) &&
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|0022) == 0 && syscall.Access(binary, 1) == nil, "supply a private executable owned by the current user")
	dir, suffix := filepath.Dir(binary), ".service"
	if templates >= 0 {
		dir, suffix = "release", ".service.in"
	}
	checkPolicy(filepath.Join(dir, "clash-native"+suffix), false)
	checkPolicy(filepath.Join(dir, "clash-native-guard"+suffix), true)

	bus, err := os.Lstat(runtime + "/bus")
	require(err == nil && privateDir(runtime) && bus.Mode()&os.ModeSocket != 0 && bus.Sys().(*syscall.Stat_t).Uid == uint32(os.Getuid()), "local user bus required")
	root, err := os.MkdirTemp(runtime, "node-shadow-")
	require(err == nil, "cannot create fixture directory")
	defer func() { require(os.RemoveAll(root) == nil, "cannot remove fixture directory") }()
	vctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(vctx, binary, "--version")
	cmd.Dir, cmd.Env = root, []string{"HOME=" + root, "PATH=/usr/bin:/bin"}
	version, err := cmd.Output()
	require(err == nil && bytes.HasPrefix(bytes.TrimSpace(version), []byte("2.")), "unexpected candidate version")

	var c controller
	server := httptest.NewUnstartedServer(&c)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.Config.ReadHeaderTimeout = 3 * time.Second
	server.Start()
	defer server.Close()
	require(strings.HasPrefix(server.URL, "http://127.0.0.1:"), "IPv4 loopback required")
	agent := newFixture(root, runtime, "agent", binary)
	guard := newFixture(root, runtime, "guard", "")
	sequence := newFixture(root, runtime, "errors", "")
	configure(agent.root, server.URL)
	exercise(ctx, agent, guard, sequence)
	time.Sleep(2500 * time.Millisecond)
	for _, f := range []*fixture{agent, guard, sequence} {
		require(f.show() == nil && absent(f.runtime), "explicit stop was not final")
	}
	data, err := os.ReadFile(agent.root + "/state")
	require(err == nil && string(data) == "{}" && absent(agent.root+"/selection") && c.readOnly(), "shadow changed state or made unexpected requests")
	fmt.Println("Read-only inventory, recovery, guard markers and explicit stop verified")
}

func exercise(ctx context.Context, agent, guard, sequence *fixture) {
	for _, f := range []*fixture{agent, guard, sequence} {
		require(ctx.Err() == nil, "cancelled")
		defer f.stop()
		f.start()
	}
	a, g := agent.running(ctx, 0), guard.running(ctx, 0)
	config, missing := agent.root+"/settings", agent.root+"/missing"
	for i, sig := range []string{"KILL", "TERM"} {
		guard.interrupt(g, sig)
		agent.interrupt(a, sig)
		if sig == "KILL" {
			require(os.Rename(config, missing) == nil, "cannot withhold test configuration")
			agent.wait(ctx, 16*time.Second, func(s state) bool { return s["Result"] == "exit-code" })
			require(os.Rename(missing, config) == nil, "cannot restore test configuration")
		} else {
			for _, f := range []*fixture{guard, agent} {
				f.wait(ctx, 4*time.Second, func(s state) bool {
					return s["SubState"] == "auto-restart" && s["ExecMainCode"] == "1" && s["ExecMainStatus"] == "0"
				})
			}
		}
		// The missing configuration causes one extra failed agent startup.
		oldA, oldG := a, g
		g, a = guard.running(ctx, i+1), agent.running(ctx, i+2)
		require(a != oldA && g != oldG, "fixture PID did not change")
		fmt.Println(sig, "recovery OK")
	}
	sequence.running(ctx, 3)
	b, err := os.ReadFile(sequence.root + "/starts")
	rows := strings.Fields(string(b))
	require(err == nil && len(rows) == 8 && rows[1] == "0" && rows[3] == "23" && rows[5] == "23" && rows[7] == "None", "unexpected recovery sequence")
}
