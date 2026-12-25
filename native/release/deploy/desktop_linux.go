package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"clash-node-autoselect/native/internal/localfile"
)

var desktopFiles = []string{"node-ui", "node-tray", "node-autoselect.svg"}
var errDesktop = errors.New("桌面版本路径、权限或内容异常")
var errLauncher = errors.New("桌面入口已变化或校验失败")
var errDesktopInterrupted = errors.New("桌面更新已中断")

type launcher struct {
	path, source string
	mode         os.FileMode
	before       []byte
}

func (h *host) desktopEntries() []launcher {
	const name = "local.clash.NodeConsole.desktop"
	return []launcher{
		{filepath.Join(h.home, ".config/autostart", name), "tray.desktop", 0644, nil},
		{filepath.Join(h.home, ".local/share/applications", name), "ui.desktop", 0644, nil},
		{filepath.Join(h.home, "Desktop/节点优选.desktop"), "ui.desktop", 0755, nil},
	}
}

func (h *host) desktopRoot() string {
	return filepath.Join(h.home, ".local/lib/clash-node-console-native")
}

// The revision ID is compatible with previously installed desktop overlays:
// sort the three sha256sum lines and omit the final newline before hashing.
func (h *host) desktopPayload(dir string, installed bool) (map[string][]byte, string, error) {
	payload := map[string][]byte{}
	var lines []string
	var forbidden os.FileMode
	if installed {
		forbidden = 0077
	}
	for _, name := range desktopFiles {
		path := filepath.Join(dir, name)
		if !safeReleasePath(path, h.uid, false, forbidden) || installed && releaseExecutable(name) && syscall.Access(path, 1) != nil {
			return nil, "", errDesktop
		}
		var digest string
		var err error
		if installed {
			digest, err = fileDigest(path)
		} else {
			payload[name], err = localfile.Read(path, math.MaxInt64)
			digest = sumHex(payload[name])
		}
		if err != nil {
			return nil, "", errDesktop
		}
		lines = append(lines, digest+"  "+name)
	}
	slices.Sort(lines)
	if !installed {
		path := filepath.Join(dir, "SHA256SUMS")
		if !safeReleasePath(path, h.uid, false, 0) {
			return nil, "", errDesktop
		}
		raw, err := localfile.Read(path, 4096)
		manifest := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		slices.Sort(manifest)
		if err != nil || !slices.Equal(manifest, lines) {
			return nil, "", errors.New("桌面版本清单校验失败")
		}
	}
	return payload, sumHex([]byte(strings.Join(lines, "\n")))[:16], nil
}

func (h *host) revision(version, name string) (string, error) {
	if !validVersion(version) {
		return "", errDesktop
	}
	if name == version {
		return filepath.Join(h.releases, version), nil
	}
	root := h.desktopRoot()
	dir := filepath.Join(root, name)
	if !strings.HasPrefix(name, version) || !desktopSuffix.MatchString(strings.TrimPrefix(name, version)) ||
		!safeReleasePath(root, h.uid, true, 0077) || !safeReleasePath(dir, h.uid, true, 0077) {
		return "", errDesktop
	}
	_, id, err := h.desktopPayload(dir, true)
	if err != nil || name != version+"-"+id {
		return "", errDesktop
	}
	return dir, nil
}

func (h *host) location(version string) (string, error) {
	path := h.desktopEntries()[0].path
	if !safeReleasePath(path, h.uid, false, 0) {
		return "", errLauncher
	}
	data, err := localfile.Read(path, 64<<10)
	if err != nil {
		return "", errLauncher
	}
	for line := range strings.Lines(string(data)) {
		command, ok := strings.CutPrefix(strings.TrimSpace(line), "Exec=")
		if !ok {
			continue
		}
		dir, ok := strings.CutSuffix(command, "/node-tray")
		if !ok {
			return "", errLauncher
		}
		expected, err := h.revision(version, filepath.Base(dir))
		if err != nil || dir != expected {
			return "", errLauncher
		}
		return expected, nil
	}
	return "", errLauncher
}

func (h *host) stageDesktop(version, folder string) (string, error) {
	if folder == filepath.Join(h.releases, version) {
		return h.revision(version, version)
	}
	payload, id, err := h.desktopPayload(folder, false)
	if err != nil {
		return "", err
	}
	root := h.desktopRoot()
	if !safeReleasePath(filepath.Dir(filepath.Dir(root)), h.uid, true, 0) {
		return "", errDesktop
	}
	for _, dir := range []string{filepath.Dir(root), root} {
		if err = os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
			return "", errDesktop
		}
		if !safeReleasePath(dir, h.uid, true, 0) {
			return "", errDesktop
		}
	}
	if !safeReleasePath(root, h.uid, true, 0077) {
		return "", errDesktop
	}
	name := version + "-" + id
	dest := filepath.Join(root, name)
	if _, err = os.Lstat(dest); os.IsNotExist(err) {
		tmp, e := os.MkdirTemp(root, ".desktop-")
		if e != nil {
			return "", e
		}
		defer os.RemoveAll(tmp)
		for n, data := range payload {
			mode := os.FileMode(0600)
			if releaseExecutable(n) {
				mode = 0700
			}
			if err = writeLocal(filepath.Join(tmp, n), data, mode); err != nil {
				return "", err
			}
		}
		if err = os.Rename(tmp, dest); err != nil {
			return "", err
		}
	}
	return h.revision(version, name)
}

