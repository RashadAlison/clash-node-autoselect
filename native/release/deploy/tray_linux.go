package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const trayName = "org.clashnode.Tray"

var (
	trayExec  = regexp.MustCompile(`\bpath=([^ ;}]+)`)
	trayOwner = regexp.MustCompile(`'(:[0-9]+\.[0-9]+)'`)
	trayPID   = regexp.MustCompile(`uint32 ([0-9]+)`)
	errTray   = errors.New("无法核实托盘进程与监督单元")
)

type traySession struct {
	bus, display, authority string
	unit, owner             string
	main, pid               int
}

func (h *host) userProcesses() ([]string, error) {
	entries, err := os.ReadDir(h.proc)
	var paths []string
	for _, entry := range entries {
		if _, e := strconv.ParseUint(entry.Name(), 10, 32); e != nil || !entry.IsDir() {
			continue
		}
		info, e := entry.Info()
		if os.IsNotExist(e) || errors.Is(e, syscall.ESRCH) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if info.Sys().(*syscall.Stat_t).Uid == h.uid {
			paths = append(paths, filepath.Join(h.proc, entry.Name()))
		}
	}
	return paths, err
}

func localBus(bus string) bool {
	return strings.HasPrefix(bus, "unix:") && len(bus) > 5 && !strings.ContainsAny(bus, ";\r\n")
}

// XFCE under XRDP can use a private session bus distinct from the user manager.
func (h *host) desktopSession() (traySession, error) {
	display := os.Getenv("DISPLAY")
	var chosen traySession
	procs, err := h.userProcesses()
	if err != nil {
		return chosen, errTray
	}
	for _, dir := range procs {
		comm, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "xfce4-panel" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, "environ"))
		if err != nil {
			continue
		}
		var s traySession
		for _, v := range bytes.Split(data, []byte{0}) {
			key, value, _ := bytes.Cut(v, []byte("="))
			switch string(key) {
			case "DBUS_SESSION_BUS_ADDRESS":
				s.bus = string(value)
			case "DISPLAY":
				s.display = string(value)
			case "XAUTHORITY":
				s.authority = string(value)
			}
		}
		if !localBus(s.bus) || display != "" && s.display != display {
			continue
		}
		if chosen.bus != "" && chosen.bus != s.bus {
			return traySession{}, errors.New("无法唯一定位 XFCE 会话")
		}
		chosen = s
	}
	if bus := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); chosen.bus == "" && localBus(bus) {
		chosen.bus, chosen.display, chosen.authority = bus, display, os.Getenv("XAUTHORITY")
	}
	return chosen, nil
}

func (h *host) userManager(program string, args ...string) (string, error) {
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		runtime = "/run/user/" + strconv.Itoa(int(h.uid))
	}
	prefix := []string{"env", "DBUS_SESSION_BUS_ADDRESS=unix:path=" + filepath.Join(runtime, "bus"), program, "--user"}
	return h.run(append(prefix, args...)...)
}

func (h *host) busCall(bus, name, path, method string, args ...string) (string, error) {
	cmd := []string{"gdbus", "call", "--address", bus, "--dest", name, "--object-path", path, "--method", method}
	return h.run(append(cmd, args...)...)
}

func (h *host) inspectTray(gui string) (traySession, error) {
	s, err := h.desktopSession()
	if err != nil || s.bus == "" {
		return s, err
	}
	exe := filepath.Join(gui, "node-tray")
	matches := func(pid int) bool {
		dir := filepath.Join(h.proc, strconv.Itoa(pid))
		info, err := os.Lstat(dir)
		if pid <= 1 || err != nil || !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != h.uid {
			return false
		}
		actual, err := os.Readlink(filepath.Join(dir, "exe"))
		return err == nil && actual == exe
	}
	unit := "clash-node-tray-" + sumHex([]byte(s.bus))[:16] + ".service"
	out, err := h.userManager("systemctl", "show", "--property=LoadState,ActiveState,MainPID,ExecStart,Job", unit)
	props := properties(out)
	if props["LoadState"] != "not-found" {
		if err != nil || props["LoadState"] != "loaded" {
			return s, errTray
		}
		inactive := props["ActiveState"] == "inactive" || props["ActiveState"] == "failed"
		if !inactive || (props["Job"] != "" && props["Job"] != "0") {
			s.unit = unit
			s.main, err = strconv.Atoi(props["MainPID"])
			command := trayExec.FindStringSubmatch(props["ExecStart"])
			if err != nil || command == nil || command[1] != exe || s.main != 0 && !matches(s.main) {
				return s, errTray
			}
		}
	}
	// Resolve the unique name before the PID, never a bootstrap process with the same argv.
	const dbus = "org.freedesktop.DBus"
	query := func(method, arg string) (string, error) {
		return h.busCall(s.bus, dbus, "/org/freedesktop/DBus", dbus+"."+method, arg)
	}
	out, err = query("GetNameOwner", trayName)
	owner := trayOwner.FindStringSubmatch(out)
	if err != nil || owner == nil {
		if v, e := query("NameHasOwner", trayName); e == nil && strings.TrimSpace(v) == "(false,)" {
			return s, nil
		}
		return s, errTray
	}
	s.owner = owner[1]
	out, err = query("GetConnectionUnixProcessID", s.owner)
	pid := trayPID.FindStringSubmatch(out)
	if err != nil || pid == nil {
		return s, errTray
	}
	s.pid, err = strconv.Atoi(pid[1])
	if err != nil || !matches(s.pid) || s.unit != "" && s.main != s.pid {
		return s, errTray
	}
	return s, nil
}

