// Command deploy maintains an existing native Linux installation.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	builder "clash-node-autoselect/native/release"
)

var units = []string{"clash-native.service", "clash-native-guard.service"}
var retiredUnits = []string{"clash-node-autoselect.service", "clash-node-autoselect-recover.service", "clash-node-autoselect-monitor.service", "clash-node-autoselect.timer"}

type release struct {
	Version string            `json:"version"`
	Hashes  map[string]string `json:"hashes"`
	Desktop string            `json:"desktop"`
	Tray    bool              `json:"tray"`
}

type record struct {
	Current  string            `json:"current"`
	Hashes   map[string]string `json:"hashes"`
	Previous *release          `json:"previous"`
}

// All actions that escape the filesystem fixture are injected by the CLI.
type host struct {
	home, state, proc, root, releases, owner, system, username, group string
	marker, pending, socket, token                                    string
	uid, rootUID                                                      uint32
	run                                                               func(...string) (string, error)
	write                                                             func(string, []byte, os.FileMode) error
	terminate                                                         func(int, func() bool) error
	wait                                                              func(func() bool) error
	changeGate                                                        func(bool) error
	status                                                            func() (selection, error)
	interrupted                                                       func() bool
}

func layout(root string, id builder.Identity) *host {
	return &host{
		root: root, home: id.Home, username: id.User, group: id.Group, uid: uint32(os.Getuid()),
		state:   filepath.Join(id.Home, ".local/state/clash-node-autoselect"),
		pending: filepath.Join(id.Home, ".local/state/clash-headless/lifecycle-pending"),
		proc:    filepath.Join(root, "proc"), system: filepath.Join(root, "etc/systemd/system"),
		owner:    filepath.Join(root, "etc/clash-node-autoselect/native-owner"),
		releases: filepath.Join(root, "opt/clash-node-autoselect/releases"),
		marker:   filepath.Join(root, "run/clash-node-autoselect/maintenance"),
		socket:   filepath.Join(root, "run/clash-node-autoselect-native/control.sock"),
		token:    nonce(), interrupted: func() bool { return false },
	}
}

func (h *host) render(name, version string) ([]byte, error) {
	return (builder.Identity{User: h.username, Group: h.group, Home: h.home}).Content(name, filepath.Join(h.releases, version))
}

func (h *host) ownerContent(version string) []byte {
	return []byte(filepath.Join(h.releases, version, "node-agent") + "\n" + h.home + "\n")
}

func nonce() string {
	var buf [16]byte
	rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

func command(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	// The unit manager also prints machine-readable properties for missing units.
	return string(out), err
}

func waitReady(ok func() bool) error {
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if ok() {
			return nil
		}
	}
	return errors.New("启动验证超时")
}

// Only signal the exact process for which ownership was rechecked. Linux
// pidfd syscall numbers are shared by the supported amd64 and arm64 hosts.
func terminateTray(pid int, stillOwned func() bool) error {
	if pid <= 1 || (runtime.GOARCH != "arm64" && runtime.GOARCH != "amd64") {
		return errors.New("无法安全关闭原托盘")
	}
	fd, _, errno := syscall.Syscall(434, uintptr(pid), 0, 0)
	if errno == syscall.ESRCH {
		return nil
	}
	if errno != 0 {
		return errno
	}
	defer syscall.Close(int(fd))
	if stillOwned() {
		_, _, errno = syscall.Syscall6(424, fd, uintptr(syscall.SIGTERM), 0, 0, 0, 0)
		if errno != 0 && errno != syscall.ESRCH {
			return errno
		}
	}
	return nil
}

func writeLocal(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".deploy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (h *host) install(path string, data []byte, mode os.FileMode) error {
	if strings.HasPrefix(path, h.home+"/") {
		if err := writeLocal(path, data, mode); err != nil {
			return err
		}
	} else {
		// System files are staged beside the target, then switched atomically.
		dir, err := os.MkdirTemp("", "node-install-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		src := filepath.Join(dir, "payload")
		if err = os.WriteFile(src, data, 0600); err != nil {
			return err
		}
		dst := path + ".deploy-" + nonce()
		if _, err = h.run("sudo", "-n", "install", "-o", "root", "-g", "root", "-m", strconv.FormatUint(uint64(mode), 8), "--", src, dst); err != nil {
			return err
		}
		if _, err = h.run("sudo", "-n", "mv", "-fT", "--", dst, path); err != nil {
			h.run("sudo", "-n", "rm", "-f", "--", dst)
			return err
		}
	}
	back, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(back, data) {
		return errors.New("安装文件读回校验失败")
	}
	return nil
}
