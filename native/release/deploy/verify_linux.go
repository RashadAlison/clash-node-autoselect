package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/internal/localfile"
)

type selection struct {
	Current string
	Choices map[string]string
}

func (s selection) matches(b selection) bool {
	return s.Current != "" && s.Current == b.Current && s.Choices != nil && b.Choices != nil && maps.Equal(s.Choices, b.Choices)
}

func (h *host) readStatus() (selection, error) {
	c, err := net.DialTimeout("unix", h.socket, 8*time.Second)
	if err != nil {
		return selection{}, err
	}
	defer c.Close()
	raw, err := c.(*net.UnixConn).SyscallConn()
	if err != nil {
		return selection{}, err
	}
	sameUser := false
	err = raw.Control(func(fd uintptr) {
		cred, e := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		sameUser = e == nil && cred.Uid == h.uid
	})
	if err != nil || !sameUser {
		return selection{}, errors.New("控制服务账号不符")
	}
	if err = c.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		return selection{}, err
	}
	if _, err = io.WriteString(c, "{\"v\":1,\"op\":\"status\"}\n"); err != nil {
		return selection{}, err
	}
	return parseStatus(c)
}
func parseStatus(r io.Reader) (selection, error) {
	var reply struct {
		selection
		V     int
		OK    bool
		Nodes []json.RawMessage
	}
	line, err := bufio.NewReader(io.LimitReader(r, control.MaxReply)).ReadBytes('\n')
	if err != nil || !utf8.Valid(line) || json.Unmarshal(line, &reply) != nil || reply.V != 1 || !reply.OK || len(reply.Nodes) == 0 || !reply.selection.matches(reply.selection) {
		return selection{}, errors.New("原生服务未返回可用节点")
	}
	return reply.selection, nil
}

func (h *host) route(folder string) (selection, error) {
	var result selection
	data, err := h.run(filepath.Join(folder, "node-agent"), "--status")
	if err != nil || json.Unmarshal([]byte(data), &result) != nil || !result.matches(result) {
		return selection{}, errors.New("读取线路失败")
	}
	return result, nil
}

func (h *host) preflight(folder string, before selection) error {
	if _, err := h.run(filepath.Join(folder, "node-agent"), "--preflight"); err != nil {
		return errors.New("程序预检失败")
	}
	route, err := h.route(folder)
	if err != nil || !before.matches(route) {
		return errors.New("升级前后版本读取的线路不一致")
	}
	return nil
}

