package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const ctl = "/usr/bin/systemctl"
const properties = "Description,LoadState,Transient,SubState,MainPID,NRestarts,ExecMainCode,ExecMainStatus,Result,Restart,RestartUSec,RestartSteps,RestartMaxDelayUSec,StartLimitIntervalUSec,StartLimitBurst,RuntimeDirectoryPreserve"

var fixtureName = regexp.MustCompile(`^node-shadow-fixture-[0-9a-f]{32}$`)

type setting struct{ section, key, value, effective, expected string }

func policy(guard bool) []setting {
	p := []setting{
		{"Unit", "StartLimitIntervalSec", "60s", "StartLimitIntervalUSec", "1min"},
		{"Unit", "StartLimitBurst", "8", "StartLimitBurst", "8"},
		{"Service", "Restart", "always", "Restart", "always"},
		{"Service", "RestartSec", "2s", "RestartUSec", "2s"},
		{"Service", "RestartSteps", "4", "RestartSteps", "4"},
		{"Service", "RestartMaxDelaySec", "60s", "RestartMaxDelayUSec", "1min"},
	}
	if guard {
		p = append(p, setting{"Service", "RuntimeDirectoryPreserve", "restart", "RuntimeDirectoryPreserve", "restart"})
	}
	return p
}

// Only accept the known policy. Never import commands or dependencies.
func checkPolicy(path string, guard bool) {
	data, err := os.ReadFile(path)
	require(err == nil, "cannot read candidate unit")
	want := map[string]string{"Unit.ConditionPathExists": "/etc/clash-node-autoselect/native-owner"}
	for _, p := range policy(guard) {
		want[p.section+"."+p.key] = p.value
	}
	seen := map[string]bool{}
	var section string
	for raw := range strings.Lines(string(data)) {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		require(!strings.HasSuffix(line, "\\"), "unsupported unit continuation")
		if line[0] == '[' && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		id := section + "." + strings.TrimSpace(k)
		if expected, ok := want[id]; ok {
			require(!seen[id] && strings.TrimSpace(v) == expected, "invalid or repeated "+id)
			seen[id] = true
		} else {
			require(!strings.HasPrefix(id, "Unit.Condition"), "unexpected unit condition")
		}
	}
	require(len(seen) == len(want), "incomplete restart policy or ownership condition")
}

type state = map[string]string
type fixture struct {
	root, name, runtime, description, binary string
	started                                  bool
	invoke                                   func(string, ...string) ([]byte, error)
}

func id() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func newFixture(root, runtime, role, binary string) *fixture {
	name := "node-shadow-fixture-" + id()
	f := &fixture{root: root + "/" + role, name: name, runtime: runtime + "/" + name, description: "Disposable node test " + id(), binary: binary}
	require(os.Mkdir(f.root, 0700) == nil, "cannot create fixture home")
	if binary == "" {
		require(os.WriteFile(f.root+"/starts", nil, 0600) == nil, "cannot create start log")
	}
	// Cleanup and any in-flight start must complete even after cancellation.
	f.invoke = func(tool string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, tool, args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "XDG_RUNTIME_DIR=" + runtime, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + runtime + "/bus"}
		return cmd.Output()
	}
	return f
}

func absent(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}

func (f *fixture) show() state {
	require(fixtureName.MatchString(f.name), "unsafe test unit")
	out, err := f.invoke(ctl, "--user", "show", "--property="+properties, f.name+".service")
	s := state{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			s[k] = v
		}
	}
	if s["LoadState"] == "not-found" {
		return nil
	}
	require(err == nil && s["Transient"] == "yes" && s["Description"] == f.description, "unverified fixture ownership")
	return s
}

func (f *fixture) start() {
	require(f.show() == nil && absent(f.runtime), "fixture collision")
	args := []string{"--user", "--collect", "--quiet", "--service-type=exec", "--unit=" + f.name + ".service", "--description=" + f.description}
	props := []string{"NoNewPrivileges=yes", "UMask=0077", "TimeoutStopSec=4s", "StandardOutput=null", "StandardError=null",
		"RuntimeMaxSec=60s", "ConditionPathExists=/proc/" + strconv.Itoa(os.Getpid()), "WorkingDirectory=" + f.root}
	p := policy(f.binary == "")
	for _, s := range p {
		props = append(props, s.key+"="+s.value)
	}
	argv := []string{f.binary, "--shadow", "--config", f.root + "/settings", "--db", ":memory:", "--socket", f.root + "/test.sock"}
	if f.binary == "" {
		self, err := os.Executable()
		require(err == nil && !strings.ContainsAny(self, "%$\r\n"), "cannot resolve test executable")
		props = append(props, "RuntimeDirectory="+f.name, "RuntimeDirectoryMode=0700")
		argv = []string{self, "--stub", f.name}
	}
	for _, v := range props {
		args = append(args, "--property="+v)
	}
	args = append(args, "--", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "HOME="+f.root, "XDG_RUNTIME_DIR="+f.root, "LANG=C.UTF-8")
	f.started = true
	_, err := f.invoke("/usr/bin/systemd-run", append(args, argv...)...)
	require(err == nil, "cannot launch transient fixture")
	s := f.show()
	for _, v := range p {
		require(s[v.effective] == v.expected, "ineffective "+v.effective)
	}
}

func (f *fixture) interrupt(pid int, sig string) {
	require(pid > 1 && f.show()["MainPID"] == strconv.Itoa(pid) && (sig == "KILL" || sig == "TERM"), "test process changed before signal")
	_, err := f.invoke(ctl, "--user", "kill", "--kill-whom=main", "--signal="+sig, f.name+".service")
	require(err == nil, "cannot signal fixture")
}

func (f *fixture) stop() {
	if f.started && f.show() != nil {
		_, err := f.invoke(ctl, "--user", "stop", f.name+".service")
		require(err == nil, "cannot stop transient fixture")
	}
}

func (f *fixture) wait(ctx context.Context, timeout time.Duration, ready func(state) bool) {
	deadline := time.Now().Add(timeout)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		if ready(f.show()) {
			return
		}
		time.Sleep(120 * time.Millisecond)
	}
	require(false, "fixture timed out or cancelled")
}

func (f *fixture) running(ctx context.Context, restarts int) int {
	var pid int
	f.wait(ctx, 16*time.Second, func(s state) bool {
		pid, _ = strconv.Atoi(s["MainPID"])
		if pid <= 1 || s["SubState"] != "running" || s["NRestarts"] != strconv.Itoa(restarts) {
			return false
		}
		if f.binary != "" {
			return f.checkAgent(ctx, pid)
		}
		log, err := os.ReadFile(f.root + "/starts")
		if err != nil || !strings.HasSuffix("\n"+string(log), fmt.Sprintf("\n%d None\n", pid)) {
			return false
		}
		require(markerExists(f.runtime), "guard marker lost across restart")
		return true
	})
	return pid
}
