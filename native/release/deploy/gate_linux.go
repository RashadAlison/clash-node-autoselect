package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"clash-node-autoselect/native/internal/localfile"
)

const maintenance = "/run/clash-node-autoselect/maintenance"

var errGate = errors.New("维护标记已被其他操作占用或发生变化")

func absent(path string) bool { _, err := os.Lstat(path); return os.IsNotExist(err) }

func (h *host) unlocked() error {
	if !absent(h.pending) || !absent(h.marker) || !absent(filepath.Join(h.state, "state.json.transition")) {
		return errors.New("已有维护或尚未完成的选点事务")
	}
	return nil
}

func (h *host) exclusive(fn func() error) error {
	if err := h.unlocked(); err != nil {
		return err
	}
	path := filepath.Join(h.state, "run.lock")
	if !safeReleasePath(path, h.uid, false, 0022) {
		return errors.New("现有选点锁不可用")
	}
	return localfile.WithLock(path, func() error {
		if err := h.unlocked(); err != nil {
			return err
		}
		if err := h.idle(); err != nil {
			return err
		}
		return fn()
	})
}

// The guard's RuntimeDirectory can disappear while the service is stopping.
func (h *host) gate() error {
	if absent(h.marker) {
		return h.changeGate(true)
	}
	if !safeReleasePath(h.marker, h.rootUID, false, 0007) {
		return errGate
	}
	data, err := localfile.Read(h.marker, 64)
	if err != nil || string(data) != h.token {
		return errGate
	}
	return nil
}

// Invoked as root only for the fixed runtime path. The group comes from sudo,
// never from a caller-supplied path, account or configuration file.
func gateCommand(action, token string) error {
	gid, err := strconv.Atoi(os.Getenv("SUDO_GID"))
	if err != nil || gid <= 0 || os.Geteuid() != 0 || (action != "create" && action != "remove") {
		return errGate
	}
	return editGate(maintenance, token, gid, action == "create")
}

func editGate(path, token string, gid int, create bool) error {
	if _, err := hex.DecodeString(token); err != nil || len(token) != 32 {
		return errGate
	}
	dir := filepath.Dir(path)
	if create {
		if err := os.Mkdir(dir, 0770); err != nil && !os.IsExist(err) {
			return err
		}
	}
	parent, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer parent.Close()
	info, err := parent.Stat()
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errGate
	}
	name := filepath.Base(path)
	if create {
		if err = parent.Chown(-1, gid); err != nil {
			return err
		}
		if err = parent.Chmod(0770); err != nil {
			return err
		}
		fd, err := syscall.Openat(int(parent.Fd()), name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), name)
		defer f.Close()
		defer func() {
			if err != nil {
				st, e := f.Stat()
				now, e2 := os.Lstat(path)
				if e == nil && e2 == nil && os.SameFile(st, now) {
					_ = syscall.Unlinkat(int(parent.Fd()), name)
				}
			}
		}()
		if err = f.Chown(-1, gid); err != nil {
			return err
		}
		if err = f.Chmod(0660); err != nil {
			return err
		}
		_, err = f.WriteString(token)
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errGate
	}
	data, err := io.ReadAll(io.LimitReader(f, 33))
	now, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !os.SameFile(st, now) || !bytes.Equal(data, []byte(token)) {
		return errGate
	}
	return syscall.Unlinkat(int(parent.Fd()), name)
}