func properties(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

func (h *host) idle() error {
	if !absent(h.pending) {
		return errors.New("代理内核维护中")
	}
	for _, name := range retiredUnits {
		raw, err := h.run("systemctl", "show", "--all", "--property=LoadState,ActiveState,Job,UnitFileState", name)
		p := properties(raw)
		load, active, file := p["LoadState"], p["ActiveState"], p["UnitFileState"]
		if job, known := p["Job"]; !known || job != "" && job != "0" {
			return errors.New("旧服务有待执行任务")
		}
		var exit interface{ ExitCode() int }
		if load == "not-found" && active == "inactive" && file == "" && (err == nil || errors.As(err, &exit) && exit.ExitCode() == 4) {
			continue
		}
		if err != nil || (load != "loaded" && load != "masked") || (active != "inactive" && active != "failed") {
			return errors.New("无法确认旧服务已停用")
		}
		switch file {
		case "disabled", "masked", "masked-runtime", "static":
		default:
			return errors.New("旧服务仍可自动启动")
		}
	}
	return nil
}

func (h *host) requireState(unit, want string) error {
	text, err := h.run("systemctl", "show", "--all", "--property=ActiveState,Job", unit)
	p := properties(text)
	job, known := p["Job"]
	if err != nil || !known || p["ActiveState"] != want || job != "" && job != "0" {
		return fmt.Errorf("%s 状态不符或仍在切换", unit)
	}
	return nil
}

// Derive effective restart settings from this release, including older defaults.
func (h *host) verifyUnit(version, name string) error {
	if err := h.requireState(name, "active"); err != nil {
		return err
	}
	enabled, err := h.run("systemctl", "is-enabled", name)
	if err != nil || strings.TrimSpace(enabled) != "enabled" {
		return fmt.Errorf("%s 未启用", name)
	}
	text, err := os.ReadFile(filepath.Join(h.releases, version, name))
	if err != nil {
		return err
	}
	expected := map[string]string{"NeedDaemonReload": "no", "RestartPreventExitStatus": "", "RestartSteps": "0", "RuntimeDirectoryPreserve": "no", "Restart": ""}
	service := false
	for _, line := range strings.Split(string(text), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			service = line == "[Service]"
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok && service {
			k = strings.TrimSpace(k)
			switch k {
			case "Restart", "RestartSteps", "RuntimeDirectoryPreserve":
				expected[k] = strings.TrimSpace(v)
			}
		}
	}
	out, err := h.run("systemctl", "show", "--property=MainPID,NeedDaemonReload,RestartPreventExitStatus,Restart,RestartSteps,RuntimeDirectoryPreserve", name)
	if err != nil {
		return err
	}
	actual := properties(out)
	for k, v := range expected {
		if x, ok := actual[k]; !ok || x != v {
			return fmt.Errorf("%s 实际重启策略不符", name)
		}
	}
	pid, err := strconv.Atoi(actual["MainPID"])
	if err != nil || pid <= 1 {
		return errors.New("服务进程号异常")
	}
	exe, err := h.run("sudo", "-n", "readlink", filepath.Join(h.proc, strconv.Itoa(pid), "exe"))
	if err != nil || strings.TrimSpace(exe) != filepath.Join(h.releases, version, "node-agent") {
		return errors.New("服务进程与部署版本不符")
	}
	return nil
}

func (h *host) binding(r record) (string, error) {
	if _, err := h.installed(r.Current, r.Hashes); err != nil {
		return "", err
	}
	if h.checkInstalled(filepath.Dir(h.owner), true) != nil || h.checkInstalled(h.owner, false) != nil {
		return "", errors.New("接管标记权限异常")
	}
	owner, err := localfile.Read(h.owner, 64<<10)
	if err != nil || !bytes.Equal(owner, h.ownerContent(r.Current)) {
		return "", errors.New("当前运行版本与清单不符")
	}
	for _, name := range units {
		p := filepath.Join(h.system, name)
		if h.checkInstalled(p, false) != nil {
			return "", errors.New("服务文件权限异常")
		}
		if digest, err := fileDigest(p); err != nil || digest != r.Hashes[name] {
			return "", errors.New("服务文件已变化")
		}
	}
	gui, err := h.location(r.Current)
	if err != nil {
		return "", err
	}
	return gui, h.launchers(r.Current, gui, false)
}

func (h *host) running(r record, before selection, allowRestart bool) (release, error) {
	current := release{Version: r.Current, Hashes: r.Hashes}
	if err := h.idle(); err != nil {
		return current, err
	}
	gui, err := h.binding(r)
	if err != nil {
		return current, err
	}
	current.Desktop = filepath.Base(gui)
	running, restarting, err := h.trayState(gui)
	if err != nil {
		return current, err
	}
	current.Tray = running
	if running && !(allowRestart && restarting) {
		if err = h.wait(func() bool { return h.trayReady(gui) }); err != nil {
			return current, err
		}
	}
	if _, err = h.run("systemd-analyze", "verify", filepath.Join(h.system, units[0]), filepath.Join(h.system, units[1])); err != nil {
		return current, err
	}
	var after selection
	err = h.wait(func() bool { var e error; after, e = h.status(); return e == nil })
	if err != nil || !before.matches(after) {
		return current, errors.New("服务状态或分组选择不符")
	}
	for _, name := range units {
		if err = h.verifyUnit(r.Current, name); err != nil {
			return current, err
		}
	}
	return current, nil
}