func (h *host) checkWindow(gui string, s traySession) error {
	pid := max(s.main, s.pid)
	if pid == 0 {
		return nil
	}
	group, err := os.ReadFile(filepath.Join(h.proc, strconv.Itoa(pid), "cgroup"))
	if err != nil || len(group) == 0 {
		return errTray
	}
	procs, err := h.userProcesses()
	if err != nil {
		return errTray
	}
	for _, dir := range procs {
		if exe, _ := os.Readlink(filepath.Join(dir, "exe")); exe == filepath.Join(gui, "node-ui") {
			if current, e := os.ReadFile(filepath.Join(dir, "cgroup")); e != nil || bytes.Equal(current, group) {
				return errors.New("请先关闭与托盘同一服务内的管理窗口")
			}
		}
	}
	return nil
}

func (h *host) trayState(gui string) (running, restarting bool, err error) {
	s, err := h.inspectTray(gui)
	if err != nil {
		return false, false, err
	}
	// During auto-restart the supervisor owns a pending launch without a PID.
	return s.unit != "" || s.pid != 0, s.unit != "" && s.main == 0, h.checkWindow(gui, s)
}

func (h *host) trayReady(gui string) bool {
	s, err := h.inspectTray(gui)
	if err != nil || s.pid == 0 {
		return false
	}
	const watcher = "org.kde.StatusNotifierWatcher"
	items, err := h.busCall(s.bus, watcher, "/StatusNotifierWatcher", "org.freedesktop.DBus.Properties.Get", watcher, "RegisteredStatusNotifierItems")
	if err != nil {
		return false
	}
	for _, item := range strings.FieldsFunc(items, func(r rune) bool { return strings.ContainsRune("()<>[], '\"", r) }) {
		if name := strings.TrimSuffix(item, "/StatusNotifierItem"); name == s.owner || name == trayName {
			return true
		}
	}
	return false
}

func (h *host) closeTray(gui string) error {
	s, err := h.inspectTray(gui)
	if err != nil {
		return err
	}
	if err = h.checkWindow(gui, s); err != nil {
		return err
	}
	switch {
	case s.unit != "":
		_, err = h.userManager("systemctl", "stop", s.unit)
	case s.pid != 0:
		err = h.terminate(s.pid, func() bool {
			now, e := h.inspectTray(gui)
			return e == nil && now == s && h.checkWindow(gui, now) == nil
		})
	default:
		return nil
	}
	if err != nil {
		return errors.New("停止托盘失败")
	}
	return h.wait(func() bool {
		current, e := h.inspectTray(gui)
		return e == nil && current.unit == "" && current.pid == 0
	})
}

func (h *host) launch(gui string) error {
	s, err := h.inspectTray(gui)
	if err != nil {
		return err
	}
	if s.bus == "" {
		return errors.New("未找到桌面会话总线")
	}
	if s.unit == "" && s.pid == 0 {
		args := []string{"--quiet", "--collect", "--setenv=DBUS_SESSION_BUS_ADDRESS=" + s.bus}
		if s.display != "" {
			args = append(args, "--setenv=DISPLAY="+s.display)
		}
		if s.authority != "" {
			args = append(args, "--setenv=XAUTHORITY="+s.authority)
		}
		if _, err = h.userManager("systemd-run", append(args, filepath.Join(gui, "node-tray"))...); err != nil {
			return errors.New("托盘启动失败")
		}
	}
	return h.wait(func() bool { return h.trayReady(gui) })
}