func (h *host) launchers(version, gui string, install bool) error {
	base := filepath.Join(h.releases, version)
	verified, err := h.revision(version, filepath.Base(gui))
	if err != nil || gui != verified {
		return errDesktop
	}
	for _, entry := range h.desktopEntries() {
		path := entry.path
		data, err := localfile.Read(filepath.Join(base, entry.source), 64<<10)
		if err != nil {
			return errLauncher
		}
		want := bytes.ReplaceAll(data, []byte(base+"/"), []byte(gui+"/"))
		if install {
			if !safeReleasePath(filepath.Dir(path), h.uid, true, 0) {
				return errLauncher
			}
			if _, err = os.Lstat(path); !os.IsNotExist(err) && !safeReleasePath(path, h.uid, false, 0) {
				return errLauncher
			}
			if err = h.write(path, want, entry.mode); err != nil {
				return err
			}
		}
		if !safeReleasePath(path, h.uid, false, 0) {
			return errLauncher
		}
		actual, err := localfile.Read(path, 64<<10)
		if err != nil || !bytes.Equal(want, actual) {
			return errLauncher
		}
		if _, err = h.run("desktop-file-validate", path); err != nil {
			return errLauncher
		}
	}
	return nil
}

func (h *host) backupDesktop(old string, running bool, entries []launcher) (string, error) {
	dir, err := os.MkdirTemp(h.state, "backup-ui-")
	if err != nil {
		return "", err
	}
	hashes := map[string]string{}
	for i, entry := range entries {
		data, e := localfile.Read(entry.path, 64<<10)
		name := fmt.Sprintf("%03d", i)
		if e != nil || writeLocal(filepath.Join(dir, name), data, 0600) != nil {
			return "", errLauncher
		}
		entries[i].before, e = h.privateRecordFile(dir, name)
		if e != nil || !bytes.Equal(data, entries[i].before) {
			return "", errLauncher
		}
		hashes[name] = sumHex(data)
	}
	info := map[string]any{"desktop": filepath.Base(old), "tray": running, "hashes": hashes}
	if err = localfile.Persist(filepath.Join(dir, "manifest.json"), info, true); err != nil {
		return "", err
	}
	want, _ := json.Marshal(info)
	if actual, e := h.privateRecordFile(dir, "manifest.json"); e != nil || !bytes.Equal(actual, want) {
		return "", errors.New("桌面入口备份验证失败")
	}
	return dir, nil
}

// The caller holds the selector lock and has verified the native release.
// Only the three launchers and the running tray change; the agent stays up.
func (h *host) updateDesktop(version, folder string) (dest, backup string, err error) {
	old, err := h.location(version)
	if err != nil || h.launchers(version, old, false) != nil {
		return "", "", errLauncher
	}
	dest, err = h.stageDesktop(version, folder)
	if err != nil {
		return
	}
	running, _, err := h.trayState(old)
	if err != nil {
		return
	}
	entries := h.desktopEntries()
	only, e := h.currentOnly()
	if e != nil {
		return dest, "", e
	}
	if only {
		// Only retain the live transaction's compensation data.
		for i, entry := range entries {
			entries[i].before, err = localfile.Read(entry.path, 64<<10)
			if err != nil {
				return
			}
		}
	} else {
		backup, err = h.backupDesktop(old, running, entries)
		if err != nil {
			return
		}
	}
	if h.interrupted() {
		return dest, backup, errDesktopInterrupted
	}
	if running {
		if err = h.closeTray(old); err != nil {
			return dest, backup, errors.Join(err, h.launch(old))
		}
	}
	err = h.launchers(version, dest, true)
	if err == nil {
		if current, e := h.location(version); e != nil || current != dest {
			err = errLauncher
		}
	}
	if err == nil {
		if running {
			err = h.launch(dest)
		}
		if err == nil && h.interrupted() {
			err = errDesktopInterrupted
		}
		if err != nil && running {
			err = errors.Join(err, h.closeTray(dest))
		}
	}
	if err != nil {
		// A failed validator must not block restoration of the remaining files.
		var restore error
		for _, entry := range entries {
			if !safeReleasePath(entry.path, h.uid, false, 0) {
				restore = errors.Join(restore, errLauncher)
				continue
			}
			restore = errors.Join(restore, h.write(entry.path, entry.before, entry.mode))
		}
		if restore == nil && running {
			restore = h.launch(old)
		}
		err = errors.Join(err, restore)
	} else if only && old != dest && old != filepath.Join(h.releases, version) {
		if gui, e := h.location(version); e != nil || gui != dest || h.removeOverlay(version, old) != nil {
			fmt.Fprintln(os.Stderr, "已更新桌面，请核对未清理的旧桌面目录。")
		}
	}
	return
}

// Never remove desktop files from the installed backend package.
func (h *host) removeOverlay(version, dir string) error {
	if filepath.Dir(dir) != h.desktopRoot() {
		return errDesktop
	}
	checked, err := h.revision(version, filepath.Base(dir))
	if err != nil || checked != dir || !onlyReleaseFiles(dir, desktopFiles) || h.releaseBusy(dir, dir) {
		return errDesktop
	}
	for _, name := range desktopFiles {
		if err = os.Remove(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}
