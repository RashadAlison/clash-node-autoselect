package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"

	"clash-node-autoselect/native/internal/localfile"
)

var releaseFiles = append([]string{"node-agent", "node-ui", "node-tray", "node-autoselect.svg", "ui.desktop", "tray.desktop"}, units...)

func releaseExecutable(name string) bool {
	return name == "node-agent" || name == "node-ui" || name == "node-tray"
}

func safeReleasePath(path string, uid uint32, dir bool, forbidden os.FileMode) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uid ||
		info.Mode()&(forbidden|os.ModeSetuid|os.ModeSetgid) != 0 ||
		(dir && !info.IsDir()) || (!dir && !info.Mode().IsRegular()) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path && filepath.IsAbs(path)
}

func (h *host) checkInstalled(path string, dir bool) error {
	access := uint32(4) // R_OK
	if dir || releaseExecutable(filepath.Base(path)) {
		access |= 1
	}
	if !safeReleasePath(path, h.rootUID, dir, 0022) || syscall.Access(path, access) != nil {
		return errors.New("安装目录或文件权限异常")
	}
	return nil
}

func fileDigest(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", os.ErrInvalid
	}
	digest := sha256.New()
	if _, err = io.Copy(digest, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (h *host) checkVersion(dir string) error {
	version, err := h.run(filepath.Join(dir, "node-agent"), "--version")
	if err != nil || strings.TrimSpace(version) != filepath.Base(dir) {
		return errors.New("文件夹与程序版本不符")
	}
	return nil
}

func (h *host) installed(version string, expected map[string]string) (map[string]string, error) {
	if !validVersion(version) {
		return nil, errManifest
	}
	dir := filepath.Join(h.releases, version)
	for _, path := range []string{filepath.Dir(h.releases), h.releases, dir} {
		if err := h.checkInstalled(path, true); err != nil {
			return nil, err
		}
	}
	hashes := make(map[string]string)
	for _, name := range releaseFiles {
		path := filepath.Join(dir, name)
		if err := h.checkInstalled(path, false); err != nil {
			return nil, err
		}
		digest, err := fileDigest(path)
		if err != nil {
			return nil, err
		}
		hashes[name] = digest
	}
	if expected != nil && !maps.Equal(hashes, expected) {
		return nil, errors.New("原生版本文件与清单不符")
	}
	return hashes, h.checkVersion(dir)
}

func (h *host) candidate(folder string) (map[string]string, error) {
	hashes, err := h.packageHashes(folder)
	if err != nil {
		return nil, err
	}
	return hashes, h.checkVersion(folder)
}

func (h *host) packageHashes(folder string) (map[string]string, error) {
	version := filepath.Base(folder)
	sums := filepath.Join(folder, "SHA256SUMS")
	if !validVersion(version) || !safeReleasePath(folder, h.uid, true, 0077) || !safeReleasePath(sums, h.uid, false, 0022) {
		return nil, errors.New("候选版本或目录权限异常")
	}
	data, err := localfile.Read(sums, 64<<10)
	if err != nil {
		return nil, err
	}
	hashes := make(map[string]string)
	lines := bufio.NewScanner(bytes.NewReader(data))
	for lines.Scan() {
		digest, name, ok := strings.Cut(lines.Text(), "  ")
		name = strings.TrimPrefix(name, "./")
		if !ok || !slices.Contains(releaseFiles, name) || hashes[name] != "" || !hashPattern.MatchString(digest) {
			return nil, errors.New("版本包清单含重复、未知或无效条目")
		}
		path := filepath.Join(folder, name)
		if !safeReleasePath(path, h.uid, false, 0022) || releaseExecutable(name) && syscall.Access(path, 1) != nil {
			return nil, errors.New("版本包文件权限异常")
		}
		if got, err := fileDigest(path); err != nil || got != digest {
			return nil, errors.New("版本包校验失败")
		}
		if strings.HasSuffix(name, ".service") || strings.HasSuffix(name, ".desktop") {
			want, err := h.render(name, version)
			if err != nil || sumHex(want) != digest {
				return nil, errors.New("候选服务或桌面入口与部署账号或版本不符")
			}
		}
		hashes[name] = digest
	}
	if lines.Err() != nil || len(hashes) != len(releaseFiles) {
		return nil, errors.New("版本包不完整")
	}
	return hashes, nil
}

// A previous interrupted staging attempt may have left matching files in place.
func (h *host) checkStage(folder string, hashes map[string]string) error {
	version := filepath.Base(folder)
	if !validVersion(version) || !validHashes(hashes) {
		return errManifest
	}
	dest := filepath.Join(h.releases, version)
	for _, dir := range []string{filepath.Dir(h.releases), h.releases, dest, filepath.Dir(h.owner)} {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) && !safeReleasePath(dir, h.rootUID, true, 0022) {
			return errors.New("暂存目录权限异常")
		}
	}
	entries, err := os.ReadDir(dest)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(dest, entry.Name())
		if !slices.Contains(releaseFiles, entry.Name()) || h.checkInstalled(path, false) != nil {
			return errors.New("暂存目录含未知或不安全的文件")
		}
		if got, err := fileDigest(path); err != nil || got != hashes[entry.Name()] {
			return errors.New("同版本暂存目录与候选包不一致")
		}
	}
	return nil
}

func (h *host) stage(folder string, hashes map[string]string) error {
	actual, err := h.packageHashes(folder)
	if err != nil || !maps.Equal(actual, hashes) {
		return errors.New("候选版本包已变化")
	}
	if err = h.checkStage(folder, hashes); err != nil {
		return err
	}
	version := filepath.Base(folder)
	dest := filepath.Join(h.releases, version)
	for _, dir := range []string{filepath.Dir(h.releases), h.releases, dest, filepath.Dir(h.owner)} {
		if _, err := h.run("sudo", "-n", "install", "-d", "-o", "root", "-g", "root", "-m", "0755", dir); err != nil {
			return err
		}
		if err := h.checkInstalled(dir, true); err != nil {
			return err
		}
	}
	for _, name := range releaseFiles {
		path := filepath.Join(dest, name)
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			continue
		}
		b, err := localfile.Read(filepath.Join(folder, name), math.MaxInt64)
		if err != nil || sumHex(b) != hashes[name] {
			return errors.New("暂存期间版本包已变化")
		}
		mode := os.FileMode(0644)
		if releaseExecutable(name) {
			mode = 0755
		}
		if err := h.write(path, b, mode); err != nil {
			return err
		}
	}
	if _, err := h.installed(version, hashes); err != nil {
		return err
	}
	_, err = h.run("systemd-analyze", "verify", filepath.Join(dest, units[0]), filepath.Join(dest, units[1]))
	return err
}

// A UI can outlive its tray and several upgrades. Fail closed for hidden agents.
func (h *host) releaseBusy(dir, gui string) bool {
	procs, err := h.userProcesses()
	if err != nil {
		return true
	}
	for _, proc := range procs {
		exe, err := os.Readlink(filepath.Join(proc, "exe"))
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			name, err := os.ReadFile(filepath.Join(proc, "comm"))
			if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			if err != nil || releaseExecutable(strings.TrimSpace(string(name))) {
				return true
			}
		} else if filepath.Dir(exe) == dir || filepath.Dir(exe) == gui {
			return true
		}
	}
	return false
}

func onlyReleaseFiles(dir string, names []string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(names) {
		return false
	}
	for _, entry := range entries {
		if !slices.Contains(names, entry.Name()) {
			return false
		}
	}
	return true
}

// Called after the new manifest has committed. Never recursively remove a directory.
func (h *host) retire(old release, current record) error {
	saved, err := h.load(filepath.Join(h.state, "native-releases"))
	if err != nil || !reflect.DeepEqual(saved, current) || old.Version == current.Current ||
		current.Previous != nil && old.Version == current.Previous.Version || !validHashes(old.Hashes) {
		return errors.New("不能清理清单中保留或已变化的版本")
	}
	if err := h.checkInstalled(filepath.Dir(h.owner), true); err != nil {
		return err
	}
	if err := h.checkInstalled(h.owner, false); err != nil {
		return err
	}
	owner, err := localfile.Read(h.owner, 64<<10)
	if err != nil || !bytes.Equal(owner, h.ownerContent(current.Current)) {
		return errors.New("运行版本已变化")
	}
	gui, err := h.removable(old)
	if err != nil {
		return err
	}
	dir := filepath.Join(h.releases, old.Version)
	if gui != dir {
		if err = h.removeOverlay(old.Version, gui); err != nil {
			return err
		}
	}
	args := []string{"sudo", "-n", "rm", "--"}
	for _, name := range releaseFiles {
		args = append(args, filepath.Join(dir, name))
	}
	if _, err := h.run(args...); err != nil {
		return err
	}
	_, err = h.run("sudo", "-n", "rmdir", "--", dir)
	return err
}

func (h *host) removable(old release) (string, error) {
	if _, err := h.installed(old.Version, old.Hashes); err != nil {
		return "", err
	}
	dir := filepath.Join(h.releases, old.Version)
	gui, err := h.revision(old.Version, old.Desktop)
	if err != nil {
		return "", err
	}
	if !onlyReleaseFiles(dir, releaseFiles) || gui != dir && !onlyReleaseFiles(gui, desktopFiles) || h.releaseBusy(dir, gui) {
		return "", errors.New("旧版本仍在使用或目录含未知文件")
	}
	return gui, nil
}
